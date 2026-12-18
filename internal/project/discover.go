package project

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/bmatcuk/doublestar/v4"
	"go.yaml.in/yaml/v3"
)

// Files includes dependencies, but only reports missing resources inside
// the requested paths. Everything uses slash-separated paths relative to root.
type Files struct {
	Agents  []Agent
	Skills  []Skill
	Missing []string
}

// Candidate is an untracked resource offered for interactive selection.
type Candidate struct {
	Path string
	Kind string
}

// Untracked lists candidates without validating or bundling them. A broken
// new file must not prevent someone from applying just the tracked files.
func (f Files) Untracked(root string) ([]Candidate, error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	d := discovery{root: r.FS(), agents: map[string]Agent{}, listOnly: true}
	dirs, err := d.scan(".", "")
	if err != nil {
		return nil, err
	}
	for _, a := range f.Agents {
		delete(d.agents, a.File)
	}
	loaded := make(map[string]bool, len(f.Skills))
	for _, s := range f.Skills {
		loaded[s.Dir] = true
	}
	var found []Candidate
	for _, dir := range dirs {
		if !loaded[dir] {
			found = append(found, Candidate{dir, "skill"})
		}
	}
	for _, file := range slices.Sorted(maps.Keys(d.agents)) {
		found = append(found, Candidate{file, "agent"})
	}
	return found, nil
}

// ValidPath is shared by discovery and lockfile validation. Paths must be
// portable between local checkouts and CI, including on Windows.
func ValidPath(file string) bool {
	return file != "." && fs.ValidPath(file) && filepath.IsLocal(file) &&
		!strings.ContainsAny(file, "\\:") && strings.IndexFunc(file, unicode.IsControl) < 0 &&
		!strings.Contains("/"+strings.ToLower(file)+"/", "/.git/")
}

func isYAML(file string) bool {
	return path.Ext(file) == ".yaml" || path.Ext(file) == ".yml"
}

func selects(arg, file string) bool {
	return arg == "." || file == arg || strings.HasPrefix(file, arg+"/")
}

// Load discovers resources under each argument. With no arguments, start
// only from the lockfile. A tracked agent can refer to a newly added skill.
func Load(root string, args []string, tracked map[string]string) (Files, error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return Files{}, err
	}
	defer r.Close()
	d := discovery{root: r.FS(), agents: map[string]Agent{}, skills: map[string]bool{}}
	trackedPaths := slices.Sorted(maps.Keys(tracked))
	var scope []string
	for _, arg := range args {
		file := filepath.ToSlash(filepath.Clean(arg))
		if arg == "" || file != "." && !ValidPath(file) {
			return Files{}, fmt.Errorf("invalid project path %q: use a path inside the project", arg)
		}
		if file == SkillFile {
			return Files{}, fmt.Errorf("%s at the project root cannot be bundled: use a subdirectory for the skill", SkillFile)
		}
		_, err := d.stat(file)
		if path.Base(file) == SkillFile {
			file = path.Dir(file)
			// A missing marker can only name a previously tracked skill.
			// Never turn a typo into a selection of the entire parent.
			if err != nil && tracked[file] != "skill" {
				return Files{}, err
			}
		}
		scope = append(scope, file)
		if err != nil {
			// Deleted resources and subtrees are still valid selections.
			// The tracked pass below reports exactly which paths are missing.
			if errors.Is(err, fs.ErrNotExist) && slices.ContainsFunc(trackedPaths, func(p string) bool { return selects(file, p) }) {
				continue
			}
			return Files{}, err
		}
		dirs, err := d.scan(file, "")
		if err != nil {
			return Files{}, err
		}
		for _, dir := range dirs {
			d.skills[dir] = true
		}
	}

	// Reopen tracked files by kind even in directories that scans skip.
	var files Files
	for _, file := range trackedPaths {
		if len(scope) != 0 && !slices.ContainsFunc(scope, func(arg string) bool { return selects(arg, file) }) {
			continue
		}
		if _, loaded := d.agents[file]; loaded || d.skills[file] {
			continue
		}
		info, err := d.stat(file)
		if errors.Is(err, fs.ErrNotExist) {
			files.Missing = append(files.Missing, file)
			continue
		}
		if err != nil {
			return Files{}, err
		}
		if tracked[file] == "skill" && info.IsDir() {
			d.skills[file] = true
		} else if tracked[file] == "agent" && info.Mode().IsRegular() {
			if err := d.agent(file, true); err != nil {
				return Files{}, err
			}
		} else {
			return Files{}, fmt.Errorf("%s: expected the tracked %s", file, tracked[file])
		}
	}

	for _, file := range slices.Sorted(maps.Keys(d.agents)) {
		a := d.agents[file]
		refs := a.Skills
		a.Skills = nil
		for _, ref := range refs {
			dirs, err := d.resolve(file, ref)
			if err != nil {
				return Files{}, fmt.Errorf("%s: skills: %q: %w", file, ref, err)
			}
			for _, dir := range dirs {
				if slices.Contains(a.Skills, dir) {
					return Files{}, fmt.Errorf("%s: skills: %s is listed twice", file, dir)
				}
				a.Skills = append(a.Skills, dir)
				d.skills[dir] = true
				if len(a.Skills)+len(a.SkillIDs) > 32 {
					return Files{}, fmt.Errorf("%s: at most 32 skills per agent", file)
				}
			}
		}
		files.Agents = append(files.Agents, a)
	}
	for _, dir := range slices.Sorted(maps.Keys(d.skills)) {
		s, err := loadSkill(d.root, dir)
		if err != nil {
			return Files{}, err
		}
		files.Skills = append(files.Skills, s)
	}
	return files, nil
}

type discovery struct {
	root     fs.FS
	agents   map[string]Agent
	skills   map[string]bool
	listOnly bool
}

// Reject symlinks in any component, including a parent of an explicit path.
func (d *discovery) stat(file string) (fs.FileInfo, error) {
	if file != "." && !ValidPath(file) {
		return nil, fmt.Errorf("invalid project path %q", file)
	}
	var info fs.FileInfo
	var err error
	var prefix string
	for part := range strings.SplitSeq(file, "/") {
		prefix = path.Join(prefix, part)
		info, err = fs.Lstat(d.root, prefix)
		if err != nil {
			return nil, err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("%s is a symlink", prefix)
		}
	}
	return info, nil
}

// Callers check non-root start paths with stat before walking. An explicit
// start path can be inside a hidden directory, e.g. .claude/skills/*.
func (d *discovery) scan(start, skillPattern string) ([]string, error) {
	var dirs []string
	err := fs.WalkDir(d.root, start, func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			// The project root is never a bundle, even if it has a SKILL.md.
			if file == "." {
				return nil
			}
			name := entry.Name()
			if file != start && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor") {
				return fs.SkipDir
			}
			_, err := fs.Lstat(d.root, path.Join(file, SkillFile))
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if !ValidPath(file) {
				return fmt.Errorf("invalid skill folder %q: use a subdirectory of the project", file)
			}
			relative := strings.TrimPrefix(file, start+"/")
			if skillPattern == "" || file != start && doublestar.MatchUnvalidated(skillPattern, relative) {
				dirs = append(dirs, file)
			}
			// The entire subtree is one upload. YAML inside is skill data.
			return fs.SkipDir
		}
		if skillPattern != "" {
			return nil
		}
		parent := path.Base(path.Dir(file))
		if !entry.Type().IsRegular() {
			if d.listOnly {
				return nil
			}
			if file == start || parent == SkillsDir || isYAML(file) && parent == AgentsDir {
				return fmt.Errorf("%s is a symlink or special file", file)
			}
			return nil
		}
		if isYAML(file) {
			return d.agent(file, file == start || parent == AgentsDir)
		}
		if file == start {
			return fmt.Errorf("%s: expected agent YAML, SKILL.md or a directory", file)
		}
		return nil
	})
	return dirs, err
}

func (d *discovery) agent(file string, explicit bool) error {
	if _, ok := d.agents[file]; ok {
		return nil
	}
	raw, err := fs.ReadFile(d.root, file)
	if err != nil {
		return err
	}
	// Arbitrary YAML (workflows, manifests, etc.) is common in repositories.
	// Outside agents/ only infer an agent from both required top-level keys.
	if !explicit {
		var fields map[string]yaml.Node
		if !bytes.Contains(raw, []byte("harness")) || yaml.Unmarshal(raw, &fields) != nil ||
			fields["harness"].Kind == 0 || fields["model"].Kind == 0 {
			return nil
		}
	}
	if !ValidPath(file) {
		return fmt.Errorf("invalid agent filename %q", file)
	}
	if d.listOnly {
		d.agents[file] = Agent{File: file}
		return nil
	}
	a, err := parseAgent(file, raw)
	if err != nil {
		return err
	}
	d.agents[file] = a
	return nil
}

func (d *discovery) resolve(agent, ref string) ([]string, error) {
	if path.IsAbs(ref) || strings.ContainsAny(ref, "\\:") {
		return nil, errors.New("expected a relative skill path")
	}
	bare := ValidSkillName(ref)
	ref = strings.TrimRight(ref, "/")
	if path.Base(ref) == SkillFile {
		ref = path.Dir(ref)
	}
	// Split before joining so a literal bracket in the agent's own path
	// never changes the meaning of the glob.
	base, pattern := ref, ""
	if strings.ContainsAny(ref, "*?[{") {
		base, pattern = doublestar.SplitPattern(ref)
		if !doublestar.ValidatePattern(pattern) || !fs.ValidPath(pattern) {
			return nil, fmt.Errorf("invalid glob %q", ref)
		}
	}
	start := path.Join(path.Dir(agent), base)
	if bare {
		start = path.Join(SkillsDir, ref) // legacy bare name
	}
	if start != "." && !ValidPath(start) {
		return nil, errors.New("skill path must stay inside the project")
	}
	info, err := d.stat(start)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err == nil && pattern != "" {
		dirs, err := d.scan(start, pattern)
		if err != nil {
			return nil, err
		}
		if len(dirs) > 0 {
			return dirs, nil
		}
	} else if err == nil && start != "." && info.IsDir() {
		return []string{start}, nil
	}
	return nil, fmt.Errorf("no skill folder %s containing SKILL.md", path.Join(start, pattern))
}
