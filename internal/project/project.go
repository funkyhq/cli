// Package project reads a funky project directory: the agents/ folder
// `funky init` creates, holding one agent config per YAML file, and the
// skills/ folder beside it, holding one folder per skill.
package project

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/funkyhq/cli/internal/funky"
)

// AgentsDir is the folder, relative to the project root, that holds agent files.
const AgentsDir = "agents"

// An agent's path binds it to an ID in the lockfile. Name is a display name.
type Agent struct {
	funky.AgentSpec `yaml:",inline"`
	File            string   `yaml:"-"`
	Skills          []string `yaml:"skills"`
	// An omitted provider preserves the billing choice on the same harness.
	InheritProvider bool `yaml:"-"`
}

// Init creates the project structure under root. It reports whether
// anything was created; an existing agents/ folder is left untouched.
func Init(root string) (bool, error) {
	dir := filepath.Join(root, AgentsDir)
	info, err := os.Stat(dir)
	if err == nil {
		if !info.IsDir() {
			return false, fmt.Errorf("%s exists and is not a directory", dir)
		}
		return false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	return true, nil
}

// LoadAgents reads every *.yaml and *.yml file directly under
// root/agents, sorted by file name.
func LoadAgents(root string) ([]Agent, error) {
	dir := filepath.Join(root, AgentsDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no %s directory in %s; run `funky init` first", AgentsDir, root)
	}
	if err != nil {
		return nil, err
	}
	var agents []Agent

	for _, e := range entries {
		ext := filepath.Ext(e.Name())
		if e.IsDir() || (ext != ".yaml" && ext != ".yml") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if !utf8.ValidString(e.Name()) || strings.ContainsAny(e.Name(), "\r\n\t\x1b") {
			return nil, fmt.Errorf("invalid agent filename %q", e.Name())
		}
		agent, err := loadAgent(path, strings.TrimSuffix(e.Name(), ext))
		if err != nil {
			return nil, err
		}
		agents = append(agents, agent)
	}
	return agents, nil
}

func loadAgent(path, defaultName string) (Agent, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Agent{}, err
	}
	var a Agent
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&a); err != nil {
		if errors.Is(err, io.EOF) {
			return Agent{}, fmt.Errorf("%s: file is empty", path)
		}
		return Agent{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return Agent{}, fmt.Errorf("%s: expected exactly one YAML document", path)
	}
	// Null has a different meaning from omission for the billing provider.
	var fields map[string]yaml.Node
	if err := yaml.Unmarshal(raw, &fields); err != nil {
		return Agent{}, fmt.Errorf("%s: %w", path, err)
	}
	if prompt, ok := fields["system_prompt"]; ok && prompt.ShortTag() != "!!str" && prompt.ShortTag() != "!!null" {
		return Agent{}, fmt.Errorf("%s: system_prompt must be text or null", path)
	}
	_, set := fields["byok_provider"]
	a.InheritProvider = !set
	a.File = filepath.ToSlash(filepath.Join(AgentsDir, filepath.Base(path)))
	if _, set := fields["name"]; !set {
		a.Name = defaultName
	}
	if _, set := fields["network"]; !set {
		a.Network = funky.Network{Type: "limited", AllowedHosts: &[]string{}}
	}
	if err := a.normalize(); err != nil {
		return Agent{}, fmt.Errorf("%s: %w", path, err)
	}
	return a, nil
}

var (
	hostLabel    = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")
	pipPackage   = regexp.MustCompile("^([a-zA-Z0-9](?:[a-zA-Z0-9._-]*[a-zA-Z0-9])?)(==[0-9][a-zA-Z0-9._+-]*)?$")
	pipSeparator = regexp.MustCompile("[-_.]+")
	npmPackage   = regexp.MustCompile("^((?:@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*)(@[0-9]+[.][0-9]+[.][0-9]+(?:-[a-zA-Z0-9.-]+)?)?$")
	skillID      = regexp.MustCompile("^skill_[a-z0-9]{32}$")
)

// Match Cloud's canonical form so equivalent lists don't cause updates.
func (a *Agent) normalize() error {
	a.Name = strings.TrimSpace(a.Name)
	if a.Name == "" || utf8.RuneCountInString(a.Name) > 100 || strings.ContainsRune(a.Name, 0) {
		return errors.New("name must contain 1–100 characters without NUL")
	}
	if a.Harness == "" || a.Model == "" {
		return errors.New("harness and model are required")
	}
	if a.SystemPrompt != nil {
		if len(*a.SystemPrompt) > 16384 || strings.ContainsRune(*a.SystemPrompt, 0) {
			return errors.New("system_prompt must be at most 16384 UTF-8 bytes without NUL")
		}
		if strings.TrimSpace(*a.SystemPrompt) == "" {
			a.SystemPrompt = nil
		}
	}
	switch a.Network.Type {
	case "unrestricted":
		if a.Network.AllowedHosts != nil {
			return errors.New("omit network.allowed_hosts for unrestricted networks")
		}
	case "limited":
		if a.Network.AllowedHosts == nil {
			return errors.New("network.allowed_hosts is required for limited networks")
		}
		hosts := *a.Network.AllowedHosts
		if len(hosts) > 100 {
			return errors.New("network.allowed_hosts supports up to 100 hosts")
		}
		for i, host := range hosts {
			host = strings.ToLower(host)
			labels := strings.Split(strings.TrimPrefix(host, "*."), ".")
			for _, label := range labels {
				if len(host) > 253 || len(labels) < 2 || !hostLabel.MatchString(label) {
					return fmt.Errorf("network.allowed_hosts: invalid DNS name %q", host)
				}
			}
			if labels[len(labels)-1][0] < 'a' {
				return fmt.Errorf("network.allowed_hosts: invalid DNS name %q", host)
			}
			hosts[i] = host
		}
		slices.Sort(hosts)
		*a.Network.AllowedHosts = slices.Compact(hosts)
	default:
		return errors.New("network.type must be limited or unrestricted")
	}
	var err error
	if a.Packages.Pip, err = packages("pip", a.Packages.Pip, pipPackage); err != nil {
		return err
	}
	if a.Packages.NPM, err = packages("npm", a.Packages.NPM, npmPackage); err != nil {
		return err
	}
	if len(a.SkillIDs)+len(a.Skills) > 32 {
		return errors.New("at most 32 skills per agent")
	}
	if a.SkillIDs == nil {
		a.SkillIDs = []string{}
	}
	slices.Sort(a.SkillIDs)
	for i, id := range a.SkillIDs {
		if !skillID.MatchString(id) || i > 0 && a.SkillIDs[i-1] == id {
			return fmt.Errorf("invalid or duplicate skill_ids entry %q", id)
		}
	}
	for i, skill := range a.Skills {
		if len(skill) > maxSkillName || !skillNameRE.MatchString(skill) || skill == "synced" {
			return fmt.Errorf("skills: %q is not a skill's name; use folder names in skills/", skill)
		}
		if slices.Contains(a.Skills[:i], skill) {
			return fmt.Errorf("skills: %q is listed twice", skill)
		}
	}
	return nil
}

func packages(manager string, specs []string, pattern *regexp.Regexp) ([]string, error) {
	if len(specs) > 100 {
		return nil, fmt.Errorf("packages.%s supports up to 100 packages", manager)
	}
	byName := map[string]string{}
	out := make([]string, 0, len(specs))
	for _, spec := range specs {
		parts := pattern.FindStringSubmatch(spec)
		if parts == nil || len(spec) > 214 {
			return nil, fmt.Errorf("packages.%s: invalid package %q, use a name or exact version", manager, spec)
		}
		name, version := parts[1], parts[2]
		if manager == "pip" {
			name = pipSeparator.ReplaceAllString(strings.ToLower(name), "-")
		}
		if previous, exists := byName[name]; exists {
			if previous != version {
				return nil, fmt.Errorf("packages.%s: use only one version of %s", manager, name)
			}
			continue
		}
		byName[name] = version
		out = append(out, name+version)
	}
	slices.Sort(out)
	return out, nil
}
