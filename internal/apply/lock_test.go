package apply

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLockfileOriginAndConcurrentWriters(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, DefaultLockFile)
	initial := lockFor(t, root)
	release, err := initial.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockFor(t, root).Begin(); err == nil || !strings.Contains(err.Error(), path+".writing") || !strings.Contains(err.Error(), "If no other apply is running") {
		t.Fatalf("expected a second writer to receive safe recovery instructions, got %v", err)
	}
	release()
	write(t, root, "agents/a.yaml", basic)
	c := &cloud{}
	c.run(t, root, false, Create)
	if _, err := initial.Begin(); err == nil {
		t.Fatal("accepted stale plan")
	}
	for _, other := range []Origin{{BaseURL: "different"}, {BaseURL: origin.BaseURL, ProjectID: "elsewhere"}, {BaseURL: origin.BaseURL, OrganizationID: "elsewhere"}} {
		if err := lockFor(t, root).Bind(other); err == nil {
			t.Fatal("accepted wrong origin")
		}
	}
	// An API key has no identity endpoint. Verify membership through the
	// stored ID, including on forced applies.
	a, err := lockFor(t, root).LoadFiles(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	keyLock, err := ReadLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := keyLock.Bind(Origin{BaseURL: origin.BaseURL}); err != nil {
		t.Fatal(err)
	}
	if _, err := Build(t.Context(), c, keyLock, a, Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := Build(t.Context(), &cloud{}, keyLock, a, Options{Force: true}); err == nil || !strings.Contains(err.Error(), "cannot verify") {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := keyLock.Begin(); err == nil {
		t.Fatal("accepted vanished lockfile")
	}
}

func TestMalformedLockDoesNotPlanCreates(t *testing.T) {
	root := t.TempDir()
	write(t, root, "agents/a.yaml", basic)
	write(t, root, "agents/b.yaml", basic)
	c := &cloud{}
	c.run(t, root, false, Create, Create)
	valid := read(t, root, DefaultLockFile)
	bad := []string{"", "{}", "null", valid + "{}", strings.Replace(valid, "agent_2", "agent_1", 1), strings.Replace(valid, "\"version\": 1", "\"version\": 42", 1)}
	for _, file := range []string{"../outside.yaml", "./../outside.yaml", ".//absolute.yaml", "./a/../b.yaml", "./.git/test.yaml", "./C:/test.yaml", `./a\\b.yaml`} {
		bad = append(bad, strings.Replace(valid, "./agents/a.yaml", file, 1))
	}
	for _, raw := range bad {
		write(t, root, DefaultLockFile, raw)
		if _, err := ReadLock(filepath.Join(root, DefaultLockFile)); err == nil {
			t.Errorf("accepted invalid lockfile %s", raw)
		}
	}
}
