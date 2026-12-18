package apply

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/funkyhq/cli/internal/funky"
)

// cloud only accepts full replacements with a matching expected version.
// There are no name lookups. Revisions keep the existing skill ID.
type cloud struct {
	agents       []funky.AgentConfig
	skills       []funky.Skill
	writes       []string
	fail         string
	disconnected bool
	deduplicate  bool
}

func (c *cloud) ListAgentConfigs(context.Context) ([]funky.AgentConfig, error) { return c.agents, nil }
func (c *cloud) ListSkills(context.Context) ([]funky.Skill, error)             { return c.skills, nil }
func (c *cloud) ListHarnesses(context.Context) ([]funky.Harness, error) {
	h := funky.Harness{ID: "claude-code", Connected: !c.disconnected, BYOKProviders: []string{"anthropic"}}
	h.Models = append(h.Models, funky.HarnessModel{ID: "claude-haiku-5-5"})
	return []funky.Harness{h}, nil
}
func (c *cloud) CreateAgentConfig(ctx context.Context, a funky.AgentSpec) (*funky.AgentConfig, error) {
	if a.Name == c.fail {
		return nil, errors.New("create failed")
	}
	cfg := funky.AgentConfig{AgentSpec: a, ID: fmt.Sprintf("agent_%d", len(c.agents)+1), Version: 1}
	c.agents = append(c.agents, cfg)
	c.writes = append(c.writes, cfg.ID)
	return &cfg, nil
}
func (c *cloud) UpdateAgentConfig(ctx context.Context, id string, a funky.AgentSpec, v int) (*funky.AgentConfig, error) {
	for i, cfg := range c.agents {
		if cfg.ID != id {
			continue
		}
		if cfg.Version != v {
			return nil, &funky.APIError{Status: 409, Code: "agent_config_version_conflict", Param: "expected_version", Message: "review again"}
		}
		cfg.AgentSpec = a
		cfg.Version++
		c.agents[i] = cfg
		c.writes = append(c.writes, id)
		return &cfg, nil
	}
	return nil, errors.New("no such agent")
}
func (c *cloud) CreateSkill(ctx context.Context, raw []byte) (*funky.Skill, error) {
	skill := funky.Skill{ID: fmt.Sprintf("skill_%032d", len(c.skills)+1), Version: 1, Name: "report", SHA256: "normalized-by-server"}
	c.skills = append(c.skills, skill)
	c.writes = append(c.writes, skill.ID)
	return &skill, nil
}
func (c *cloud) GetSkillVersion(ctx context.Context, id string, version int) (*funky.Skill, error) {
	for _, s := range c.skills {
		if s.ID == id && version > 0 && version <= s.Version {
			s.Version, s.FileCount, s.SizeBytes = version, 1, 100
			return &s, nil
		}
	}
	return nil, errors.New("no such skill revision")
}

func (c *cloud) UpdateSkill(ctx context.Context, id string, raw []byte, v int) (*funky.Skill, error) {
	for i, s := range c.skills {
		if s.ID != id {
			continue
		}
		if s.Version != v {
			return nil, &funky.APIError{Status: 409, Code: "skill_version_conflict", Message: "review again"}
		}
		if !c.deduplicate {
			s.Version++
			c.skills[i] = s
			c.writes = append(c.writes, id)
		}
		return &s, nil
	}
	return nil, errors.New("no such skill")
}

func (c *cloud) ArchiveAgentConfig(ctx context.Context, id string) error {
	for i, a := range c.agents {
		if a.ID == id {
			c.agents[i].ArchivedAt = "2026-12-16T01:00:00Z"
			c.writes = append(c.writes, "archive "+id)
			return nil
		}
	}
	return errors.New("no such agent")
}

func (c *cloud) DeleteSkill(ctx context.Context, id string) error {
	for _, a := range c.agents {
		if a.ArchivedAt == "" && slices.Contains(a.SkillIDs, id) {
			return errors.New("skill in use")
		}
	}
	c.skills = slices.DeleteFunc(c.skills, func(s funky.Skill) bool { return s.ID == id })
	c.writes = append(c.writes, "delete "+id)
	return nil
}

const basic = "harness: claude-code\nmodel: claude-haiku-5-5\n"

func write(t *testing.T, root, file, body string) {
	t.Helper()
	path := filepath.Join(root, file)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}
func read(t *testing.T, root, file string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, file))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

var origin = Origin{BaseURL: "https://api.test", OrganizationID: "org", ProjectID: "project"}

func lockFor(t *testing.T, root string) *Lock {
	t.Helper()
	l, err := ReadLock(filepath.Join(root, DefaultLockFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Bind(origin); err != nil {
		t.Fatal(err)
	}
	return l
}
func (c *cloud) plan(t *testing.T, root string, force bool) (*Plan, error) {
	t.Helper()
	return c.selectPlan(t, root, Options{Force: force}, ".")
}

func (c *cloud) selectPlan(t *testing.T, root string, opts Options, paths ...string) (*Plan, error) {
	t.Helper()
	lock := lockFor(t, root)
	files, err := lock.LoadFiles(root, paths)
	if err != nil {
		return nil, err
	}
	return Build(t.Context(), c, lock, files, opts)
}

func (c *cloud) run(t *testing.T, root string, force bool, want ...Action) *Plan {
	t.Helper()
	p, err := c.plan(t, root, force)
	if err != nil {
		t.Fatal(err)
	}
	var actions []Action
	for _, ch := range p.Changes {
		actions = append(actions, ch.Action)
	}
	if !slices.Equal(actions, want) {
		t.Fatalf("actions = %v want %v; plan: %+v", actions, want, p.Changes)
	}
	if err := p.Execute(t.Context(), c, func(Change) {}); err != nil {
		t.Fatal(err, p.Conflicts)
	}
	return p
}

func TestDuplicateNamesBoundByPathAcrossCheckouts(t *testing.T) {
	root := t.TempDir()
	c := &cloud{}
	const body = basic + "name: Reviewer\nsystem_prompt: private instructions\n"
	const a, b = "agents/api.yaml", "agents/web.yml"
	write(t, root, a, body)
	write(t, root, b, body)
	// A remote agent made in the console has no binding, even with the same name.
	c.agents = []funky.AgentConfig{{ID: "foreign", Version: 3, AgentSpec: funky.AgentSpec{Name: "Reviewer"}}}
	c.run(t, root, false, Create, Create)
	saved := read(t, root, DefaultLockFile)
	if strings.Contains(saved, "private instructions") {
		t.Fatal("prompt leaked to lockfile")
	}
	clone := t.TempDir()
	for _, file := range []string{a, b, DefaultLockFile} {
		write(t, clone, file, read(t, root, file))
	}
	c.run(t, clone, false, Unchanged, Unchanged)
	write(t, clone, a, basic+"name: API reviewer\n")
	p := c.run(t, clone, false, Update, Unchanged)
	if !strings.Contains(strings.Join(p.Changes[0].Diff, " "), "system_prompt: \"private instructions\" → null") {
		t.Fatal(p.Changes[0].Diff)
	}
	if !slices.Equal(c.writes, []string{"agent_2", "agent_3", "agent_2"}) || c.agents[1].SystemPrompt != nil || c.agents[2].Version != 1 {
		t.Fatal(c.writes, c.agents)
	}
	if err := os.Rename(filepath.Join(clone, b), filepath.Join(clone, "agents/moved.yml")); err != nil {
		t.Fatal(err)
	}
	moved := c.run(t, clone, false, Unchanged, Create)
	if len(moved.Warnings) != 1 || !strings.Contains(moved.Warnings[0], b) || len(lockFor(t, clone).Resources) != 3 {
		t.Fatal(moved)
	}
}

func TestPlanKeepsPromptMarkupAndEscapesControlCharacters(t *testing.T) {
	prompt := "<note>a < b && c > d</note>\n\x1b[31m"
	before := funky.AgentSpec{SystemPrompt: &prompt}
	after := funky.AgentSpec{SystemPrompt: new("x & y")}
	got := diff(&before, after)
	want := `system_prompt: "<note>a < b && c > d</note>\n\u001b[31m" → "x & y"`
	if !slices.Equal(got, []string{want}) {
		t.Fatalf("plan = %q, want %q", got, want)
	}
}

func TestCancelReleasesGuardAndKeepsCompletedChanges(t *testing.T) {
	root := t.TempDir()
	write(t, root, "agents/a.yaml", basic)
	write(t, root, "agents/b.yaml", basic)
	c := &cloud{}
	p, err := c.plan(t, root, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = p.Execute(ctx, c, func(Change) { cancel() })
	if !errors.Is(err, context.Canceled) || len(c.writes) != 1 {
		t.Fatalf("cancellation returned %v after writes %v", err, c.writes)
	}
	c.run(t, root, false, Unchanged, Create)
}

func TestPartialApplyPersistsEverySuccess(t *testing.T) {
	root := t.TempDir()
	write(t, root, "agents/a.yaml", basic)
	write(t, root, "agents/b.yaml", basic)
	c := &cloud{fail: "b"}
	p, err := c.plan(t, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Execute(t.Context(), c, func(Change) {}); err == nil || !strings.Contains(err.Error(), "b.yaml") {
		t.Fatal(err)
	}
	if got := lockFor(t, root).Resources; len(got) != 1 || got["./agents/a.yaml"].ID != "agent_1" {
		t.Fatal(got)
	}
	c.fail = ""
	c.run(t, root, false, Unchanged, Create)
	if len(c.writes) != 2 {
		t.Fatal(c.writes)
	}
}

func TestDriftAndForceStillCheckExpectedVersion(t *testing.T) {
	root := t.TempDir()
	write(t, root, "agents/a.yaml", basic)
	c := &cloud{}
	c.run(t, root, false, Create)
	saved := read(t, root, DefaultLockFile)
	c.agents[0].Name = "external"
	c.agents[0].Version++
	p, err := c.plan(t, root, false)
	if err != nil || len(p.Conflicts) != 1 {
		t.Fatal(p, err)
	}
	if err := p.Execute(t.Context(), c, func(Change) {}); err == nil {
		t.Fatal("expected refusal")
	}
	p, err = c.plan(t, root, true)
	if err != nil {
		t.Fatal(err)
	}
	c.agents[0].Version++
	err = p.Execute(t.Context(), c, func(Change) {})
	var conflict *funky.APIError
	if !errors.As(err, &conflict) || conflict.Status != 409 || read(t, root, DefaultLockFile) != saved {
		t.Fatal(err)
	}
	c.run(t, root, true, Update)
	if c.agents[0].Name != "a" || lockFor(t, root).Resources["./agents/a.yaml"].Version != 4 {
		t.Fatal(c.agents)
	}
	c.agents[0].Version++
	c.run(t, root, false, Refresh)
	if len(c.writes) != 2 || lockFor(t, root).Resources["./agents/a.yaml"].Version != 5 {
		t.Fatal("expected only the saved version to change", c.writes)
	}
	c.run(t, root, false, Unchanged)
	c.agents[0].ArchivedAt = "2026-12-16T01:00:00Z"
	if p, err := c.plan(t, root, false); err != nil || len(p.Conflicts) != 1 {
		t.Fatal(p, err)
	}
	c.run(t, root, true, Create)
	if len(c.agents) != 2 || c.agents[0].ArchivedAt == "" {
		t.Fatal(c.agents)
	}
}

func TestValidateHarnessAndPreserveBilling(t *testing.T) {
	root := t.TempDir()
	c := &cloud{disconnected: true}
	const path = "agents/a.yaml"
	for body, why := range map[string]string{basic: "not connected", basic + "byok_provider: missing\n": "byok_provider", "harness: claude-code\nmodel: bad\n": "model", "harness: bad\nmodel: bad\n": "unknown harness"} {
		write(t, root, path, body)
		if _, err := c.plan(t, root, false); err == nil || !strings.Contains(err.Error(), why) {
			t.Fatal(err, why)
		}
	}
	write(t, root, path, basic+"byok_provider: anthropic\n")
	c.run(t, root, false, Create)
	write(t, root, path, basic+"system_prompt: Hello\n")
	c.run(t, root, false, Update)
	if *c.agents[0].BYOKProvider != "anthropic" {
		t.Fatal("lost billing provider")
	}
	c.disconnected = false
	write(t, root, path, basic+"byok_provider: null\n")
	c.run(t, root, false, Update)
	if c.agents[0].BYOKProvider != nil {
		t.Fatal("explicit null should switch billing")
	}
}

func TestAgentVaultIDs(t *testing.T) {
	root := t.TempDir()
	c := &cloud{}
	const path = "agents/a.yaml"
	write(t, root, path, basic+"vault_ids: [vlt_b, vlt_A-1]\n")
	p := c.run(t, root, false, Create)
	if !slices.Contains(p.Changes[0].Diff, `vault_ids: ["vlt_A-1","vlt_b"]`) {
		t.Fatal(p.Changes[0].Diff)
	}
	// Neither the YAML order nor the order returned by Cloud matters.
	write(t, root, path, basic+"vault_ids: [vlt_A-1, vlt_b]\n")
	slices.Reverse(c.agents[0].VaultIDs)
	c.run(t, root, false, Unchanged)

	write(t, root, path, basic+"vault_ids: [vlt_c]\n")
	p = c.run(t, root, false, Update)
	if !slices.Equal(p.Changes[0].Diff, []string{`vault_ids: ["vlt_A-1","vlt_b"] → ["vlt_c"]`}) {
		t.Fatal(p.Changes[0].Diff)
	}
	write(t, root, path, basic)
	c.run(t, root, false, Unchanged)
	write(t, root, path, basic+"vault_ids: []\n")
	p = c.run(t, root, false, Update)
	if !slices.Equal(p.Changes[0].Diff, []string{`vault_ids: ["vlt_c"] → []`}) {
		t.Fatal(p.Changes[0].Diff)
	}
	if ids := c.agents[0].VaultIDs; ids == nil || len(ids) != 0 {
		t.Fatalf("expected an empty list, got %#v", ids)
	}
	write(t, root, path, basic)
	c.run(t, root, false, Unchanged)
}

func TestPruneOnlyRemovedBindingsAndCheckVersionAgain(t *testing.T) {
	root := t.TempDir()
	c := &cloud{}
	write(t, root, "agents/a.yaml", basic+"skills: [report]\n")
	write(t, root, folder, manifest)
	c.run(t, root, false, Create, Create)
	c.agents = append(c.agents, funky.AgentConfig{ID: "agent_other", Version: 1, AgentSpec: funky.AgentSpec{Name: "a"}})
	c.writes = nil
	for _, file := range []string{"agents/a.yaml", "skills/report"} {
		if err := os.RemoveAll(filepath.Join(root, file)); err != nil {
			t.Fatal(err)
		}
	}

	plan := func(opts Options) *Plan {
		t.Helper()
		p, err := c.selectPlan(t, root, opts)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := plan(Options{}); len(p.Warnings) != 2 || len(p.Changes) != 0 {
		t.Fatal(p)
	}
	exec := func(p *Plan) error { return p.Execute(t.Context(), c, func(Change) {}) }
	p := plan(Options{Prune: true})
	if len(p.Changes) != 2 || p.Changes[0].Action != Archive || p.Changes[1].Action != Delete {
		t.Fatal(p)
	}
	c.agents[0].Version++
	if err := exec(p); err == nil || len(c.writes) != 0 {
		t.Fatal("archived an agent edited after planning", err)
	}
	if p := plan(Options{Prune: true}); len(p.Conflicts) != 1 || exec(p) == nil {
		t.Fatal(p)
	}
	skillID := c.skills[0].ID
	if err := exec(plan(Options{Prune: true, Force: true})); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.writes, []string{"archive agent_1", "delete " + skillID}) || len(lockFor(t, root).Resources) != 0 || c.agents[1].ArchivedAt != "" {
		t.Fatal(c.writes, c.agents)
	}
}

func TestPruneRefusesSkillStillListedByID(t *testing.T) {
	root := t.TempDir()
	c := &cloud{}
	write(t, root, "agents/a.yaml", basic+"skills: [report]\n")
	write(t, root, folder, manifest)
	c.run(t, root, false, Create, Create)
	write(t, root, "agents/a.yaml", basic+"skill_ids: ["+c.skills[0].ID+"]\n")
	if err := os.RemoveAll(filepath.Join(root, "skills/report")); err != nil {
		t.Fatal(err)
	}
	p, err := c.selectPlan(t, root, Options{Force: true, Prune: true})
	if err != nil || len(p.Conflicts) != 1 || p.Execute(t.Context(), c, func(Change) {}) == nil {
		t.Fatal(p, err)
	}

	// A console agent can also depend on this skill. Don't archive the
	// managed agent before learning that the upload is still in use.
	external := c.agents[0]
	external.ID = "agent_console"
	c.agents = append(c.agents, external)
	if err := os.Remove(filepath.Join(root, "agents/a.yaml")); err != nil {
		t.Fatal(err)
	}
	p, err = c.selectPlan(t, root, Options{Prune: true})
	if err != nil || len(p.Conflicts) != 1 || !strings.Contains(p.Conflicts[0], external.ID) || p.Execute(t.Context(), c, func(Change) {}) == nil {
		t.Fatal(p, err)
	}
	if c.agents[0].ArchivedAt != "" {
		t.Fatal("archived before checking external references")
	}
}
