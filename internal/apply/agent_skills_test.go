package apply

import (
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
	if c.agents[0].SkillIDs[0] != c.skills[0].ID {
		t.Fatal(c.agents)
	}
	c.run(t, root, false, Unchanged, Unchanged, Unchanged)
	write(t, root, folder, manifest+"New instructions.")
	c.run(t, root, false, Update, Update, Unchanged)
	if len(c.skills) != 2 || c.agents[0].SkillIDs[0] != c.skills[1].ID || c.agents[1].Version != 1 {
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
	c.skills = []funky.Skill{{ID: id, Name: "report"}}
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
