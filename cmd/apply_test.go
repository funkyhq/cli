package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/funkyhq/cli/internal/apply"
	"github.com/funkyhq/cli/internal/funky"
)

func runApply(t *testing.T, input string, args ...string) (string, error) {
	t.Helper()
	c := applyCommand(func(any) bool { return input != "" })
	var buf bytes.Buffer
	c.SetArgs(args)
	c.SetIn(strings.NewReader(input))
	c.SetOut(&buf)
	c.SetErr(&buf)
	c.SilenceUsage = true
	err := c.ExecuteContext(t.Context())
	return buf.String(), err
}

func TestApplyWithProjectKey(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("FUNKY_API_KEY", "test-key")
	const lock = "staging.json"
	const filename = "agents/reviewer.yaml"
	const config = "harness: codex\nmodel: gpt-6.2-sol\n"
	const prompt = "Review the changes.\n  Cite lines.\n"
	if err := os.Mkdir("agents", 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, []byte(config+"system_prompt: |\n  Review the changes.\n    Cite lines.\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var writes atomic.Int32
	var live atomic.Pointer[funky.AgentConfig]
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Error("missing key")
		}
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /v1/harnesses":
			fmt.Fprint(w, `{"data":[{"id":"codex","connected":true,"models":[{"id":"gpt-6.2-sol"}]}]}`)
		case "GET /v1/agent-configs?include_archived=true":
			list := []*funky.AgentConfig{}
			if cfg := live.Load(); cfg != nil {
				list = append(list, cfg)
			}
			json.NewEncoder(w).Encode(map[string]any{"data": list})
		case "POST /v1/agent-configs", "PUT /v1/agent-configs/agent_test":
			writes.Add(1)
			var body map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			for key, want := range map[string]string{
				"name": `"reviewer"`, "harness": `"codex"`, "model": `"gpt-6.2-sol"`,
				"packages": `{"pip":[],"npm":[]}`, "network": `{"type":"limited","allowed_hosts":[]}`,
				"skill_ids": "[]", "byok_provider": "null",
			} {
				if string(body[key]) != want {
					t.Errorf("body %q = %s, want %s", key, body[key], want)
				}
			}
			buf, _ := json.Marshal(body)
			cfg := &funky.AgentConfig{ID: "agent_test", Version: 1}
			if err := json.Unmarshal(buf, cfg); err != nil {
				t.Error(err)
			}
			if r.Method == "POST" {
				if cfg.SystemPrompt == nil || *cfg.SystemPrompt != prompt ||
					body["expected_version"] != nil || string(body["vault_ids"]) != "[]" {
					t.Errorf("unexpected creation %s", buf)
				}
			} else {
				if string(body["system_prompt"]) != "null" || string(body["expected_version"]) != "2" ||
					string(body["vault_ids"]) != `["vlt_team"]` {
					t.Errorf("unexpected replacement %s", buf)
				}
				cfg.Version = 3
			}
			live.Store(cfg)
			json.NewEncoder(w).Encode(cfg)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("FUNKY_API_URL", server.URL+"/")
	run := func(input string, args ...string) (string, error) {
		return runApply(t, input, append([]string{"--lock-file", lock}, args...)...)
	}
	if out, err := run("", "--dry-run", "--yes", "."); err != nil || !strings.Contains(out, "system_prompt") {
		t.Fatal(out, err)
	}
	if out, err := run("no\n", "."); err == nil || !strings.Contains(out, "cancelled") {
		t.Fatal(out, err)
	}
	if _, err := os.Stat(lock); !os.IsNotExist(err) || writes.Load() != 0 {
		t.Fatal("preview or cancellation wrote state", err)
	}
	if out, err := run("yes\nyes\n"); err != nil || !strings.Contains(out, "agent_test v1") {
		t.Fatal(out, err)
	}
	if out, err := run("", "--auto-approve"); err != nil || !strings.Contains(out, "No changes.") {
		t.Fatal(out, err)
	}
	if _, err := os.Stat(apply.DefaultLockFile); !os.IsNotExist(err) {
		t.Fatal("wrote default lockfile")
	}
	raw, err := os.ReadFile(lock)
	if err != nil || bytes.Contains(raw, []byte("test-key")) || bytes.Contains(raw, []byte("Review the changes.")) {
		t.Fatal("unexpected lockfile content", err)
	}
	external := *live.Load()
	external.Version++
	external.VaultIDs = []string{"vlt_team"}
	live.Store(&external)
	if out, err := run("", "--dry-run"); err != nil || !strings.Contains(out, "refresh") || strings.Contains(out, "Conflict") {
		t.Fatal(out, err)
	}
	if saved, err := os.ReadFile(lock); err != nil || !bytes.Equal(saved, raw) {
		t.Fatal("dry run refreshed the lockfile", err)
	}
	if err := os.WriteFile(filename, []byte(config), 0644); err != nil {
		t.Fatal(err)
	}
	if out, err := run("", "--dry-run"); err != nil || !strings.Contains(out, "Conflict") {
		t.Fatal(out, err)
	}
	if out, err := run("", "--yes"); err == nil || !strings.Contains(out, "refusing") || writes.Load() != 1 {
		t.Fatal(out, err)
	}
	if out, err := run("", "--force", "--yes"); err != nil || !strings.Contains(out, "agent_test v3") || writes.Load() != 2 {
		t.Fatal(out, err)
	}
}

func TestClientRejectsCredentialsInLockfileOrigin(t *testing.T) {
	t.Setenv("FUNKY_API_KEY", "test-key")
	for _, endpoint := range []string{"https://user:secret@example.org", "https://example.org?token=secret", "https://example.org#secret"} {
		t.Setenv("FUNKY_API_URL", endpoint)
		if _, _, _, err := newClient(t.Context()); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("expected a safe error", err)
		}
	}
}

func TestApplySelectsPathsAndTrackedResources(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("FUNKY_API_KEY", "test-key")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/skills":
			fmt.Fprint(w, `{"data":[{"id":"skill_one","version":1,"name":"first"}]}`)
		case "POST /v1/skills":
			fmt.Fprint(w, `{"id":"skill_one","version":1,"name":"first"}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("FUNKY_API_URL", server.URL)
	for _, path := range []string{".claude/skills/first", "tools/second"} {
		if err := os.MkdirAll(path, 0755); err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(path)
		body := "---\nname: " + name + "\ndescription: Example\n---\n"
		if err := os.WriteFile(path+"/SKILL.md", []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := runApply(t, "", "--yes"); err != nil || !strings.Contains(out, "No tracked resources") {
		t.Fatal(out, err)
	}
	if out, err := runApply(t, "", "--dry-run", "."); err != nil || strings.Contains(out, ".claude/") || !strings.Contains(out, "./tools/second") {
		t.Fatal(out, err)
	}
	if out, err := runApply(t, "", "--yes", ".claude/skills"); err != nil || !strings.Contains(out, "1 to create") {
		t.Fatal(out, err)
	}
	if out, err := runApply(t, "", "--yes"); err != nil || !strings.Contains(out, "No changes.") || strings.Contains(out, "second") {
		t.Fatal(out, err)
	}
	for _, args := range [][]string{{".", "--dry-run"}, {"--dry-run", ".claude/skills/first", "tools/second/SKILL.md"}} {
		out, err := runApply(t, "", args...)
		if err != nil || !strings.Contains(out, "1 to create, 0 to update, 1 unchanged") || !strings.Contains(out, "./tools/second") {
			t.Fatal(args, out, err)
		}
	}
	if err := os.WriteFile(".claude/skills/first/notes.txt", []byte("updated"), 0644); err != nil {
		t.Fatal(err)
	}
	if out, err := runApply(t, "", "--dry-run", "."); err != nil || !strings.Contains(out, "1 to update") || !strings.Contains(out, "./.claude/skills/first") {
		t.Fatal(out, err)
	}
}

func TestApplyFromSubdirectory(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("FUNKY_API_KEY", "test-key")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/agent-configs":
			fmt.Fprint(w, `{"data":[{"id":"agent_review","version":2,"name":"review","harness":"codex","model":"old"}]}`)
		case "GET /v1/harnesses":
			fmt.Fprint(w, `{"data":[{"id":"codex","connected":true,"models":[{"id":"new"}]}]}`)
		case "PUT /v1/agent-configs/agent_review":
			fmt.Fprint(w, `{"id":"agent_review","version":3}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("FUNKY_API_URL", server.URL)
	const key = "./app/agents/review.yaml"
	lock := apply.Lock{
		Version: 1, Origin: apply.Origin{BaseURL: server.URL},
		Resources: map[string]apply.Resource{
			key: {Kind: "agent", ID: "agent_review", Version: 2, Hash: strings.Repeat("0", 64)},
		},
	}
	raw, err := json.Marshal(lock)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(apply.DefaultLockFile, raw, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll("app/agents", 0755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{key, "untracked.yaml"} {
		if err := os.WriteFile(path, []byte("harness: codex\nmodel: new\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir("app/agents")
	for _, args := range [][]string{{"--dry-run"}, {"--dry-run", "."}, {"--dry-run", "../agents/review.yaml"}} {
		out, err := runApply(t, "", args...)
		if err != nil || !strings.Contains(out, key) || !strings.Contains(out, "0 to create, 1 to update") {
			t.Fatal(args, out, err)
		}
	}
	if out, err := runApply(t, "", "--yes", "--lock-file", apply.DefaultLockFile); err != nil || !strings.Contains(out, "No tracked resources") {
		t.Fatal(out, err)
	}
	for _, arg := range []string{"../../../outside", filepath.Join(root, key), ""} {
		if _, err := runApply(t, "", "--dry-run", arg); err == nil {
			t.Errorf("accepted invalid path %q", arg)
		}
	}
	if out, err := runApply(t, "", "--yes", "review.yaml"); err != nil || !strings.Contains(out, "agent_review v3") {
		t.Fatal(out, err)
	}
	saved, err := apply.ReadLock(filepath.Join(root, apply.DefaultLockFile))
	if err != nil || len(saved.Resources) != 1 || saved.Resources[key].Version != 3 || saved.Resources[key].ID != "agent_review" {
		t.Fatal(saved, err)
	}
	if _, err := os.Stat(apply.DefaultLockFile); !os.IsNotExist(err) {
		t.Fatal("unexpected lockfile in subdirectory", err)
	}
}

func TestFindApplyRoot(t *testing.T) {
	for _, marker := range []string{"file", "directory"} {
		t.Run(marker, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if err := os.MkdirAll("repo/app/src", 0755); err != nil {
				t.Fatal(err)
			}
			if marker == "file" {
				if err := os.WriteFile("repo/.git", []byte("gitdir: elsewhere"), 0644); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Mkdir("repo/.git", 0755); err != nil {
				t.Fatal(err)
			}
			t.Chdir("repo/app/src")
			for _, tc := range []struct{ dir, root, prefix string }{
				{"../../..", ".", "."}, // ignore a lockfile outside the repo
				{"../..", "../..", "app/src"},
				{"..", "..", "src"},
				{".", ".", "."},
			} {
				if err := os.WriteFile(filepath.Join(tc.dir, apply.DefaultLockFile), []byte("invalid"), 0644); err != nil {
					t.Fatal(err)
				}
				root, prefix, err := findApplyRoot()
				if err != nil || filepath.ToSlash(root) != tc.root || filepath.ToSlash(prefix) != tc.prefix {
					t.Fatalf("lockfile in %s: got %q %q %v", tc.dir, root, prefix, err)
				}
				if tc.dir != "../../.." {
					if _, err := runApply(t, "", "--yes"); err == nil || !strings.Contains(err.Error(), filepath.Join(root, apply.DefaultLockFile)) {
						t.Fatalf("should fail on invalid nearest lockfile: %v", err)
					}
				}
			}
		})
	}
}

func TestFindApplyRootThroughSymlink(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "repo", "agents"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "repo", apply.DefaultLockFile), nil, 0644); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(filepath.Join(root, "repo", "agents"), alias); err != nil {
		t.Skip(err)
	}
	t.Chdir(alias)
	t.Setenv("PWD", alias)
	dir, prefix, err := findApplyRoot()
	if err != nil || dir != ".." || prefix != "agents" {
		t.Fatalf("got %q %q %v", dir, prefix, err)
	}
}
