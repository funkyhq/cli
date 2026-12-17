package apply

import (
	"fmt"
	"slices"

	"github.com/funkyhq/cli/internal/funky"
	"github.com/funkyhq/cli/internal/project"
)

func skillPath(name string) string { return "./skills/" + name }

// Skill uploads are immutable. An edit gets a new ID, which also changes
// each agent referencing the folder.
func (p *Plan) planSkill(s *project.Skill, uploads map[string]funky.Skill, force bool) {
	ch := Change{File: skillPath(s.Name), Name: s.Name, skill: s, Action: Create}
	if saved, ok := p.lock.Resources[ch.File]; ok {
		if _, exists := uploads[saved.ID]; !exists {
			p.drift(ch.File, saved.ID+" is missing; applying would upload a replacement", force)
		} else {
			ch.ID = saved.ID
			ch.Action = Unchanged
			if saved.Hash != s.Digest {
				ch.Action = Update
				ch.Diff = []string{"upload a new skill ID"}
			}
		}
	}
	p.Changes = append(p.Changes, ch)
}

func (p *Plan) skillIDs(a project.Agent, folders map[string]project.Skill, uploads map[string]funky.Skill) ([]string, error) {
	ids := slices.Clone(a.SkillIDs)
	names := map[string]bool{}
	files, size := 0, 0
	for _, id := range ids {
		s, ok := uploads[id]
		if !ok {
			return nil, fmt.Errorf("skill_ids: %s is not in this project", id)
		}
		if names[s.Name] {
			return nil, fmt.Errorf("duplicate skill name %q", s.Name)
		}
		names[s.Name] = true
		files += s.FileCount
		size += s.SizeBytes
	}
	for _, name := range a.Skills {
		s, ok := folders[name]
		if !ok {
			return nil, fmt.Errorf("skills: no skill folder skills/%s", name)
		}
		if names[name] {
			return nil, fmt.Errorf("duplicate skill name %q", name)
		}
		files += s.FileCount
		size += s.SizeBytes
		saved := p.lock.Resources[skillPath(name)]
		if _, exists := uploads[saved.ID]; exists && saved.Hash == s.Digest {
			ids = append(ids, saved.ID)
		} else {
			ids = append(ids, "new upload: "+skillPath(name))
		}
	}
	if files > project.MaxSkillFiles || size > project.MaxSkillBytes {
		return nil, fmt.Errorf("combined skills exceed 256 files or 2 MiB")
	}
	slices.Sort(ids)
	return ids, nil
}
