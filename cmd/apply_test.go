package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/funkyhq/cli/internal/apply"
	"github.com/funkyhq/cli/internal/funky"
)

func runApply(t *testing.T, input string, args ...string) (string, error) {
	t.Helper()
	c := newApplyCmd()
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
				if cfg.SystemPrompt == nil || *cfg.SystemPrompt != prompt || body["expected_version"] != nil {
					t.Errorf("unexpected creation %s", buf)
				}
			} else {
				if string(body["system_prompt"]) != "null" || string(body["expected_version"]) != "2" {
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
	if out, err := run("no\n"); err == nil || !strings.Contains(out, "cancelled") {
		t.Fatal(out, err)
	}
	if _, err := os.Stat(lock); !os.IsNotExist(err) || writes.Load() != 0 {
		t.Fatal("preview or cancellation wrote state", err)
	}
	if out, err := run("yes\n"); err != nil || !strings.Contains(out, "agent_test v1") {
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
