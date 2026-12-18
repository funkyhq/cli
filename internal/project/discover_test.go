package project

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func put(t *testing.T, root, file, body string) {
	t.Helper()
	full := filepath.Join(root, file)
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverProject(t *testing.T) {
	root := t.TempDir()
	put(t, root, "packages/backend/review.yml", minimal+`skills:
  - ../../.claude/skills/report
  - "./extras/*"
  - "../../tools/**/SKILL.md"
  - audit
`)
	put(t, root, "packages/backend/extras/README.md", "not a skill")
	put(t, root, "packages/backend/extras/notes/data.txt", "not a skill")
	put(t, root, "packages/backend/extras/check/agents/data.yaml", "not an agent")
	put(t, root, "tools/node_modules/test/SKILL.md", "not ours")
	put(t, root, ".git/records/SKILL.md", "not ours")
	put(t, root, ".github/workflows/test.yml", "on: push\n")
	put(t, root, "unrelated.yaml", "foo: [not valid YAML")
	put(t, root, "other/agents/agent.yaml", minimal)
	want := []string{".claude/skills/report", "packages/backend/extras/check", "skills/audit", "tools/deep/one", "tools/two"}
	for _, dir := range want {
		put(t, root, dir+"/SKILL.md", skillMD(filepath.Base(dir)))
	}
	for _, args := range [][]string{
		{"."},
		{"packages/backend/review.yml"},
		{"packages/", "packages/backend", "./tools", "tools/two/SKILL.md"},
	} {
		got, err := Load(root, args, nil)
		if err != nil {
			t.Fatal(args, err)
		}
		var dirs []string
		for _, s := range got.Skills {
			dirs = append(dirs, s.Dir)
		}
		if !slices.Equal(dirs, want) {
			t.Errorf("selected %v: skills %v, want %v", args, dirs, want)
		}
		n := 1
		if args[0] == "." {
			n = 2
		}
		if len(got.Agents) != n || got.Agents[n-1].File != "packages/backend/review.yml" {
			t.Fatalf("selected %v: agents %+v", args, got.Agents)
		}
		refs := got.Agents[n-1].Skills
		slices.Sort(refs)
		if !slices.Equal(refs, want) {
			t.Errorf("resolved references %v, want %v", refs, want)
		}
	}
}

func TestDiscoverySkipsHiddenDirectories(t *testing.T) {
	root := t.TempDir()
	put(t, root, "agents/reviewer.yaml", minimal+"skills: ['../**/SKILL.md']\n")
	put(t, root, "tools/report/SKILL.md", skillMD("report"))
	put(t, root, ".claude/skills/private/SKILL.md", skillMD("private"))
	put(t, root, "tools/.drafts/check/SKILL.md", skillMD("check"))
	put(t, root, "tools/.drafts/agents/test.yaml", minimal)

	files, err := Load(root, []string{"."}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(files.Skills) != 1 || files.Skills[0].Dir != "tools/report" {
		t.Fatalf("expected only tools/report, got %d skills", len(files.Skills))
	}
	if len(files.Agents) != 1 || !slices.Equal(files.Agents[0].Skills, []string{"tools/report"}) {
		t.Fatalf("agents and glob matches: %+v", files.Agents)
	}
}

func TestSelectionIsLocal(t *testing.T) {
	root := t.TempDir()
	put(t, root, "unrelated/agents/invalid.yaml", "invalid: [")
	put(t, root, "agents/demo.yml", minimal+"skills: [../shared/check]\n")
	put(t, root, "shared/check/SKILL.md", skillMD("check"))
	put(t, root, "shared/bad/SKILL.md", "invalid")
	files, err := Load(root, []string{"./agents/demo.yml", "shared/check/"}, nil)
	if err != nil || len(files.Agents) != 1 || len(files.Skills) != 1 {
		t.Fatal(files, err)
	}
	for _, arg := range []string{"shared/check", "shared/check/SKILL.md"} {
		files, err = Load(root, []string{arg}, nil)
		if err != nil || len(files.Agents) != 0 || len(files.Skills) != 1 || files.Skills[0].Dir != "shared/check" {
			t.Fatal(files, err)
		}
	}
	for _, arg := range []string{"../", "absent/SKILL.md", "agents/SKILL.md", "missing", ".git", ""} {
		if _, err := Load(root, []string{arg}, nil); err == nil {
			t.Errorf("accepted %q", arg)
		}
	}
}

func TestMissingSelections(t *testing.T) {
	root := t.TempDir()
	tracked := map[string]string{
		"agents/gone.yaml": "agent",
		"skills/old":       "skill",
		"skills/older":     "skill",
		"skills-alt/other": "skill",
	}
	for _, tc := range []struct {
		arg  string
		want []string
	}{
		{"agents/gone.yaml", []string{"agents/gone.yaml"}},
		{"skills/old", []string{"skills/old"}},
		{"skills/old/SKILL.md", []string{"skills/old"}},
		{"skills/", []string{"skills/old", "skills/older"}},
	} {
		files, err := Load(root, []string{tc.arg}, tracked)
		if err != nil || !slices.Equal(files.Missing, tc.want) {
			t.Errorf("%q: missing %v, want %v, err %v", tc.arg, files.Missing, tc.want, err)
		}
	}
	for _, arg := range []string{"agents/typo.yaml", "skills/ol", "skills/SKILL.md", "skills/old/typo"} {
		if _, err := Load(root, []string{arg}, tracked); err == nil {
			t.Errorf("accepted untracked missing path %q", arg)
		}
	}
}

func TestRootSkillMarker(t *testing.T) {
	root := t.TempDir()
	put(t, root, "SKILL.md", "not a skill bundle")
	put(t, root, "agents/reviewer.yaml", minimal+"skills: ['../**/SKILL.md']\n")
	put(t, root, "tools/check/SKILL.md", skillMD("check"))

	files, err := Load(root, []string{"."}, nil)
	if err != nil || len(files.Agents) != 1 || !slices.Equal(files.Agents[0].Skills, []string{"tools/check"}) {
		t.Errorf("root scan and skill glob: agents %v, err %v", files.Agents, err)
	}
	got, err := (Files{}).Untracked(root)
	want := []Candidate{{Path: "tools/check", Kind: "skill"}, {Path: "agents/reviewer.yaml", Kind: "agent"}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("untracked: got %v, want %v, err %v", got, want, err)
	}
	if _, err := Load(root, []string{"./SKILL.md"}, nil); err == nil || !strings.Contains(err.Error(), "subdirectory") {
		t.Errorf("explicit root SKILL.md should require a subdirectory, got %v", err)
	}
}

func TestSkillReferenceErrors(t *testing.T) {
	root := t.TempDir()
	put(t, root, "shared/check/SKILL.md", skillMD("check"))
	put(t, root, "shared/README.md", "not a skill")
	for _, ref := range []string{
		"../../escape", "/outside/check", "../shared/absent", "../shared/missing*",
		"../shared/README.md", "../shared/[", "../shared", "../.git/test",
	} {
		put(t, root, "agents/test.yaml", minimal+fmt.Sprintf("skills: [%q]\n", ref))
		if _, err := Load(root, []string{"."}, nil); err == nil {
			t.Errorf("accepted %q", ref)
		}
	}
	for i := range 33 {
		name := fmt.Sprintf("test-%d", i)
		put(t, root, "shared/"+name+"/SKILL.md", skillMD(name))
	}
	put(t, root, "agents/test.yaml", minimal+"skills: ['../shared/*']\n")
	if _, err := Load(root, []string{"agents"}, nil); err == nil || !strings.Contains(err.Error(), "32") {
		t.Fatal(err)
	}
}

func TestRefuseLinkedPaths(t *testing.T) {
	root := t.TempDir()
	put(t, root, "shared/check/SKILL.md", skillMD("check"))
	put(t, root, "agents/test.yaml", minimal+"skills: [../alias/check]\n")
	if err := os.Symlink("shared", filepath.Join(root, "alias")); err != nil {
		t.Skip(err)
	}
	for _, arg := range []string{"alias", "alias/check", "agents/test.yaml"} {
		if _, err := Load(root, []string{arg}, nil); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Errorf("%q: %v", arg, err)
		}
	}
}

func TestUntrackedExcludesTrackedDependencies(t *testing.T) {
	root := t.TempDir()
	put(t, root, "agents/current.yaml", minimal+"skills: [../tools/check]\n")
	put(t, root, "tools/check/SKILL.md", skillMD("check"))
	put(t, root, "tools/check/agents/data.yaml", "not a resource")
	put(t, root, "tools/new/SKILL.md", "not validated yet")
	put(t, root, "agents/other.yaml", minimal)
	put(t, root, ".hidden/secret/SKILL.md", skillMD("secret"))
	files, err := Load(root, nil, map[string]string{"agents/current.yaml": "agent"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := files.Untracked(root)
	want := []Candidate{{Path: "tools/new", Kind: "skill"}, {Path: "agents/other.yaml", Kind: "agent"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatal(got, err)
	}
}
