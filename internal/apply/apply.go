// Package apply reconciles a project's files with what Funky holds:
// agent files with agent configs, skill folders with skills. Plan compares
// them, apply creates or updates what differs.
package apply

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"sort"
	"strings"

	"github.com/funkyhq/cli/internal/funky"
	"github.com/funkyhq/cli/internal/project"
)

// API is the slice of the Funky client apply needs.
type API interface {
	ListAgentConfigs(ctx context.Context) ([]funky.AgentConfig, error)
	CreateAgentConfig(ctx context.Context, body any) (*funky.AgentConfig, error)
	UpdateAgentConfig(ctx context.Context, id string, body any) (*funky.AgentConfig, error)
	ListSkills(ctx context.Context) ([]funky.Skill, error)
	CreateSkill(ctx context.Context, archive []byte) (*funky.Skill, error)
	UpdateSkill(ctx context.Context, id string, archive []byte) (*funky.Skill, error)
}

type Action string

const (
	Create    Action = "create"
	Update    Action = "update"
	Unchanged Action = "unchanged"
)

// Change is what apply will do for one agent file.
type Change struct {
	Agent  project.Agent
	Action Action
	// Remote is the config the file manages; nil for Create.
	Remote *funky.AgentConfig
	// Fields lists the spec fields that differ, for Update.
	Fields []string
	// Body is the request to send, but for skills; nil for Unchanged.
	Body map[string]any
	// SendSkills says the request also carries the agent's skills. They
	// are not in Body, because a skill this apply creates has no id until
	// it is uploaded: Apply fills them in.
	SendSkills bool
}

// Plan matches each agent to the live config carrying its name and works
// out what to send. Archived configs are read-only, so they never match:
// a file whose config was archived plans a fresh create. A project
// without agent files asks the API nothing.
//
// skills is the plan for the project's skill folders. An agent's skills
// are among those folders, and are sent as the ids of the skills the
// folders manage, with no version: the agent gets each skill's latest.
// A project's skill folders have different names (project.LoadSkills
// sees to it), so a folder is found by its name.
func Plan(ctx context.Context, api API, agents []project.Agent, skills []SkillChange) ([]Change, error) {
	if len(agents) == 0 {
		return nil, nil
	}
	// A skill the plan creates is in ids with no id yet.
	ids := map[string]string{}
	for _, s := range skills {
		ids[s.Skill.Name] = ""
		if s.Remote != nil {
			ids[s.Skill.Name] = s.Remote.ID
		}
	}
	for _, agent := range agents {
		for _, skill := range agent.Skills {
			if _, ok := ids[project.SkillName(skill)]; !ok {
				return nil, fmt.Errorf("%s: skills: no skill folder %s", agent.File, project.SkillDir(skill))
			}
		}
	}
	remotes, err := api.ListAgentConfigs(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing agent configs: %w", err)
	}
	byName := map[string][]funky.AgentConfig{}
	for _, r := range remotes {
		if r.ArchivedAt != "" {
			continue
		}
		if name := remoteName(r); name != "" {
			byName[name] = append(byName[name], r)
		}
	}

	changes := make([]Change, 0, len(agents))
	for _, agent := range agents {
		spec := agent.Spec()
		matches := byName[agent.Name]
		switch len(matches) {
		case 0:
			// No skills, no field: an API from before skills takes the
			// create as it always did.
			changes = append(changes, Change{Agent: agent, Action: Create, Body: spec, SendSkills: len(agent.Skills) > 0})
			continue
		case 1:
		default:
			ids := make([]string, len(matches))
			for i, m := range matches {
				ids[i] = m.ID
			}
			return nil, fmt.Errorf("%s: %d live agent configs are named %q (%s); archive all but one",
				agent.File, len(matches), agent.Name, strings.Join(ids, ", "))
		}

		remote := matches[0]
		live, err := remoteSpec(remote)
		if err != nil {
			return nil, err
		}
		body := map[string]any{}
		var fields []string
		for field, want := range spec {
			if !equalJSON(want, live[field]) {
				body[field] = want
				fields = append(fields, field)
			}
		}
		// A skill with no id yet cannot be among the config's skills, so
		// the field differs. A config from before skills has none.
		wantSkills, known := skillRefs(agent.Skills, ids)
		liveSkills, ok := live["skills"]
		if !ok {
			liveSkills = []any{}
		}
		sendSkills := !known || !equalJSON(wantSkills, liveSkills)
		if sendSkills {
			fields = append(fields, "skills")
		}
		if len(fields) == 0 {
			changes = append(changes, Change{Agent: agent, Action: Unchanged, Remote: &remote})
			continue
		}
		sort.Strings(fields)
		// Every field sent costs a version, so only changed ones go, pinned
		// to the version they were compared against.
		body["version"] = remote.Version
		changes = append(changes, Change{Agent: agent, Action: Update, Remote: &remote, Fields: fields, Body: body, SendSkills: sendSkills})
	}
	return changes, nil
}

// Result is the config a change produced, or left alone.
type Result struct {
	Change Change
	Config *funky.AgentConfig
}

// Apply sends each change in order and stops at the first failure,
// returning the results that succeeded before it. skills is what
// ApplySkills returned for the plan the changes were made from: it is
// where the id of a skill this apply created comes from.
func Apply(ctx context.Context, api API, changes []Change, skills []SkillResult) ([]Result, error) {
	ids := map[string]string{}
	for _, s := range skills {
		ids[s.Change.Skill.Name] = s.Skill.ID
	}
	results := make([]Result, 0, len(changes))
	for _, ch := range changes {
		body := ch.Body
		if ch.SendSkills {
			refs, known := skillRefs(ch.Agent.Skills, ids)
			if !known {
				return results, fmt.Errorf("%s %s (%s): a skill it names was not applied", ch.Action, ch.Agent.Name, ch.Agent.File)
			}
			body = maps.Clone(ch.Body)
			body["skills"] = refs
		}
		var cfg *funky.AgentConfig
		var err error
		switch ch.Action {
		case Create:
			cfg, err = api.CreateAgentConfig(ctx, body)
		case Update:
			cfg, err = api.UpdateAgentConfig(ctx, ch.Remote.ID, body)
		case Unchanged:
			cfg = ch.Remote
		}
		if err != nil {
			return results, fmt.Errorf("%s %s (%s): %w", ch.Action, ch.Agent.Name, ch.Agent.File, err)
		}
		results = append(results, Result{Change: ch, Config: cfg})
	}
	return results, nil
}

// skillRefs is an agent config's skills field for an agent file's
// skills, in the order given. ids is keyed by skill name; known is false
// when one of the skills has no id in it.
func skillRefs(entries []string, ids map[string]string) (refs []map[string]string, known bool) {
	refs = make([]map[string]string, 0, len(entries))
	for _, entry := range entries {
		id := ids[project.SkillName(entry)]
		if id == "" {
			return nil, false
		}
		refs = append(refs, map[string]string{"skillId": id})
	}
	return refs, true
}

func remoteName(r funky.AgentConfig) string {
	var meta map[string]any
	if json.Unmarshal(r.Metadata, &meta) != nil {
		return ""
	}
	name, _ := meta[project.NameKey].(string)
	return name
}

// remoteSpec is the live config's spec fields, keyed like project.Agent.Spec.
func remoteSpec(r funky.AgentConfig) (map[string]any, error) {
	raw := map[string]json.RawMessage{
		"inference":     r.Inference,
		"systemPrompt":  r.SystemPrompt,
		"network":       r.Network,
		"packages":      r.Packages,
		"credentials":   r.Credentials,
		"setupCommands": r.SetupCommands,
		"resources":     r.Resources,
		"skills":        r.Skills,
		"metadata":      r.Metadata,
	}
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		if len(v) == 0 {
			continue
		}
		var decoded any
		if err := json.Unmarshal(v, &decoded); err != nil {
			return nil, fmt.Errorf("agent config %s: decoding %s: %w", r.ID, k, err)
		}
		out[k] = decoded
	}
	return out, nil
}

// equalJSON compares a local value with a decoded remote one by their JSON
// meaning, so YAML's ints and JSON's float64s compare equal.
func equalJSON(local, remote any) bool {
	buf, err := json.Marshal(local)
	if err != nil {
		return false
	}
	var decoded any
	if err := json.Unmarshal(buf, &decoded); err != nil {
		return false
	}
	return reflect.DeepEqual(decoded, remote)
}
