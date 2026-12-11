package apply

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/funkyhq/cli/internal/project"
)

func writeAgentFile(t *testing.T, root, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, project.AgentsDir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// skillsOf is a config's skills as the fake holds them, like "sk_2,sk_1".
// A pinned version shows as "sk_1@3".
func skillsOf(t *testing.T, config map[string]any) string {
	t.Helper()
	refs, ok := config["skills"].([]any)
	if !ok {
		t.Fatalf("skills = %#v; want a list", config["skills"])
	}
	var ids []string
	for _, ref := range refs {
		ref := ref.(map[string]any)
		id := ref["skillId"].(string)
		if v, pinned := ref["version"]; pinned {
			id += fmt.Sprint("@", v)
		}
		if len(ref) > 2 || (len(ref) == 2 && ref["version"] == nil) {
			t.Errorf("skill ref %v carries more than an id and a version", ref)
		}
		ids = append(ids, id)
	}
	return strings.Join(ids, ",")
}

func TestApplyGivesAgentsTheirSkills(t *testing.T) {
	api, client, root := setup(t, map[string]string{
		"researcher.yaml": researcher,
		"reviewer.yaml":   researcher + "skills: [pr-summary, audit]\n",
	})
	writeSkill(t, root, "audit", nil)      // uploaded first: sk_1
	writeSkill(t, root, "pr-summary", nil) // sk_2

	// Skills and the agents that name them, new in one apply.
	if got := actions(run(t, client, root)); got != "researcher:create reviewer:create" {
		t.Fatalf("first apply = %s", got)
	}
	if got := skillsOf(t, api.configs[1]); got != "sk_2,sk_1" {
		t.Errorf("reviewer's skills = %s; want sk_2,sk_1, in the file's order", got)
	}
	// An agent without skills is created as before skills existed.
	if strings.Contains(api.createBodies[0], "skills") {
		t.Errorf("researcher was created with %s; want no skills field", api.createBodies[0])
	}

	if got := actions(run(t, client, root)); got != "researcher:unchanged reviewer:unchanged" {
		t.Fatalf("second apply = %s; want no changes", got)
	}

	// A skill's new version is not a change to the agents that have it.
	writeSkill(t, root, "audit", map[string]string{"notes.md": "new"})
	if got := actions(run(t, client, root)); got != "researcher:unchanged reviewer:unchanged" {
		t.Fatalf("apply after a skill changed = %s; want the agents unchanged", got)
	}
	if api.skills[0].Version != 2 || len(api.updates) != 0 {
		t.Fatalf("audit at v%d, %d agent updates; want v2 and none", api.skills[0].Version, len(api.updates))
	}

	writeAgentFile(t, root, "reviewer.yaml", researcher+"skills: [audit]\n")
	changes := run(t, client, root)
	if got := actions(changes); got != "researcher:unchanged reviewer:update" || strings.Join(changes[1].Fields, ",") != "skills" {
		t.Fatalf("apply = %s %v; want an update of skills only", got, changes[1].Fields)
	}
	want := map[string]any{"skills": []any{map[string]any{"skillId": "sk_1"}}, "version": float64(1)}
	if fmt.Sprint(api.updates) != fmt.Sprint([]map[string]any{want}) {
		t.Errorf("update bodies = %v; want [%v]", api.updates, want)
	}

	// Taking the field out of the file takes the skills off the agent.
	writeAgentFile(t, root, "reviewer.yaml", researcher)
	run(t, client, root)
	if got := skillsOf(t, api.configs[1]); got != "" {
		t.Errorf("reviewer's skills = %s; want none", got)
	}
	if got := actions(run(t, client, root)); got != "researcher:unchanged reviewer:unchanged" {
		t.Fatalf("last apply = %s; want no changes", got)
	}
}

// The agent is there and the skill is not: the skill's id exists only
// once it is uploaded, after the plan.
func TestApplyGivesAnAgentASkillCreatedInTheSameRun(t *testing.T) {
	api, client, root := setup(t, map[string]string{"reviewer.yaml": researcher})
	run(t, client, root)

	writeAgentFile(t, root, "reviewer.yaml", researcher+"skills: [report]\n")
	writeSkill(t, root, "report", nil)
	agents, _ := project.LoadAgents(root)
	skillChanges := planSkills(t, client, root)
	changes, err := Plan(context.Background(), client, agents, skillChanges)
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(changes) + " " + skillActions(skillChanges); got != "reviewer:update report:create" {
		t.Fatalf("plan = %s", got)
	}
	if ch := changes[0]; strings.Join(ch.Fields, ",") != "skills" || !ch.SendSkills || ch.Body["skills"] != nil {
		t.Fatalf("change = %+v; want skills to send, with no ids yet", ch)
	}

	// Without the skills applied there is no id to send.
	if _, err := Apply(context.Background(), client, changes, nil); err == nil || !strings.Contains(err.Error(), "was not applied") {
		t.Fatalf("apply without skill results: err = %v", err)
	}
	if len(api.updates) != 0 {
		t.Fatalf("sent %v; want nothing sent", api.updates)
	}

	skillResults, err := ApplySkills(context.Background(), client, skillChanges)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(context.Background(), client, changes, skillResults); err != nil {
		t.Fatal(err)
	}
	if got := skillsOf(t, api.configs[0]); got != "sk_1" {
		t.Errorf("reviewer's skills = %s; want sk_1, the new skill", got)
	}
	if _, planned := changes[0].Body["skills"]; planned {
		t.Error("Apply wrote the ids into the plan's body")
	}
	if got := actions(run(t, client, root)); got != "reviewer:unchanged" {
		t.Fatalf("re-apply = %s; want unchanged", got)
	}
}

// A skill's folder can be anywhere: an agent file gives its path.
func TestApplyGivesAnAgentASkillByItsPath(t *testing.T) {
	api, client, root := setup(t, map[string]string{
		"reviewer.yaml": researcher + "skills: [agents/skills/review-team-mr, audit, ./style]\n",
	})
	writeSkill(t, root, "audit", nil)
	writeSkillAt(t, filepath.Join(root, "agents", "skills", "review-team-mr"), map[string]string{"rules.md": "one"})
	writeSkillAt(t, filepath.Join(root, "style"), nil)

	if got := actions(run(t, client, root)); got != "reviewer:create" {
		t.Fatalf("first apply = %s; want a create", got)
	}
	if got := api.uploads(); got != "/v1/skills /v1/skills /v1/skills" {
		t.Fatalf("uploads = %q; want three new skills", got)
	}
	// Uploaded in name order: audit, review-team-mr, style.
	if got := skillsOf(t, api.configs[0]); got != "sk_2,sk_1,sk_3" {
		t.Errorf("reviewer's skills = %s; want sk_2,sk_1,sk_3, in the file's order", got)
	}
	if got := actions(run(t, client, root)); got != "reviewer:unchanged" || len(api.updates) != 0 {
		t.Fatalf("re-apply = %s, %d updates; want nothing to do", got, len(api.updates))
	}

	// A changed file is a new version of the skill, and no agent change.
	writeSkillAt(t, filepath.Join(root, "agents", "skills", "review-team-mr"), map[string]string{"rules.md": "two"})
	if got := skillActions(planSkills(t, client, root)); got != "audit:unchanged review-team-mr:update style:unchanged" {
		t.Fatalf("skill plan = %s; want an update of review-team-mr only", got)
	}
	if got := actions(run(t, client, root)); got != "reviewer:unchanged" {
		t.Fatalf("apply after the skill changed = %s; want the agent unchanged", got)
	}

	// The same folder, spelled another way, is the same skill.
	writeAgentFile(t, root, "reviewer.yaml", researcher+"skills: [./agents/skills/review-team-mr/, skills/audit, style/../style]\n")
	if got := actions(run(t, client, root)); got != "reviewer:unchanged" {
		t.Fatalf("apply with the paths respelled = %s; want unchanged", got)
	}
}

// Plan's own check, for skills that were not loaded with the agents:
// project.LoadSkills, given the agents, finds this first.
func TestPlanRejectsASkillWithNoFolder(t *testing.T) {
	_, client, root := setup(t, map[string]string{
		"researcher.yaml": researcher,
		"reviewer.yaml":   researcher + "skills: [audit, ghost]\n",
	})
	writeSkill(t, root, "audit", nil)
	skills, err := project.LoadSkills(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	skillChanges, err := PlanSkills(context.Background(), client, skills)
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	client.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		asked++
		return http.DefaultTransport.RoundTrip(r)
	})}

	agents, _ := project.LoadAgents(root)
	_, err = Plan(context.Background(), client, agents, skillChanges)
	if err == nil {
		t.Fatal("want an error")
	}
	for _, want := range []string{filepath.Join(root, "agents", "reviewer.yaml"), "no skill folder " + filepath.Join("skills", "ghost")} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v; want it to contain %q", err, want)
		}
	}
	if asked != 0 {
		t.Errorf("%d requests; want the mistake found before any", asked)
	}
}

// What a config's skills can be when apply did not write them.
func TestPlanComparesSkillsWithTheConfigs(t *testing.T) {
	cases := map[string]struct {
		file   string
		config map[string]any // the live config's skills field, if any
		want   string         // the action, and the skills afterwards
	}{
		"an API from before skills, a file without": {
			file: researcher, config: map[string]any{},
			want: "reviewer:unchanged",
		},
		"none on either side": {
			file: researcher, config: map[string]any{"skills": []any{}},
			want: "reviewer:unchanged",
		},
		"the same skill": {
			file: researcher + "skills: [audit]\n", config: map[string]any{"skills": []any{map[string]any{"skillId": "sk_1"}}},
			want: "reviewer:unchanged",
		},
		"a version pinned through the API is dropped": {
			file: researcher + "skills: [audit]\n", config: map[string]any{"skills": []any{map[string]any{"skillId": "sk_1", "version": 2}}},
			want: "reviewer:update sk_1",
		},
		"a skill set through the API is taken off": {
			file: researcher, config: map[string]any{"skills": []any{map[string]any{"skillId": "sk_1"}}},
			want: "reviewer:update ",
		},
		"another skill": {
			file: researcher + "skills: [audit]\n", config: map[string]any{"skills": []any{map[string]any{"skillId": "sk_9"}}},
			want: "reviewer:update sk_1",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			api, client, root := setup(t, map[string]string{"reviewer.yaml": tc.file})
			writeSkill(t, root, "audit", nil)
			// The config as this file makes it, audit uploaded as sk_1,
			// then its skills as the case has them.
			run(t, client, root)
			config := api.configs[0]
			delete(config, "skills")
			for k, v := range tc.config {
				config[k] = v
			}
			api.updates = nil

			got := actions(run(t, client, root))
			if got != "reviewer:unchanged" {
				got += " " + skillsOf(t, config)
				if fields := fmt.Sprint(api.updates[0]); !strings.Contains(fields, "skills") || len(api.updates[0]) != 2 {
					t.Errorf("update body = %s; want skills and the version only", fields)
				}
			}
			if got != tc.want {
				t.Errorf("apply = %q; want %q", got, tc.want)
			}
		})
	}
}
