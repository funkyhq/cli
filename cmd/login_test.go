package cmd

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/zalando/go-keyring"

	"github.com/funkyhq/cli/internal/auth"
)

func TestApplyUsesApprovedCloudProject(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("agents", 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("agents/review.yaml", []byte("harness: codex\nmodel: gpt-6.2-sol\n"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FUNKY_CONFIG_DIR", t.TempDir())
	t.Setenv("FUNKY_API_KEY", "")
	t.Setenv("FUNKY_CONSOLE_URL", "")
	t.Setenv("FUNKY_API_URL", "")
	keyring.MockInit()
	if _, _, _, err := newClient(t.Context()); err == nil || !strings.Contains(err.Error(), "funky login") {
		t.Fatalf("expected a prompt to sign in, got %v", err)
	}
	var minted atomic.Int32
	console := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/console/v1/cli/access-token" || r.Header.Get("Authorization") != "Bearer fkc_saved" {
			t.Error("unexpected request to console")
		}
		minted.Add(1)
		fmt.Fprint(w, `{"access_token":"fka_short","expires_in":300,"org":{"id":"o1","name":"Acme"},"project":{"id":"p1","name":"Production"}}`)
	}))
	defer console.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fka_short" {
			t.Error("expected a short-lived token on the public API")
		}
		if r.URL.Path == "/v1/harnesses" {
			fmt.Fprint(w, `{"data":[{"id":"codex","connected":true,"models":[{"id":"gpt-6.2-sol"}]}]}`)
		} else {
			fmt.Fprint(w, `{"data":[]}`)
		}
	}))
	defer api.Close()
	t.Setenv("FUNKY_API_URL", api.URL)
	t.Setenv("FUNKY_CONSOLE_URL", console.URL)
	s := &auth.Session{Credential: "fkc_saved", Console: "https://agents.funky.dev"}
	s.Org.ID = "o1"
	s.Project.ID = "p1"
	save := func() {
		t.Helper()
		if _, err := auth.Save(s); err != nil {
			t.Fatal(err)
		}
	}
	save()
	if _, _, _, err := newClient(t.Context()); err == nil || !strings.Contains(err.Error(), "funky login") || minted.Load() != 0 {
		t.Fatalf("legacy login should require fresh approval: %v", err)
	}
	s.Console = console.URL
	s.Project.Name = "Previous name"
	save()
	if out, err := runApply(t, "", "--dry-run", "."); err != nil || !strings.Contains(out, "Acme / Production") || minted.Load() != 1 {
		t.Fatalf("plan %s, err %v, tokens %d", out, err, minted.Load())
	}
	s.Project.ID = "different"
	save()
	if _, _, _, err := newClient(t.Context()); err == nil || !strings.Contains(err.Error(), "funky login") {
		t.Fatalf("expected mismatched project to fail, got %v", err)
	}
	t.Setenv("FUNKY_API_KEY", "ci-key")
	if _, target, origin, err := newClient(t.Context()); err != nil || !strings.Contains(target, "FUNKY_API_KEY") || origin.ProjectID != "" || minted.Load() != 2 {
		t.Fatalf("key should take precedence: %s, %+v, %v", target, origin, err)
	}
}
