package project

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func skillMD(name string) string {
	return "---\nname: " + name + "\ndescription: Writes the weekly report.\n---\n\n# Steps\n"
}

// writeSkillFile writes root/skills/<path>, making the folders above it.
func writeSkillFile(t *testing.T, root, path, body string, mode os.FileMode) string {
	t.Helper()
	full := filepath.Join(root, SkillsDir, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	// WriteFile's mode goes through the umask; the tests mean it exactly.
	if err := os.Chmod(full, mode); err != nil {
		t.Fatal(err)
	}
	return full
}

type entry struct {
	Name string
	Mode int64
	Body string
}

// unpack reads a skill archive back, failing on anything a skill upload
// should not carry.
func unpack(t *testing.T, archive []byte) []entry {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	if !gz.ModTime.IsZero() || gz.Name != "" {
		t.Errorf("gzip header records mtime %v, name %q; want neither", gz.ModTime, gz.Name)
	}
	var entries []entry
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return entries
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag != tar.TypeReg {
			t.Errorf("%s: type %q; want a plain file", h.Name, h.Typeflag)
		}
		if h.Uid != 0 || h.Gid != 0 || h.Uname != "" || h.Gname != "" {
			t.Errorf("%s: records an owner: %d/%d %q/%q", h.Name, h.Uid, h.Gid, h.Uname, h.Gname)
		}
		if !h.ModTime.Equal(packTime) {
			t.Errorf("%s: mtime %v; want the fixed %v", h.Name, h.ModTime, packTime)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, entry{h.Name, h.Mode, string(body)})
	}
}

func TestLoadSkillsWithoutSkillsDir(t *testing.T) {
	skills, err := LoadSkills(t.TempDir())
	if err != nil || skills != nil {
		t.Fatalf("LoadSkills = %v, %v; want no skills, no error", skills, err)
	}
}

func TestLoadSkills(t *testing.T) {
	root := t.TempDir()
	writeSkillFile(t, root, "weekly-report/SKILL.md", skillMD("weekly-report"), 0o644)
	writeSkillFile(t, root, "weekly-report/scripts/fetch.sh", "#!/bin/sh\necho hi\n", 0o755)
	writeSkillFile(t, root, "weekly-report/references/format.md", "# Format\n", 0o644)
	writeSkillFile(t, root, "weekly-report/.DS_Store", "finder", 0o644)
	writeSkillFile(t, root, "weekly-report/references/.DS_Store", "finder", 0o644)
	writeSkillFile(t, root, "audit/SKILL.md", skillMD("audit"), 0o644)
	// Neither is a skill: a file beside the folders, a dot folder.
	writeSkillFile(t, root, "README.md", "about these skills", 0o644)
	writeSkillFile(t, root, ".cache/SKILL.md", "not frontmatter", 0o644)
	// A folder holding no file is not packed.
	if err := os.MkdirAll(filepath.Join(root, SkillsDir, "weekly-report", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}

	skills, err := LoadSkills(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(skills) != 2 || skills[0].Name != "audit" || skills[1].Name != "weekly-report" {
		t.Fatalf("skills = %+v; want audit then weekly-report", skills)
	}
	report := skills[1]
	if want := filepath.Join(root, SkillsDir, "weekly-report"); report.Dir != want {
		t.Errorf("Dir = %s; want %s", report.Dir, want)
	}
	sum := sha256.Sum256(report.Archive)
	if want := hex.EncodeToString(sum[:]); report.Digest != want {
		t.Errorf("Digest = %s; want the archive's SHA-256, %s", report.Digest, want)
	}

	want := []entry{
		{"SKILL.md", 0o644, skillMD("weekly-report")},
		{"references/format.md", 0o644, "# Format\n"},
		{"scripts/fetch.sh", 0o755, "#!/bin/sh\necho hi\n"},
	}
	if got := unpack(t, report.Archive); !reflect.DeepEqual(got, want) {
		t.Errorf("archive holds\n%+v\nwant\n%+v", got, want)
	}
}

// What makes an unchanged skill upload nothing: the archive depends on
// the files' paths, bytes and executable bits, and on nothing else.
func TestSkillDigest(t *testing.T) {
	build := func(t *testing.T, edit func(root string)) string {
		t.Helper()
		root := t.TempDir()
		writeSkillFile(t, root, "report/SKILL.md", skillMD("report"), 0o644)
		writeSkillFile(t, root, "report/run.sh", "echo hi\n", 0o755)
		if edit != nil {
			edit(root)
		}
		skills, err := LoadSkills(root)
		if err != nil {
			t.Fatal(err)
		}
		return skills[0].Digest
	}
	base := build(t, nil)

	t.Run("unchanged by when and how the files were checked out", func(t *testing.T) {
		got := build(t, func(root string) {
			dir := filepath.Join(root, SkillsDir, "report")
			old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
			// Another umask: the same files, group-writable and private.
			for file, mode := range map[string]os.FileMode{"SKILL.md": 0o664, "run.sh": 0o700} {
				if err := os.Chmod(filepath.Join(dir, file), mode); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(filepath.Join(dir, file), old, old); err != nil {
					t.Fatal(err)
				}
			}
			writeSkillFile(t, root, "report/.DS_Store", "finder", 0o644)
		})
		if got != base {
			t.Errorf("digest changed: %s, was %s", got, base)
		}
	})

	changes := map[string]func(root string){
		"a file's bytes": func(root string) {
			writeSkillFile(t, root, "report/run.sh", "echo bye\n", 0o755)
		},
		"a file's executable bit": func(root string) {
			if err := os.Chmod(filepath.Join(root, SkillsDir, "report", "run.sh"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"a new file": func(root string) {
			writeSkillFile(t, root, "report/notes.md", "", 0o644)
		},
		"a file's path": func(root string) {
			dir := filepath.Join(root, SkillsDir, "report")
			if err := os.Rename(filepath.Join(dir, "run.sh"), filepath.Join(dir, "go.sh")); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, edit := range changes {
		t.Run("changed by "+name, func(t *testing.T) {
			if got := build(t, edit); got == base {
				t.Errorf("digest is still %s", got)
			}
		})
	}
}

func TestLoadSkillsErrors(t *testing.T) {
	cases := map[string]struct {
		setup func(t *testing.T, root string)
		want  string
	}{
		"folder name is not a skill name": {
			setup: func(t *testing.T, root string) {
				writeSkillFile(t, root, "Weekly_Report/SKILL.md", skillMD("Weekly_Report"), 0o644)
			},
			want: "lowercase letters, digits and single hyphens",
		},
		"folder name is too long": {
			setup: func(t *testing.T, root string) {
				name := strings.Repeat("a", 65)
				writeSkillFile(t, root, name+"/SKILL.md", skillMD(name), 0o644)
			},
			want: "1-64 characters",
		},
		"no SKILL.md": {
			setup: func(t *testing.T, root string) {
				writeSkillFile(t, root, "report/notes.md", "hi", 0o644)
			},
			want: "no SKILL.md",
		},
		"SKILL.md one folder down": {
			setup: func(t *testing.T, root string) {
				writeSkillFile(t, root, "report/report/SKILL.md", skillMD("report"), 0o644)
			},
			want: "no SKILL.md",
		},
		"no frontmatter": {
			setup: func(t *testing.T, root string) {
				writeSkillFile(t, root, "report/SKILL.md", "# Report\n", 0o644)
			},
			want: "must start with frontmatter",
		},
		"frontmatter never closes": {
			setup: func(t *testing.T, root string) {
				writeSkillFile(t, root, "report/SKILL.md", "---\nname: report\n", 0o644)
			},
			want: "must start with frontmatter",
		},
		"frontmatter is not YAML": {
			setup: func(t *testing.T, root string) {
				writeSkillFile(t, root, "report/SKILL.md", "---\nname: [report\n---\n", 0o644)
			},
			want: "not valid YAML",
		},
		"empty frontmatter": {
			setup: func(t *testing.T, root string) {
				writeSkillFile(t, root, "report/SKILL.md", "---\n---\n", 0o644)
			},
			want: "frontmatter has no name",
		},
		"name is not text": {
			setup: func(t *testing.T, root string) {
				writeSkillFile(t, root, "report/SKILL.md", "---\nname: [report]\n---\n", 0o644)
			},
			want: "frontmatter has no name",
		},
		"name differs from the folder": {
			setup: func(t *testing.T, root string) {
				writeSkillFile(t, root, "report/SKILL.md", skillMD("weekly-report"), 0o644)
			},
			want: `name "weekly-report" must match the folder's name, "report"`,
		},
		"symlink inside a skill": {
			setup: func(t *testing.T, root string) {
				target := writeSkillFile(t, root, "report/SKILL.md", skillMD("report"), 0o644)
				link := filepath.Join(root, SkillsDir, "report", "copy.md")
				if err := os.Symlink(target, link); err != nil {
					t.Fatal(err)
				}
			},
			want: "copy.md is a symlink",
		},
		"skill folder is a symlink": {
			setup: func(t *testing.T, root string) {
				elsewhere := t.TempDir()
				if err := os.WriteFile(filepath.Join(elsewhere, SkillFile), []byte(skillMD("report")), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(root, SkillsDir), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(elsewhere, filepath.Join(root, SkillsDir, "report")); err != nil {
					t.Fatal(err)
				}
			},
			want: "report is a symlink",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			tc.setup(t, root)
			_, err := LoadSkills(root)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v; want it to contain %q", err, tc.want)
			}
		})
	}
}

// The frontmatter rule is the API's: the same SKILL.md must read the
// same way on both sides.
func TestSkillName(t *testing.T) {
	cases := map[string]string{
		"---\nname: report\ndescription: d\n---\nbody":         "report",
		"---\r\nname: report\r\ndescription: d\r\n---\r\nbody": "report",
		"--- \nname: \"report\"\n---":                          "report",
		"---\nname: report\n---\n---\nname: other\n---\n":      "report",
	}
	for doc, want := range cases {
		got, err := skillName([]byte(doc))
		if err != nil || got != want {
			t.Errorf("skillName(%q) = %q, %v; want %q", doc, got, err, want)
		}
	}
}
