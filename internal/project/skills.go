package project

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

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

const (
	maxSkillDescription = 1024
	MaxSkillBytes       = 2 << 20
	MaxSkillFiles       = 256
)

// Skill is one skills/<name>/ folder, packed the way the API takes it.
type Skill struct {
	// Name is the folder's name, and the name its SKILL.md gives.
	Name string
	// Dir is the path the skill was read from.
	Dir string
	// The local ZIP hash stays independent of Cloud's normalized ZIP.
	Archive   []byte
	Digest    string
	FileCount int
	SizeBytes int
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
	if name == "synced" || len(name) > maxSkillName || !skillNameRE.MatchString(name) {
		return Skill{}, fmt.Errorf(
			"%s: a skill's folder name must be 1-64 characters: lowercase letters, digits and single hyphens (synced is reserved)", dir)
	}
	skillFile := filepath.Join(dir, SkillFile)
	raw, err := os.ReadFile(skillFile)
	if errors.Is(err, os.ErrNotExist) {
		return Skill{}, fmt.Errorf("%s: no %s; every skill folder needs one", dir, SkillFile)
	}
	if err != nil {
		return Skill{}, err
	}
	// Agents refer to folders locally. Cloud derives each skill name from SKILL.md.
	declared, err := readSkillMD(raw)
	if err != nil {
		return Skill{}, fmt.Errorf("%s: %w", skillFile, err)
	}
	if declared != name {
		return Skill{}, fmt.Errorf("%s: name %q must match the folder's name, %q", skillFile, declared, name)
	}
	skill := Skill{Name: name, Dir: dir}
	err = skill.pack()
	if err != nil {
		return Skill{}, err
	}
	sum := sha256.Sum256(skill.Archive)
	skill.Digest = hex.EncodeToString(sum[:])
	return skill, nil
}

// frontmatterRE matches a SKILL.md's frontmatter: the YAML between its
// first line, ---, and the next line that is ---.
var frontmatterRE = regexp.MustCompile(`\A---\r?\n((?s:.*?)\r?\n)?---(\r?\n|\z)`)

func readSkillMD(skillMD []byte) (name string, err error) {
	if !utf8.Valid(skillMD) {
		return "", errors.New("is not UTF-8 text")
	}
	// The API reads the file as text, which drops a byte order mark.
	skillMD = bytes.TrimPrefix(skillMD, []byte("\uFEFF"))
	match := frontmatterRE.FindSubmatch(skillMD)
	if match == nil {
		return "", errors.New("must start with frontmatter: a --- line, name and description, a --- line")
	}
	if len(match[1]) > 16384 {
		return "", errors.New("frontmatter must be at most 16384 bytes")
	}
	var front struct {
		Name        yaml.Node `yaml:"name"`
		Description yaml.Node `yaml:"description"`
	}
	if err := yaml.Unmarshal(match[1], &front); err != nil {
		return "", fmt.Errorf("frontmatter is not valid YAML: %w", err)
	}

	nameNode := &front.Name
	if isNull(nameNode) {
		return "", errors.New("frontmatter has no name")
	}
	if nameNode.Kind != yaml.ScalarNode || nameNode.Anchor != "" || nameNode.ShortTag() != "!!str" {
		return "", errors.New("name must be text")
	}

	description := &front.Description
	switch {
	case isNull(description):
		return "", errors.New("frontmatter has no description")
	case description.Kind != yaml.ScalarNode || description.Anchor != "" || description.ShortTag() != "!!str" || strings.ContainsRune(description.Value, 0):
		return "", errors.New("description must be text")
	}
	if strings.TrimSpace(description.Value) == "" {
		return "", errors.New("description must not be blank")
	}
	if n := utf8.RuneCountInString(description.Value); n > maxSkillDescription {
		return "", fmt.Errorf("description is %d characters; at most %d", n, maxSkillDescription)
	}
	return nameNode.Value, nil
}

// isNull reports a field that is missing, or given as nothing (empty, ~
// or null).
func isNull(n *yaml.Node) bool {
	return n.Kind == 0 || (n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null")
}

// ZIP Store plus fixed permissions gives the same bytes on every checkout.
func (s *Skill) pack() error {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	err := filepath.WalkDir(s.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() == ".DS_Store" {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink: a skill holds only plain files and folders", path)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a plain file", path)
		}
		rel, err := filepath.Rel(s.Dir, path)
		if err != nil {
			return err
		}
		header := &zip.FileHeader{Name: filepath.ToSlash(rel), Method: zip.Store}
		header.SetMode(0644)
		if info.Mode()&0111 != 0 {
			header.SetMode(0755)
		}
		s.FileCount++
		if s.FileCount > MaxSkillFiles {
			return fmt.Errorf("%s exceeds 256 files", s.Dir)
		}
		dst, err := zw.CreateHeader(header)
		if err != nil {
			return err
		}
		src, err := os.Open(path)
		if err != nil {
			return err
		}
		defer src.Close()
		n, err := io.Copy(dst, io.LimitReader(src, int64(MaxSkillBytes-s.SizeBytes)+1))
		if err != nil {
			return err
		}
		s.SizeBytes += int(n)
		if s.SizeBytes > MaxSkillBytes {
			return fmt.Errorf("%s exceeds 2 MiB", s.Dir)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	s.Archive = buf.Bytes()
	return nil
}
