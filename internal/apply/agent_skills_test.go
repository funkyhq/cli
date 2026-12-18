package apply

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/funkyhq/cli/internal/funky"
)

const manifest = "---\nname: report\ndescription: Write reports.\n---\n"
const folder = "skills/report/SKILL.md"

func TestSkillUploadsArePinnedAndChangesPropagate(t *testing.T) {
	root := t.TempDir()
	c := &cloud{}
	write(t, root, "agents/a.yaml", basic+"skills: [report]\n")
	if _, err := c.plan(t, root, false); err == nil || !strings.Contains(err.Error(), "no skill folder") {
		t.Fatal(err)
	}
	write(t, root, folder, manifest)
	write(t, root, "agents/b.yaml", basic)
	c.run(t, root, false, Create, Create, Create)
	id := c.skills[0].ID
	if c.agents[0].SkillIDs[0] != id || c.agents[0].SkillVersions[id] != 1 {
		t.Fatal(c.agents)
	}
	c.run(t, root, false, Unchanged, Unchanged, Unchanged)
	write(t, root, folder, manifest+"New instructions.")
	c.run(t, root, false, Update, Update, Unchanged)
	if len(c.skills) != 1 || c.skills[0].Version != 2 || c.agents[0].SkillIDs[0] != id ||
		c.agents[0].SkillVersions[id] != 2 || c.agents[1].Version != 1 {
		t.Fatal(c.agents)
	}
	c.run(t, root, false, Unchanged, Unchanged, Unchanged)
	write(t, root, "agents/a.yaml", basic)
	c.run(t, root, false, Unchanged, Update, Unchanged)
	if len(c.agents[0].SkillIDs) > 0 {
		t.Fatal(c.agents[0])
	}
}

func TestExplicitSkillIDs(t *testing.T) {
	root := t.TempDir()
	const id = "skill_11111111111111111111111111111111"
	c := &cloud{}
	write(t, root, "agents/a.yaml", basic+"skill_ids: ["+id+"]\n")
	if _, err := c.plan(t, root, false); err == nil || !strings.Contains(err.Error(), id) {
		t.Fatal(err)
	}
	c.skills = []funky.Skill{{ID: id, Version: 1, Name: "report"}}
	c.run(t, root, false, Create)
	if c.agents[0].SkillIDs[0] != id {
		t.Fatal(c.agents)
	}
	write(t, root, folder, manifest)
	write(t, root, "agents/a.yaml", basic+"skill_ids: ["+id+"]\nskills: [report]\n")
	if _, err := c.plan(t, root, false); err == nil || !strings.Contains(err.Error(), "duplicate skill name") {
		t.Fatal(err)
	}
}

func TestPathSelectionAndSharedUploads(t *testing.T) {
	root := t.TempDir()
	c := &cloud{}
	const team = "apps/a/reviewer.yaml"
	const other = "apps/b/reviewer.yaml"
	const shared = ".claude/skills/report"
	const private = "apps/b/report"
	write(t, root, shared+"/SKILL.md", manifest)
	write(t, root, private+"/SKILL.md", manifest+"Private")
	write(t, root, team, basic+"skills: ['../../.claude/skills/*']\n")
	write(t, root, other, basic+"skills: [./report]\n")
	run := func(paths ...string) *Plan {
		t.Helper()
		p, err := c.selectPlan(t, root, Options{}, paths...)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Warnings) != 0 {
			t.Fatal(p.Warnings)
		}
		if err := p.Execute(t.Context(), c, func(Change) {}); err != nil {
			t.Fatal(err)
		}
		return p
	}

	run(team, shared, team)
	if len(c.agents) != 1 || len(c.skills) != 1 || c.agents[0].SkillIDs[0] != c.skills[0].ID {
		t.Fatal(c.writes)
	}
	// A bare apply only follows the tracked paths and their dependencies.
	run()
	if len(c.writes) != 2 {
		t.Fatal(c.writes)
	}
	run(".")
	bound := lockFor(t, root).Resources
	if len(bound) != 4 || bound["./"+shared].ID != c.skills[0].ID || bound["./"+private].ID != c.skills[1].ID ||
		c.agents[1].SkillIDs[0] != c.skills[1].ID || bound["./"+team].ID == bound["./"+other].ID {
		t.Fatal(bound)
	}

	write(t, root, shared+"/instructions.txt", "new rules")
	run("apps/a")
	if len(c.skills) != 2 || c.agents[0].Version != 2 || c.agents[0].SkillVersions[c.skills[0].ID] != 2 || c.agents[1].Version != 1 {
		t.Fatal(c.writes)
	}
	run(".")
	if len(c.writes) != 6 {
		t.Fatal("unexpected writes on repeat", c.writes)
	}
	write(t, root, team, basic+"skills: [../../.claude/skills/report, ../b/report]\n")
	if _, err := c.selectPlan(t, root, Options{}, team); err == nil || !strings.Contains(err.Error(), "duplicate skill name") {
		t.Fatal(err)
	}
}

func TestPruneRespectsSelectedPaths(t *testing.T) {
	root := t.TempDir()
	c := &cloud{}
	write(t, root, "z/team.yaml", basic+"skills: [../a/report]\n")
	write(t, root, "a/report/SKILL.md", manifest)
	write(t, root, "another/team.yaml", basic)
	c.run(t, root, false, Create, Create, Create)
	for _, file := range []string{"z/team.yaml", "a/report", "another/team.yaml"} {
		if err := os.RemoveAll(filepath.Join(root, file)); err != nil {
			t.Fatal(err)
		}
	}
	p, err := c.selectPlan(t, root, Options{}, "z/team.yaml")
	if err != nil || len(p.Changes) != 0 || len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "./z/team.yaml") {
		t.Fatal("expected a warning for only the selected missing agent", p, err)
	}
	p, err = c.selectPlan(t, root, Options{Prune: true}, "a")
	if err != nil || len(p.Conflicts) != 1 || len(p.Changes) != 1 || p.Changes[0].Action != Delete {
		t.Fatal("skill is still referenced by an unselected agent", p, err)
	}
	p, err = c.selectPlan(t, root, Options{Prune: true}, "a/report", "z/team.yaml")
	if err != nil || len(p.Changes) != 2 || p.Changes[0].Action != Archive || p.Changes[1].Action != Delete {
		t.Fatal(p, err)
	}
	if err := p.Execute(t.Context(), c, func(Change) {}); err != nil {
		t.Fatal(err)
	}
	got := lockFor(t, root).Resources
	if len(got) != 1 || got["./another/team.yaml"].ID != c.agents[0].ID || c.agents[0].ArchivedAt != "" {
		t.Fatal(got)
	}
}
