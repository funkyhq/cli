package apply

import (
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
	c.skills = []funky.Skill{{ID: "different", Name: "report"}}
	p, err = c.plan(t, root, false)
	if err != nil || len(p.Conflicts) != 1 {
		t.Fatal(p, err)
	}
	c.run(t, root, true, Create, Update)
	if c.agents[0].SkillIDs[0] == "different" {
		t.Fatal("adopted untracked skill")
	}
}
