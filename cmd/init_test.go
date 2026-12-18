package cmd

import (
	"bytes"
	"encoding/base64"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func runInit(t *testing.T, args ...string) string {
	t.Helper()
	c := newInitCmd()
	var buf bytes.Buffer
	c.SetOut(&buf)
	c.SetArgs(append([]string{}, args...))
	if err := c.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestInitCI(t *testing.T) {
	t.Chdir(t.TempDir())
	runInit(t)
	if _, err := os.Stat(".github"); !os.IsNotExist(err) {
		t.Fatal("plain init should leave .github alone", err)
	}
	t.Setenv("FUNKY_API_KEY", "private-key")
	old := version
	version = "0.3.1"
	t.Cleanup(func() { version = old })
	out := runInit(t, "--ci")
	raw, err := os.ReadFile(workflowPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"go install github.com/funkyhq/cli/cmd/funky@v0.3.1\n", "paths-ignore:", "'funky-lock.json'",
		"github.event.repository.default_branch", "cancel-in-progress: false", "ref: ${{ github.ref }}",
		"${{ secrets.FUNKY_API_KEY }}", "funky apply --yes .", "always()", "actions/upload-artifact",
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("missing %q in workflow", want)
		}
	}
	for _, bad := range []string{"private-key", "--prune", "--force", "pull_request", "agents/*", "skills/*"} {
		if strings.Contains(out+string(raw), bad) {
			t.Errorf("unexpected %q", bad)
		}
	}
	if err := os.WriteFile(workflowPath, []byte("custom workflow"), 0644); err != nil {
		t.Fatal(err)
	}
	runInit(t, "--ci")
	if got, err := os.ReadFile(workflowPath); err != nil || string(got) != "custom workflow" {
		t.Fatal("overwrote an existing workflow", err)
	}
}

func TestInitWorkflowRefusesDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.MkdirAll(workflowPath, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := initWorkflow(); err == nil {
		t.Fatal("reported a directory as a usable workflow")
	}
}

func TestWorkflowScripts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the workflow runs on Ubuntu")
	}
	t.Chdir(t.TempDir())
	runInit(t, "--ci")
	raw, err := os.ReadFile(workflowPath)
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Jobs map[string]struct {
			Steps []struct{ ID, Run string }
		}
	}
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	scripts := map[string]string{}
	for _, step := range spec.Jobs["apply"].Steps {
		scripts[step.ID] = step.Run
	}
	// A failed upload must still fail the step through the log filter.
	// Intercept gh locally so no test can write to GitHub.
	t.Setenv("GITHUB_REPOSITORY", "example/project")
	t.Setenv("GITHUB_REF_NAME", "trunk")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("FUNKY_API_KEY", "")
	run := func(script string, success bool) string {
		t.Helper()
		const mocks = `
funky() {
  echo '      system_prompt: "private prompt"'
  echo "uploaded"
  return 1
}
gh() {
  echo "$@"
  cat
}
`
		out, err := exec.CommandContext(t.Context(), "bash", "-eo", "pipefail", "-c", mocks+script).CombinedOutput()
		if (err == nil) != success {
			t.Fatalf("%s: %s (%v)", script, out, err)
		}
		return string(out)
	}
	if out := run(scripts["apply"], false); !strings.Contains(out, "FUNKY_API_KEY") || strings.Contains(out, "uploaded") {
		t.Fatalf("missing secret: %s", out)
	}
	t.Setenv("FUNKY_API_KEY", "key")
	if out := run(scripts["apply"], false); strings.Contains(out, "private prompt") || !strings.Contains(out, "uploaded") {
		t.Fatalf("unexpected apply log: %s", out)
	}
	run("git init -q && git -c user.name=Test -c user.email=test@example.org commit -qm start --allow-empty", true)
	if out := run(scripts["save"], true); out != "" {
		t.Fatalf("no lockfile: %s", out)
	}
	for _, lock := range []string{"first", "second"} {
		if err := os.WriteFile("funky-lock.json", []byte(lock), 0644); err != nil {
			t.Fatal(err)
		}
		out := run(scripts["save"], true)
		if !strings.Contains(out, "repos/example/project/contents/funky-lock.json") || !strings.Contains(out, "branch=trunk") ||
			!strings.HasSuffix(out, base64.StdEncoding.EncodeToString([]byte(lock))) {
			t.Fatalf("unexpected lockfile write: %s", out)
		}
		if lock == "first" && strings.Contains(out, "sha=") {
			t.Fatalf("unexpected SHA on create: %s", out)
		}
		if lock == "second" && !strings.Contains(out, "sha="+strings.TrimSpace(run("git rev-parse HEAD:funky-lock.json", true))) {
			t.Fatalf("missing previous SHA on update: %s", out)
		}
		run("git add funky-lock.json && git -c user.name=Test -c user.email=test@example.org commit -qm lock", true)
		if out := run(scripts["save"], true); out != "" {
			t.Fatalf("wrote unchanged lockfile: %s", out)
		}
	}
}
