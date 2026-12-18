package cmd

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/funkyhq/cli/internal/apply"
)

func TestCompactDetailPreservesEdit(t *testing.T) {
	prefix := strings.Repeat("中", 240)
	got := compactDetail("system_prompt: " + prefix + "before → " + prefix + "after")
	if !strings.Contains(got, "before") || !strings.Contains(got, "after") || !strings.Contains(got, "--verbose") {
		t.Fatal(got)
	}
}

func TestInteractiveDiscoveryAndDetails(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("FUNKY_API_KEY", "test-key")
	var writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/skills":
			fmt.Fprint(w, `{"data":[{"id":"skill_one","version":1,"name":"first"}]}`)
		case "GET /v1/harnesses":
			fmt.Fprint(w, `{"data":[{"id":"codex","connected":true,"models":[{"id":"new"}]}]}`)
		case "GET /v1/agent-configs":
			fmt.Fprint(w, `{"data":[]}`)
		case "POST /v1/skills":
			writes.Add(1)
			fmt.Fprint(w, `{"id":"skill_one","version":1,"name":"first"}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("FUNKY_API_URL", server.URL)
	for _, dir := range []string{"first", ".local/secret", "agents"} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("first/SKILL.md", "---\nname: first\ndescription: First\n---\n")
	write(".local/secret/SKILL.md", "ignored")
	if out, err := runApply(t, "y\ny\n"); err != nil || !strings.Contains(out, "Untracked resources") ||
		!strings.Contains(out, "./first") || strings.Contains(out, "secret") || writes.Load() != 1 {
		t.Fatal(out, err)
	}

	// Declining discovery must leave an invalid untracked file alone.
	write("agents/review.yaml", "invalid: [")
	if out, err := runApply(t, "n\n"); err != nil || !strings.Contains(out, "./agents/review.yaml") ||
		strings.Contains(out, "./first") || !strings.Contains(out, "No changes.") {
		t.Fatal(out, err)
	}
	if _, err := runApply(t, "yes\n"); err == nil || !strings.Contains(err.Error(), "review.yaml") {
		t.Fatal(err)
	}

	prompt := "private text " + strings.Repeat("x", 200) + " end-of-prompt"
	write("agents/review.yaml", "harness: codex\nmodel: new\nsystem_prompt: "+prompt+"\n")
	for _, args := range [][]string{{"--dry-run"}, {"--yes"}} {
		out, err := runApply(t, "y\ny\n", args...)
		if err != nil || strings.Contains(out, "review.yaml") || !strings.Contains(out, "No changes.") {
			t.Fatal(out, err)
		}
	}
	if out, err := runApply(t, "y\nn\n"); err == nil || strings.Contains(out, "private text") || !strings.Contains(out, "(d)etails") {
		t.Fatal(out, err)
	}
	if out, err := runApply(t, "y\nd\ndetails\nn\n"); err == nil || strings.Count(out, "private text") != 1 ||
		strings.Contains(out, "end-of-prompt") || strings.Count(out, "Apply these changes?") != 3 {
		t.Fatal(out, err)
	}
	for _, flag := range []string{"--verbose", "-v"} {
		out, err := runApply(t, "n\n", flag, ".")
		if err == nil || !strings.Contains(out, prompt) || !strings.Contains(out, "./first") || strings.Contains(out, "Untracked resources") {
			t.Fatal(out, err)
		}
	}
	if out, err := runApply(t, "", "--dry-run", "."); err != nil || !strings.Contains(out, "private text") || strings.Contains(out, "Apply these changes?") {
		t.Fatal(out, err)
	}
	if out, err := runApply(t, "", "."); err == nil || !strings.Contains(err.Error(), "without a terminal") || strings.Contains(out, "Apply these changes?") {
		t.Fatal(out, err)
	}
	lock, err := apply.ReadLock(apply.DefaultLockFile)
	if err != nil || len(lock.Resources) != 1 || writes.Load() != 1 {
		t.Fatal(lock, err)
	}
}
