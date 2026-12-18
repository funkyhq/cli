package apply

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/funkyhq/cli/internal/funky"
	"github.com/funkyhq/cli/internal/project"
)

// Publish revisions before updating agents. The preview predicts the next
// version, but agent writes always use the version Cloud actually returned.
func (p *Plan) planSkill(s *project.Skill, uploads map[string]funky.Skill, force bool) Resource {
	ch := Change{File: "./" + s.Dir, Name: s.Name, skill: s, Action: Create}
	next := Resource{Kind: "skill", ID: "new upload: " + ch.File, Version: 1, Hash: s.Digest}
	if saved, ok := p.lock.Resources[ch.File]; ok {
		if live, exists := uploads[saved.ID]; !exists {
			p.drift(ch.File, saved.ID+" is missing; applying would upload a replacement", force)
		} else {
			ch.ID, ch.Version = live.ID, live.Version
			next.ID, next.Version = live.ID, live.Version
			// Legacy bindings represent the original upload (v1).
			previous := max(1, saved.Version)
			if live.Version != previous {
				p.drift(ch.File, fmt.Sprintf("%s changed in Cloud (v%d → v%d)", live.ID, previous, live.Version), force)
			}
			switch {
			case saved.Hash != s.Digest || live.Version != previous:
				ch.Action = Update
				next.Version++
				ch.Diff = []string{fmt.Sprintf("publish a revision of %s (currently v%d)", live.ID, live.Version)}
			case saved.Version == 0:
				ch.Action = Refresh
				ch.Diff = []string{"record the existing skill as v1 in the lockfile"}
			default:
				ch.Action = Unchanged
			}
		}
	}
	if ch.Action == Create || ch.Action == Update {
		ch.Diff = append(ch.Diff, fmt.Sprintf("upload %d files (%d bytes)", s.FileCount, s.SizeBytes))
	}
	p.Changes = append(p.Changes, ch)
	return next
}

func publishSkill(ctx context.Context, api API, ch Change) (*Resource, error) {
	r := &Resource{Kind: "skill", ID: ch.ID, Version: ch.Version, Hash: ch.skill.Digest}
	if ch.Action == Refresh {
		return r, nil
	}
	var s *funky.Skill
	var err error
	if ch.Action == Create {
		s, err = api.CreateSkill(ctx, ch.skill.Archive)
	} else {
		s, err = api.UpdateSkill(ctx, ch.ID, ch.skill.Archive, ch.Version)
	}
	if err != nil {
		return nil, err
	}
	// Cloud deduplicates identical normalized archives and returns the
	// existing version. Otherwise the version advances by one.
	if s.Version < max(1, ch.Version) || s.Version > ch.Version+1 {
		return nil, fmt.Errorf("unexpected skill ID or version returned by Cloud: %s v%d", s.ID, s.Version)
	}
	r.ID, r.Version = s.ID, s.Version
	return r, nil
}

// Pin external IDs just as Cloud does: preserve an existing selection or
// start at the latest version. A YAML override can select an older revision.
func pinSkills(ctx context.Context, api API, a *project.Agent, live funky.AgentConfig, folders map[string]project.Skill, uploads map[string]funky.Skill) error {
	pins := make(map[string]int, len(a.SkillIDs))
	names := map[string]bool{}
	files, size := 0, 0
	for _, id := range a.SkillIDs {
		s, ok := uploads[id]
		if !ok {
			return fmt.Errorf("skill_ids: %s is not in this project", id)
		}
		version := a.SkillVersions[id]
		if version == 0 {
			version = live.SkillVersions[id]
		}
		if version != 0 && version != s.Version {
			// File counts and byte limits apply to the pinned revision.
			revision, err := api.GetSkillVersion(ctx, id, version)
			if err != nil {
				return fmt.Errorf("loading %s v%d: %w", id, version, err)
			}
			if revision.ID != id || revision.Version != version {
				return fmt.Errorf("Cloud returned the wrong revision for %s v%d", id, version)
			}
			s = *revision
		}
		pins[id] = s.Version
		if names[s.Name] {
			return fmt.Errorf("duplicate skill name %q", s.Name)
		}
		names[s.Name] = true
		files += s.FileCount
		size += s.SizeBytes
	}
	a.SkillVersions = pins
	for _, dir := range a.Skills {
		s, ok := folders[dir]
		if !ok {
			return fmt.Errorf("skills: no skill folder %s", dir)
		}
		if names[s.Name] {
			return fmt.Errorf("duplicate skill name %q", s.Name)
		}
		names[s.Name] = true
		files += s.FileCount
		size += s.SizeBytes
	}
	if files > project.MaxSkillFiles || size > project.MaxSkillBytes {
		return fmt.Errorf("combined skills exceed 256 files or 2 MiB")
	}
	return nil
}

func resolveSkills(a *project.Agent, resources map[string]Resource) (funky.AgentSpec, error) {
	spec := a.AgentSpec
	spec.SkillIDs = slices.Clone(spec.SkillIDs)
	spec.SkillVersions = maps.Clone(spec.SkillVersions)
	for _, dir := range a.Skills {
		r := resources["./"+dir]
		if r.ID == "" || r.Version < 1 {
			return spec, fmt.Errorf("missing revision for skill %s", dir)
		}
		spec.SkillIDs = append(spec.SkillIDs, r.ID)
		spec.SkillVersions[r.ID] = r.Version
	}
	slices.Sort(spec.SkillIDs)
	return spec, nil
}
