package apply

import (
	"context"
	"fmt"
	"strings"

	"github.com/funkyhq/cli/internal/funky"
	"github.com/funkyhq/cli/internal/project"
)

// SkillChange is what apply will do for one skill folder.
type SkillChange struct {
	Skill  project.Skill
	Action Action
	// Remote is the skill the folder manages, at its latest version; nil
	// for Create.
	Remote *funky.Skill
}

// PlanSkills matches each skill folder to the skill that has its name and
// works out whether to upload it. A skill has nothing but its name to be
// found by, so a folder manages whichever skill carries that name,
// whoever uploaded it.
//
// A folder is uploaded only when its archive is not the one the skill's
// latest version holds: the API adds a version on every upload, the same
// bytes included, so skipping an unchanged folder is the caller's job.
//
// A project without skills asks the API nothing.
func PlanSkills(ctx context.Context, api API, skills []project.Skill) ([]SkillChange, error) {
	if len(skills) == 0 {
		return nil, nil
	}
	remotes, err := api.ListSkills(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing skills: %w", err)
	}
	byName := map[string][]funky.Skill{}
	for _, r := range remotes {
		byName[r.Name] = append(byName[r.Name], r)
	}

	changes := make([]SkillChange, 0, len(skills))
	for _, skill := range skills {
		matches := byName[skill.Name]
		switch len(matches) {
		case 0:
			changes = append(changes, SkillChange{Skill: skill, Action: Create})
		case 1:
			remote := matches[0]
			action := Update
			if remote.Archive == skill.Digest {
				action = Unchanged
			}
			changes = append(changes, SkillChange{Skill: skill, Action: action, Remote: &remote})
		default:
			ids := make([]string, len(matches))
			for i, m := range matches {
				ids[i] = m.ID
			}
			// Unlike an agent config, a skill cannot be archived, so the
			// way out is on this side: another name is another skill.
			return nil, fmt.Errorf("%s: %d skills are named %q (%s), so apply cannot tell which one to update; "+
				"a skill cannot be deleted, so rename this folder, and name: in its %s, to upload it as a new skill",
				skill.Dir, len(matches), skill.Name, strings.Join(ids, ", "), project.SkillFile)
		}
	}
	return changes, nil
}

// SkillResult is the skill a change produced, or left alone.
type SkillResult struct {
	Change SkillChange
	Skill  *funky.Skill
}

// ApplySkills sends each change in order and stops at the first failure,
// returning the results that succeeded before it.
func ApplySkills(ctx context.Context, api API, changes []SkillChange) ([]SkillResult, error) {
	results := make([]SkillResult, 0, len(changes))
	for _, ch := range changes {
		var skill *funky.Skill
		var err error
		switch ch.Action {
		case Create:
			skill, err = api.CreateSkill(ctx, ch.Skill.Archive)
		case Update:
			skill, err = api.UpdateSkill(ctx, ch.Remote.ID, ch.Skill.Archive)
		case Unchanged:
			skill = ch.Remote
		}
		if err != nil {
			return results, fmt.Errorf("%s skill %s (%s): %w", ch.Action, ch.Skill.Name, ch.Skill.Dir, err)
		}
		results = append(results, SkillResult{Change: ch, Skill: skill})
	}
	return results, nil
}
