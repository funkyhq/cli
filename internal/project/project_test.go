package project

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeAgent(t *testing.T, root, file, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, AgentsDir, file), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

const minimal = `
harness: codex
model: gpt-6.2-sol
`

func TestInitCreatesAgentsDirOnce(t *testing.T) {
	root := t.TempDir()
	created, err := Init(root)
	if err != nil || !created {
		t.Fatalf("first Init = %v, %v; want true, nil", created, err)
	}
	if info, err := os.Stat(filepath.Join(root, AgentsDir)); err != nil || !info.IsDir() {
		t.Fatalf("agents dir missing: %v", err)
	}
	created, err = Init(root)
	if err != nil || created {
		t.Fatalf("second Init = %v, %v; want false, nil", created, err)
	}
}

func TestInitRefusesFileNamedAgents(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, AgentsDir), nil, 0o644)
	if _, err := Init(root); err == nil {
		t.Fatal("Init over a file: want error")
	}
}

func TestDiscoveryWithoutInit(t *testing.T) {
	files, err := Load(t.TempDir(), []string{"."}, nil)
	if err != nil || len(files.Agents) != 0 || len(files.Skills) != 0 {
		t.Fatal(files, err)
	}
}

func TestLoadAgents(t *testing.T) {
	root := t.TempDir()
	Init(root)
	writeAgent(t, root, "b.yml", minimal)
	writeAgent(t, root, "a.yaml", "name: alpha\n"+minimal)
	writeAgent(t, root, "notes.md", "ignored")

	files, err := Load(root, []string{"."}, nil)
	agents := files.Agents
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 2 || agents[0].Name != "alpha" || agents[1].Name != "b" {
		t.Fatalf("agents = %+v; want alpha (a.yaml) then b", agents)
	}

	a := agents[1]
	if a.Network.Type != "limited" || a.Network.AllowedHosts == nil || a.Packages.Pip == nil || a.Packages.NPM == nil || a.SkillIDs == nil || a.SystemPrompt != nil {
		t.Errorf("wrong defaults: %+v", a)
	}
}

func TestPromptAndCanonicalization(t *testing.T) {
	root := t.TempDir()
	Init(root)
	writeAgent(t, root, "a.yaml", minimal+`name: "  Code reviewer "
system_prompt: |
  You are a reviewer.
    Keep this indented.
network: {type: limited, allowed_hosts: [GitHub.com, api.github.com, github.com]}
packages: {pip: [Foo_Bar, foo-bar, a], npm: [express, express]}
`)
	writeAgent(t, root, "b.yml", minimal+"name: Code reviewer\nsystem_prompt: '   '\nbyok_provider: null\n")
	files, err := Load(root, []string{"."}, nil)
	agents := files.Agents
	if err != nil {
		t.Fatal(err)
	}
	a, b := agents[0], agents[1]
	if a.Name != "Code reviewer" || b.Name != a.Name || *a.SystemPrompt != "You are a reviewer.\n  Keep this indented.\n" || b.SystemPrompt != nil {
		t.Fatal(a, b)
	}
	if !a.InheritProvider || b.InheritProvider {
		t.Fatal("null provider must select subscription")
	}
	if strings.Join(*a.Network.AllowedHosts, ",") != "api.github.com,github.com" || strings.Join(a.Packages.Pip, ",") != "a,foo-bar" || len(a.Packages.NPM) != 1 {
		t.Fatal(a)
	}
}

func TestVaultIDs(t *testing.T) {
	parse := func(value string) (Agent, error) {
		return parseAgent("a.yaml", []byte(minimal+"vault_ids: "+value+"\n"))
	}
	ids := []string{"vlt_" + strings.Repeat("A", 60)}
	for i := 1; i <= 50; i++ {
		ids = append(ids, fmt.Sprintf("vlt_Team-%d", i))
	}
	if a, err := parse("[" + strings.Join(ids[:50], ", ") + "]"); err != nil || len(a.VaultIDs) != 50 {
		t.Fatal(a.VaultIDs, err)
	}
	for _, value := range []string{
		"null", "[null]", "[vlt_a, null]", "[vlt_]", "[vault_abc]", "[vlt_a.b]",
		"[vlt_" + strings.Repeat("x", 61) + "]", "[vlt_a, vlt_b, vlt_a]",
		"[" + strings.Join(ids, ", ") + "]",
	} {
		if _, err := parse(value); err == nil || !strings.Contains(err.Error(), "vault_ids") {
			t.Errorf("vault_ids: %s, expected validation error, got %v", value, err)
		}
	}
}

func TestLoadAgentsErrors(t *testing.T) {
	cases := map[string]struct {
		files map[string]string
		want  string
	}{
		"missing fields":   {map[string]string{"a.yaml": "system_prompt: hi\n"}, "harness and model"},
		"legacy":           {map[string]string{"a.yaml": minimal + "systemPrompt: hi\n"}, "systemPrompt"},
		"legacy metadata":  {map[string]string{"a.yaml": minimal + "metadata: {}\n"}, "metadata"},
		"bad name":         {map[string]string{"a.yaml": "name: '   '\n" + minimal}, "name"},
		"bad network":      {map[string]string{"a.yaml": minimal + "network: {type: limited, allowed_hosts: [https://github.com]}\n"}, "invalid DNS"},
		"bad pip version":  {map[string]string{"a.yaml": minimal + "packages: {pip: [ruff, ruff==0.5.0]}\n"}, "one version"},
		"too long prompt":  {map[string]string{"a.yaml": minimal + "system_prompt: " + strings.Repeat("é", 8193)}, "16384"},
		"nontext prompt":   {map[string]string{"a.yaml": minimal + "system_prompt: false\n"}, "system_prompt"},
		"nul in prompt":    {map[string]string{"a.yaml": minimal + "system_prompt: \"a\\0b\"\n"}, "without NUL"},
		"empty file":       {map[string]string{"a.yaml": ""}, "empty"},
		"multiple docs":    {map[string]string{"a.yaml": minimal + "---\n" + minimal}, "one YAML document"},
		"skill not a name": {map[string]string{"a.yaml": minimal + "skills: [Report_Name]\n"}, `"Report_Name" is not a skill's name`},
		"skill too long":   {map[string]string{"a.yaml": minimal + "skills: [" + strings.Repeat("a", 65) + "]\n"}, "is not a skill's name"},
		"skill twice":      {map[string]string{"a.yaml": minimal + "skills: [report, audit, report]\n"}, `"report" is listed twice`},
		"skill by id":      {map[string]string{"a.yaml": minimal + "skills: [{skillId: abc}]\n"}, "cannot unmarshal !!map into string"},
		"skills not list":  {map[string]string{"a.yaml": minimal + "skills: report\n"}, "cannot unmarshal !!str"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			Init(root)
			for f, body := range tc.files {
				writeAgent(t, root, f, body)
			}
			_, err := Load(root, []string{"."}, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v; want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestLoadAgentsSkills(t *testing.T) {
	root := t.TempDir()
	Init(root)
	writeSkillFile(t, root, "pr-summary/SKILL.md", skillMD("pr-summary"), 0644)
	writeSkillFile(t, root, "audit/SKILL.md", skillMD("audit"), 0644)
	writeAgent(t, root, "a.yaml", minimal+"skills: [pr-summary, audit]\n")
	writeAgent(t, root, "b.yaml", minimal)

	files, err := Load(root, []string{"."}, nil)
	agents := files.Agents
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(agents[0].Skills, ","); got != "skills/pr-summary,skills/audit" {
		t.Errorf("skills = %s; want them as written, pr-summary,audit", got)
	}
	if len(agents[1].Skills) != 0 {
		t.Errorf("skills = %v; want none", agents[1].Skills)
	}
}
