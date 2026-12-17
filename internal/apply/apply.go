// Package apply plans and applies path-bound Cloud resources.
package apply

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/funkyhq/cli/internal/funky"
	"github.com/funkyhq/cli/internal/project"
)

type API interface {
	ListAgentConfigs(context.Context) ([]funky.AgentConfig, error)
	ListHarnesses(context.Context) ([]funky.Harness, error)
	CreateAgentConfig(context.Context, funky.AgentSpec) (*funky.AgentConfig, error)
	UpdateAgentConfig(context.Context, string, funky.AgentSpec, int) (*funky.AgentConfig, error)
	ArchiveAgentConfig(context.Context, string) error
	ListSkills(context.Context) ([]funky.Skill, error)
	CreateSkill(context.Context, []byte) (*funky.Skill, error)
	DeleteSkill(context.Context, string) error
}

type Options struct {
	Force bool
	Prune bool
}

type Action string

const (
	Create    Action = "create"
	Update    Action = "update"
	Unchanged Action = "unchanged"
	Refresh   Action = "refresh"
	Archive   Action = "archive"
	Delete    Action = "delete"
	Forget    Action = "forget"
)

type Change struct {
	File    string
	Name    string
	Action  Action
	ID      string
	Version int
	Diff    []string
	agent   *project.Agent
	skill   *project.Skill
}

type Plan struct {
	Changes   []Change
	Warnings  []string
	Conflicts []string
	lock      *Lock
}

// Build compares only IDs already bound to files. Never adopt by display name.
func Build(ctx context.Context, api API, lock *Lock, agents []project.Agent, skills []project.Skill, opts Options) (*Plan, error) {
	p := &Plan{lock: lock}
	needAgents, needSkills := len(agents) > 0, len(skills) > 0
	for _, a := range agents {
		if len(a.SkillIDs) > 0 {
			needSkills = true
		}
	}
	for _, r := range lock.Resources {
		needAgents = needAgents || r.Kind == "agent"
		needSkills = needSkills || r.Kind == "skill"
	}
	configs := map[string]funky.AgentConfig{}
	if needAgents || opts.Prune && needSkills {
		list, err := api.ListAgentConfigs(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing agent configs: %w", err)
		}
		for _, c := range list {
			configs[c.ID] = c
		}
	}
	uploads := map[string]funky.Skill{}
	if needSkills {
		list, err := api.ListSkills(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing skills: %w", err)
		}
		for _, s := range list {
			uploads[s.ID] = s
		}
	}
	// API keys have no project identity endpoint. IDs are project-scoped and
	// archived agents remain visible. Never force a write into an unrelated project.
	visible := false
	for _, r := range lock.Resources {
		if configs[r.ID].ID != "" || uploads[r.ID].ID != "" {
			visible = true
			break
		}
	}
	if len(lock.Resources) > 0 && !visible && !lock.projectVerified {
		return nil, fmt.Errorf("cannot verify the project for %s: no tracked IDs are visible; check the credentials or select another --lock-file", lock.path)
	}

	byFolder := map[string]project.Skill{}
	for i := range skills {
		s := &skills[i]
		byFolder[s.Name] = *s
		p.planSkill(s, uploads, opts.Force)
	}
	var harnesses []funky.Harness
	if len(agents) > 0 {
		var err error
		harnesses, err = api.ListHarnesses(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing harnesses: %w", err)
		}
	}
	for _, a := range agents {
		ch, err := p.planAgent(a, configs, byFolder, uploads, opts.Force)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", a.File, err)
		}
		if ch.Action == Create || ch.Action == Update {
			if err := validateHarness(ch.agent.AgentSpec, harnesses); err != nil {
				return nil, fmt.Errorf("%s: %w", a.File, err)
			}
		}
		p.Changes = append(p.Changes, ch)
	}
	tracked := maps.Clone(lock.Resources)
	for _, ch := range p.Changes {
		delete(tracked, ch.File)
	}
	p.planMissing(tracked, configs, uploads, opts)
	return p, nil
}

// Pruning happens last. Sorted paths put agents before skills so that
// references are removed before the corresponding uploads are deleted.
func (p *Plan) planMissing(missing map[string]Resource, configs map[string]funky.AgentConfig, uploads map[string]funky.Skill, opts Options) {
	// An unmanaged agent or an explicit skill_ids pin can still use an
	// upload after its local folder disappears. Catch these before writing.
	usedBy := map[string]string{}
	if opts.Prune {
		managed := map[string]bool{}
		for _, r := range p.lock.Resources {
			managed[r.ID] = true
		}
		for _, id := range slices.Sorted(maps.Keys(configs)) {
			a := configs[id]
			if !managed[id] && a.ArchivedAt == "" {
				for _, skill := range a.SkillIDs {
					usedBy[skill] = id
				}
			}
		}
		for _, ch := range p.Changes {
			if ch.agent != nil {
				for _, id := range ch.agent.SkillIDs {
					usedBy[id] = ch.File
				}
			}
		}
	}
	for _, file := range slices.Sorted(maps.Keys(missing)) {
		r := missing[file]
		if !opts.Prune {
			p.Warnings = append(p.Warnings, fmt.Sprintf("%s is missing; leaving %s in Cloud", file, r.ID))
			continue
		}
		ch := Change{File: file, ID: r.ID, Action: Forget}
		if r.Kind == "agent" {
			if live, ok := configs[r.ID]; ok && live.ArchivedAt == "" {
				ch.Action, ch.Name, ch.Version = Archive, live.Name, live.Version
				if live.Version != r.Version {
					p.drift(file, fmt.Sprintf("%s changed in Cloud (v%d → v%d)", live.ID, r.Version, live.Version), opts.Force)
				}
				ch.Diff = []string{"permanently archive this agent and disconnect Linear"}
			}
		} else if upload, ok := uploads[r.ID]; ok {
			ch.Action, ch.Name = Delete, upload.Name
			ch.Diff = []string{"permanently delete this skill upload"}
			if agent, ok := usedBy[r.ID]; ok {
				p.Conflicts = append(p.Conflicts, fmt.Sprintf("remove %s from %s before deleting the skill", r.ID, agent))
			}
		}
		if ch.Action == Forget {
			ch.Diff = []string{"already archived or missing in Cloud, remove from lockfile only"}
		}
		p.Changes = append(p.Changes, ch)
	}
}

func validateHarness(a funky.AgentSpec, list []funky.Harness) error {
	for _, h := range list {
		if h.ID != a.Harness {
			continue
		}
		models := make([]string, 0, len(h.Models))
		for _, m := range h.Models {
			models = append(models, m.ID)
		}
		if !slices.Contains(models, a.Model) {
			return fmt.Errorf("model %q is unavailable for %s; choose one of %s", a.Model, h.ID, strings.Join(models, ", "))
		}
		if a.BYOKProvider != nil {
			if !slices.Contains(h.BYOKProviders, *a.BYOKProvider) {
				return fmt.Errorf("byok_provider %q unavailable for %s; check Agents > Access tokens", *a.BYOKProvider, h.ID)
			}
		} else if !h.Connected {
			return fmt.Errorf("%s is not connected; connect it under Agents > Access tokens", h.ID)
		}
		return nil
	}
	return fmt.Errorf("unknown harness %q", a.Harness)
}

func (p *Plan) drift(file, why string, force bool) {
	msg := file + ": " + why
	if force {
		p.Warnings = append(p.Warnings, msg)
	} else {
		p.Conflicts = append(p.Conflicts, msg)
	}
}

func (p *Plan) planAgent(a project.Agent, configs map[string]funky.AgentConfig, folders map[string]project.Skill, uploads map[string]funky.Skill, force bool) (Change, error) {
	ch := Change{File: "./" + a.File, Name: a.Name, Action: Create, agent: &a}
	saved, tracked := p.lock.Resources[ch.File]
	live, found := configs[saved.ID]
	if tracked && (!found || live.ArchivedAt != "") {
		p.drift(ch.File, saved.ID+" is missing or archived; applying would create a replacement", force)
		found = false
	}
	if found && a.InheritProvider && live.Harness == a.Harness {
		a.BYOKProvider = live.BYOKProvider
	}
	// A placeholder describes each pending upload in the preview. Only real
	// IDs go into the request, once all uploads succeeded.
	ids, err := p.skillIDs(a, folders, uploads)
	if err != nil {
		return ch, err
	}
	preview := a.AgentSpec
	preview.SkillIDs = ids
	if !tracked || !found {
		ch.Diff = diff(nil, preview)
		return ch, nil
	}
	ch.ID, ch.Version = live.ID, live.Version
	ch.Diff = diff(&live.AgentSpec, preview)
	switch {
	case len(ch.Diff) > 0:
		ch.Action = Update
		if live.Version != saved.Version {
			p.drift(ch.File, fmt.Sprintf("%s changed in Cloud (v%d → v%d)", live.ID, saved.Version, live.Version), force)
		}
	case saved.Version != live.Version || saved.Hash != specHash(preview):
		ch.Action = Refresh
		if saved.Version != live.Version {
			ch.Diff = []string{fmt.Sprintf("Cloud already matches. Refresh saved version v%d → v%d", saved.Version, live.Version)}
		}
	default:
		ch.Action = Unchanged
	}
	return ch, nil
}

// Render JSON values with control characters escaped, including multiline
// prompts, so a config cannot inject extra terminal output into the plan.
func diff(old *funky.AgentSpec, want funky.AgentSpec) []string {
	before, after := fields(old), fields(&want)
	var changes []string
	for _, field := range slices.Sorted(maps.Keys(after)) {
		from, to := before[field], after[field]
		if old == nil {
			if string(to) != "null" && string(to) != "[]" {
				changes = append(changes, fmt.Sprintf("%s: %s", field, to))
			}
		} else if string(from) != string(to) {
			changes = append(changes, fmt.Sprintf("%s: %s → %s", field, from, to))
		}
	}
	return changes
}

func fields(spec *funky.AgentSpec) map[string]json.RawMessage {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(spec)
	var out map[string]json.RawMessage
	_ = json.Unmarshal(buf.Bytes(), &out)
	return out
}

func specHash(spec funky.AgentSpec) string {
	data, _ := json.Marshal(spec)
	return digest(data)
}

// Execute stops at the first failure, after persisting each successful ID.
func (p *Plan) Execute(ctx context.Context, api API, done func(Change)) error {
	if len(p.Conflicts) > 0 {
		return errors.New("refusing to apply conflicting changes")
	}
	release, err := p.lock.Begin()
	if err != nil {
		return err
	}
	defer release()
	for _, ch := range p.Changes {
		if ch.Action == Unchanged {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		r, err := p.executeChange(ctx, api, ch)
		if err != nil {
			return fmt.Errorf("%s %s: %w", ch.Action, ch.File, err)
		}
		if r == nil {
			delete(p.lock.Resources, ch.File)
		} else {
			if !r.valid(ch.File) || r.Kind == "agent" && ch.ID != "" && r.ID != ch.ID {
				return fmt.Errorf("%s: Cloud returned an invalid %s ID or version; check the project before retrying", ch.File, r.Kind)
			}
			ch.ID, ch.Version = r.ID, r.Version
			p.lock.Resources[ch.File] = *r
		}
		if err := p.lock.save(); err != nil {
			return fmt.Errorf("could not save %s (%s) to %s; check the binding before retrying: %w", ch.File, ch.ID, p.lock.path, err)
		}
		done(ch)
	}
	return nil
}

// Cloud has no conditional archive. Recheck the reviewed version immediately
// before this irreversible operation, even if drift was accepted with --force.
func archive(ctx context.Context, api API, ch Change) error {
	list, err := api.ListAgentConfigs(ctx)
	if err != nil {
		return err
	}
	for _, live := range list {
		if live.ID == ch.ID && live.Version == ch.Version && live.ArchivedAt == "" {
			return api.ArchiveAgentConfig(ctx, ch.ID)
		}
	}
	return fmt.Errorf("%s changed since the plan; run apply again", ch.ID)
}

// A nil resource on success removes the binding from the lockfile.
func (p *Plan) executeChange(ctx context.Context, api API, ch Change) (*Resource, error) {
	switch ch.Action {
	case Archive:
		return nil, archive(ctx, api, ch)
	case Delete:
		return nil, api.DeleteSkill(ctx, ch.ID)
	case Forget:
		return nil, nil
	}
	if ch.skill != nil {
		s, err := api.CreateSkill(ctx, ch.skill.Archive)
		if err != nil {
			return nil, err
		}
		return &Resource{Kind: "skill", ID: s.ID, Hash: ch.skill.Digest}, nil
	}
	spec := ch.agent.AgentSpec
	spec.SkillIDs = slices.Clone(spec.SkillIDs)
	for _, name := range ch.agent.Skills {
		id := p.lock.Resources[skillPath(name)].ID
		if id == "" {
			return nil, fmt.Errorf("missing upload for skill %s", name)
		}
		spec.SkillIDs = append(spec.SkillIDs, id)
	}
	slices.Sort(spec.SkillIDs)
	r := &Resource{Kind: "agent", ID: ch.ID, Version: ch.Version, Hash: specHash(spec)}
	if ch.Action == Refresh {
		return r, nil
	}
	var cfg *funky.AgentConfig
	var err error
	if ch.Action == Create {
		cfg, err = api.CreateAgentConfig(ctx, spec)
	} else {
		cfg, err = api.UpdateAgentConfig(ctx, ch.ID, spec, ch.Version)
	}
	if err != nil {
		var e *funky.APIError
		if errors.As(err, &e) && e.Param == "expected_version" && e.Code == "unsupported_parameter" {
			return nil, fmt.Errorf("this server does not support conditional updates; refusing to overwrite without a version check: %w", err)
		}
		return nil, err
	}
	r.ID, r.Version = cfg.ID, cfg.Version
	return r, nil
}
