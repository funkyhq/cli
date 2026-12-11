package project

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// SkillsDir is the folder, relative to the project root, that holds
// skills: one folder per skill, each with a SKILL.md.
const SkillsDir = "skills"

// SkillFile is the file every skill folder has at its top level.
const SkillFile = "SKILL.md"

// The API's rule for a skill's name: lowercase letters, digits and single
// hyphens, none at either end, 64 characters at most.
var skillNameRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

const maxSkillName = 64

// Skill is one skills/<name>/ folder, packed the way the API takes it.
type Skill struct {
	// Name is the folder's name, and the name its SKILL.md gives.
	Name string
	// Dir is the path the skill was read from.
	Dir string
	// Archive is the gzipped tar of the folder's contents, SKILL.md at
	// its top level: the body of an upload.
	Archive []byte
	// Digest is the SHA-256 of Archive in lowercase hex, which is what
	// the API reports as a stored skill version's `archive`. Equal
	// digests mean the stored version holds these files; see packSkill
	// for when unchanged files give an unchanged digest.
	Digest string
}

// LoadSkills reads every folder directly under root/skills, sorted by
// name. A project without a skills folder has no skills. Files beside
// the skill folders, and folders whose name starts with a dot, are not
// skills and are skipped. A symlink is refused rather than skipped, so
// a skill that is linked in from elsewhere does not silently go missing.
func LoadSkills(root string) ([]Skill, error) {
	dir := filepath.Join(root, SkillsDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	// os.ReadDir sorts by name.
	var skills []Skill
	for _, e := range entries {
		if e.Type()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("%s is a symlink: a skill is a real folder under %s",
				filepath.Join(dir, e.Name()), SkillsDir)
		}
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		skill, err := loadSkill(filepath.Join(dir, e.Name()), e.Name())
		if err != nil {
			return nil, err
		}
		skills = append(skills, skill)
	}
	return skills, nil
}

func loadSkill(dir, name string) (Skill, error) {
	if len(name) > maxSkillName || !skillNameRE.MatchString(name) {
		return Skill{}, fmt.Errorf(
			"%s: a skill's folder name must be 1-64 characters: lowercase letters, digits and single hyphens", dir)
	}
	skillFile := filepath.Join(dir, SkillFile)
	raw, err := os.ReadFile(skillFile)
	if errors.Is(err, os.ErrNotExist) {
		return Skill{}, fmt.Errorf("%s: no %s; every skill folder needs one", dir, SkillFile)
	}
	if err != nil {
		return Skill{}, err
	}
	// The API names a skill from its SKILL.md, and apply finds the skill
	// a folder manages by that name, so the two must agree.
	declared, err := skillName(raw)
	if err != nil {
		return Skill{}, fmt.Errorf("%s: %w", skillFile, err)
	}
	if declared != name {
		return Skill{}, fmt.Errorf("%s: name %q must match the folder's name, %q", skillFile, declared, name)
	}
	archive, err := packSkill(dir)
	if err != nil {
		return Skill{}, err
	}
	sum := sha256.Sum256(archive)
	return Skill{Name: name, Dir: dir, Archive: archive, Digest: hex.EncodeToString(sum[:])}, nil
}

// frontmatterRE matches a SKILL.md's frontmatter: the YAML between its
// first line, ---, and the next line that is ---.
var frontmatterRE = regexp.MustCompile(`\A---[ \t]*\r?\n((?s:.*?)\r?\n)?---[ \t]*(\r?\n|\z)`)

// skillName is the name a SKILL.md's frontmatter gives. Only the name is
// read here; the API checks the rest and its messages are passed through.
func skillName(skillMD []byte) (string, error) {
	match := frontmatterRE.FindSubmatch(skillMD)
	if match == nil {
		return "", errors.New("must start with frontmatter: a --- line, name and description, a --- line")
	}
	var front struct {
		Name any `yaml:"name"`
	}
	if err := yaml.Unmarshal(match[1], &front); err != nil {
		return "", fmt.Errorf("frontmatter is not valid YAML: %w", err)
	}
	name, ok := front.Name.(string)
	if !ok || name == "" {
		return "", errors.New("frontmatter has no name")
	}
	return name, nil
}

// packTime is the modification time every packed file is given. Any
// fixed time would do, but not one before 1980: files unpack with this
// time, and zip, which a skill's script may well use, cannot store an
// earlier one.
var packTime = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// packSkill is the gzipped tar of dir's contents. One build of the CLI
// packs the same files to the same bytes on any machine and at any time:
// entries go in a fixed order, and nothing of the machine is recorded (no
// owner, and packTime for every modification time). Of a file's mode only "executable or
// not" is kept, which is what git keeps, so a script stays runnable in
// the sandbox and a checkout's umask changes nothing.
//
// Another build of the CLI may compress the same files to other bytes
// (Go's compressor is free to change between releases), so the digest
// can change once across an upgrade with no file changed.
func packSkill(dir string) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	// WalkDir visits a directory's entries in lexical order, so the
	// order of entries depends on the names alone.
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// Folders are not written: unpacking a file makes the folders
		// above it. Finder's .DS_Store is never part of a skill.
		if d.IsDir() || d.Name() == ".DS_Store" {
			return nil
		}
		if !d.Type().IsRegular() {
			what := "not a plain file"
			if d.Type()&fs.ModeSymlink != 0 {
				what = "a symlink"
			}
			return fmt.Errorf("%s is %s: a skill holds only plain files and folders", path, what)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		mode := int64(0o644)
		if info.Mode().Perm()&0o111 != 0 {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeReg,
			Name:     filepath.ToSlash(rel),
			Mode:     mode,
			Size:     int64(len(body)),
			ModTime:  packTime,
		}); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		_, err = tw.Write(body)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
