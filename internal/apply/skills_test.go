package apply

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/funkyhq/cli/internal/funky"
)

func TestSkillPartialFailureAndMissingUpload(t *testing.T) {
	root := t.TempDir()
	c := &cloud{fail: "a"}
	write(t, root, "agents/a.yaml", basic+"skills: [report]\n")
	write(t, root, folder, manifest)
	p, err := c.plan(t, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Execute(t.Context(), c, func(Change) {}); err == nil {
		t.Fatal("expected failure")
	}
	if len(c.skills) != 1 || lockFor(t, root).Resources["./skills/report"].ID != c.skills[0].ID {
		t.Fatal("upload was not saved")
	}
	c.fail = ""
	c.run(t, root, false, Unchanged, Create)
	c.skills = []funky.Skill{{ID: "different", Version: 1, Name: "report"}}
	p, err = c.plan(t, root, false)
	if err != nil || len(p.Conflicts) != 1 {
		t.Fatal(p, err)
	}
	c.run(t, root, true, Create, Update)
	if c.agents[0].SkillIDs[0] == "different" {
		t.Fatal("adopted untracked skill")
	}
}

func TestLegacySkillLockUpgradesInPlace(t *testing.T) {
	root := t.TempDir()
	c := &cloud{}
	write(t, root, folder, manifest)
	c.run(t, root, false, Create)
	const key = "./skills/report"
	lock := lockFor(t, root)
	saved := lock.Resources[key]
	saved.Version = 0 // omits version, as older lockfiles did
	lock.Resources[key] = saved
	if err := lock.save(); err != nil {
		t.Fatal(err)
	}
	c.run(t, root, false, Refresh)
	got := lockFor(t, root).Resources[key]
	if got.Version != 1 || got.ID != saved.ID || len(c.writes) != 1 {
		t.Fatal("expected migration without a second upload", got, c.writes)
	}
	c.run(t, root, false, Unchanged)
}

func TestSkillDriftAndConcurrentUpdate(t *testing.T) {
	root := t.TempDir()
	c := &cloud{}
	write(t, root, folder, manifest)
	c.run(t, root, false, Create)
	before := read(t, root, DefaultLockFile)
	c.skills[0].Version++
	p, err := c.plan(t, root, false)
	if err != nil || len(p.Conflicts) != 1 {
		t.Fatal(p, err)
	}
	p, err = c.plan(t, root, true)
	if err != nil || len(p.Warnings) != 1 || p.Changes[0].Version != 2 {
		t.Fatal(p, err)
	}
	c.skills[0].Version++
	var conflict *funky.APIError
	err = p.Execute(t.Context(), c, func(Change) {})
	if !errors.As(err, &conflict) || conflict.Code != "skill_version_conflict" || read(t, root, DefaultLockFile) != before {
		t.Fatal("stale update should leave the original lockfile intact", err)
	}
	c.run(t, root, true, Update)
	if got := lockFor(t, root).Resources["./skills/report"]; got.Version != 4 || got.ID != c.skills[0].ID {
		t.Fatal(got)
	}
}

func TestSkillRevisionReturnedByCloudControlsAgentPin(t *testing.T) {
	root := t.TempDir()
	c := &cloud{}
	write(t, root, folder, manifest)
	write(t, root, "agents/a.yaml", basic+"skills: [report]\n")
	c.run(t, root, false, Create, Create)
	c.deduplicate = true
	write(t, root, folder, manifest+"\n")
	c.run(t, root, false, Update, Update)
	c.run(t, root, false, Unchanged, Unchanged)
	if len(c.writes) != 2 || c.agents[0].SkillVersions[c.skills[0].ID] != 1 {
		t.Fatal("deduplicated revision must not update the agent", c.writes)
	}

	c.deduplicate = false
	write(t, root, folder, manifest+"changed")
	p, err := c.plan(t, root, false)
	if err != nil {
		t.Fatal(err)
	}
	// The upload succeeds, but a concurrent edit blocks the agent update.
	c.agents[0].Version++
	if err := p.Execute(t.Context(), c, func(Change) {}); err == nil {
		t.Fatal("expected agent version conflict")
	}
	if got := lockFor(t, root).Resources["./skills/report"]; got.Version != 2 || got.ID != c.skills[0].ID {
		t.Fatal("did not save the successful revision", got)
	}
	c.run(t, root, true, Unchanged, Update)
	if len(c.skills) != 1 || c.skills[0].Version != 2 || c.agents[0].SkillVersions[c.skills[0].ID] != 2 {
		t.Fatal("retry should only repin the agent", c.writes)
	}
}

func TestExplicitSkillPinPreservedAndSelectable(t *testing.T) {
	root := t.TempDir()
	const id = "skill_11111111111111111111111111111111"
	const agent = "agents/a.yaml"
	const body = basic + "skill_ids: [" + id + "]\n"
	c := &cloud{skills: []funky.Skill{{ID: id, Version: 2, Name: "report"}}}
	write(t, root, agent, body)
	c.run(t, root, false, Create)
	c.skills[0].Version++
	c.skills[0].FileCount = 257 // the pinned revision still fits
	c.run(t, root, false, Unchanged)
	if c.agents[0].SkillVersions[id] != 2 {
		t.Fatal(c.agents)
	}
	write(t, root, agent, body+"skill_versions: {"+id+": 1}\n")
	c.run(t, root, false, Update)
	if c.agents[0].SkillVersions[id] != 1 {
		t.Fatal(c.agents)
	}
	for _, v := range []string{"0", "-1", "1.5", "4", "2147483648"} {
		write(t, root, agent, body+"skill_versions: {"+id+": "+v+"}\n")
		if _, err := c.plan(t, root, false); err == nil {
			t.Errorf("accepted invalid revision %s", v)
		}
	}
	write(t, root, agent, basic+"skill_versions: {"+id+": 1}\n")
	if _, err := c.plan(t, root, false); err == nil {
		t.Error("accepted pin outside skill_ids")
	}
}

func TestPruneRechecksRevision(t *testing.T) {
	root := t.TempDir()
	c := &cloud{}
	write(t, root, folder, manifest)
	c.run(t, root, false, Create)
	if err := os.RemoveAll(filepath.Join(root, "skills")); err != nil {
		t.Fatal(err)
	}
	p, err := c.selectPlan(t, root, Options{Prune: true}, ".")
	if err != nil || len(p.Conflicts) != 0 {
		t.Fatal(p, err)
	}
	c.skills[0].Version++
	if err := p.Execute(t.Context(), c, func(Change) {}); err == nil || len(c.skills) == 0 {
		t.Fatal("deleted a new revision without review")
	}
	p, err = c.selectPlan(t, root, Options{Prune: true}, ".")
	if err != nil || len(p.Conflicts) != 1 {
		t.Fatal("unreviewed revision should block pruning", err)
	}
}

func TestSkillOnlyRevisionLeavesAgentPinnedUntilSelected(t *testing.T) {
	root := t.TempDir()
	c := &cloud{}
	write(t, root, folder, manifest)
	write(t, root, "agents/a.yaml", basic+"skills: [report]\n")
	write(t, root, "agents/b.yaml", basic+"skills: [report]\n")
	c.run(t, root, false, Create, Create, Create)
	id := c.skills[0].ID
	write(t, root, folder, manifest+"changed")
	for _, path := range []string{"skills/report", "agents/a.yaml"} {
		p, err := c.selectPlan(t, root, Options{}, path)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.Execute(t.Context(), c, func(Change) {}); err != nil {
			t.Fatal(err)
		}
		if path == "skills/report" && c.agents[0].SkillVersions[id] != 1 {
			t.Fatal("publishing alone changed the agent")
		}
	}
	if len(c.skills) != 1 || c.skills[0].Version != 2 || c.agents[0].SkillVersions[id] != 2 || c.agents[1].SkillVersions[id] != 1 {
		t.Fatal("expected only the selected agent to move to version 2", c.writes)
	}
	c.run(t, root, false, Unchanged, Unchanged, Update)
}
