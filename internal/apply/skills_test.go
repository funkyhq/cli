package apply

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/funkyhq/cli/internal/funky"
	"github.com/funkyhq/cli/internal/project"
)

// serveSkills is an in-memory /v1/skills with the real API's upload
// semantics: the name comes from the archive's SKILL.md, a create always
// makes a new skill, an upload to an id always adds a version, and an
// upload under another name answers 409.
func (f *fakeAPI) serveSkills(w http.ResponseWriter, r *http.Request, body []byte) {
	f.skillRequests = append(f.skillRequests, r.Method+" "+r.URL.Path)
	fail := func(status int, kind, message string) {
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]any{"type": kind, "message": message}})
	}
	if r.Method == "GET" && r.URL.Path == "/v1/skills" {
		start := 0
		if after := r.URL.Query().Get("after"); after != "" {
			for i, s := range f.skills {
				if s.ID == after {
					start = i + 1
				}
			}
		}
		end := min(start+f.pageLen, len(f.skills))
		page := map[string]any{"data": f.skills[start:end], "hasMore": end < len(f.skills)}
		if end > start {
			page["lastId"] = f.skills[end-1].ID
		}
		json.NewEncoder(w).Encode(page)
		return
	}
	if r.Method != "POST" {
		w.WriteHeader(404)
		return
	}
	name, err := archiveSkillName(body)
	if err != nil {
		fail(400, "invalid_request_error", err.Error())
		return
	}
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	if r.URL.Path == "/v1/skills" {
		skill := funky.Skill{ID: fmt.Sprintf("sk_%d", len(f.skills)+1), Name: name, Archive: digest, Version: 1}
		f.skills = append(f.skills, skill)
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(skill)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/v1/skills/")
	for i := range f.skills {
		skill := &f.skills[i]
		if skill.ID != id {
			continue
		}
		if skill.Name != name {
			fail(409, "conflict_error", fmt.Sprintf("skill %s is named %s, and this archive's SKILL.md says %s", id, skill.Name, name))
			return
		}
		skill.Archive = digest
		skill.Version++
		json.NewEncoder(w).Encode(skill)
		return
	}
	fail(404, "not_found_error", "no skill "+id)
}

var nameLine = regexp.MustCompile(`(?m)^name: (.+)$`)

// archiveSkillName reads an upload the way the API does, as far as the
// name: a gzipped tar with a SKILL.md at its top level.
func archiveSkillName(archive []byte) (string, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return "", errors.New("the archive is not gzip")
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err != nil {
			return "", errors.New("the archive has no SKILL.md at its top level")
		}
		if h.Name != project.SkillFile {
			continue
		}
		body, _ := io.ReadAll(tr)
		match := nameLine.FindSubmatch(body)
		if match == nil {
			return "", errors.New("SKILL.md's frontmatter has no name")
		}
		return string(match[1]), nil
	}
}

// writeSkill writes the skill folder root/skills/<name>.
func writeSkill(t *testing.T, root, name string, files map[string]string) {
	t.Helper()
	writeSkillAt(t, filepath.Join(root, project.SkillsDir, name), files)
}

// writeSkillAt writes a skill folder at dir, named as the folder is.
func writeSkillAt(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	name := filepath.Base(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	skillMD := "---\nname: " + name + "\ndescription: What " + name + " does.\n---\n"
	if err := os.WriteFile(filepath.Join(dir, project.SkillFile), []byte(skillMD), 0o644); err != nil {
		t.Fatal(err)
	}
	for file, body := range files {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func planSkills(t *testing.T, client *funky.Client, root string) []SkillChange {
	t.Helper()
	agents, err := project.LoadAgents(root)
	if err != nil {
		t.Fatal(err)
	}
	skills, err := project.LoadSkills(root, agents)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := PlanSkills(context.Background(), client, skills)
	if err != nil {
		t.Fatal(err)
	}
	return changes
}

func runSkills(t *testing.T, client *funky.Client, root string) []SkillChange {
	t.Helper()
	changes := planSkills(t, client, root)
	results, err := ApplySkills(context.Background(), client, changes)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != len(changes) {
		t.Fatalf("%d results for %d changes", len(results), len(changes))
	}
	return changes
}

func skillActions(changes []SkillChange) string {
	var s []string
	for _, c := range changes {
		s = append(s, c.Skill.Name+":"+string(c.Action))
	}
	return strings.Join(s, " ")
}

// uploads is the POSTs the fake has seen, and forgets them.
func (f *fakeAPI) uploads() string {
	var posts []string
	for _, r := range f.skillRequests {
		if strings.HasPrefix(r, "POST ") {
			posts = append(posts, strings.TrimPrefix(r, "POST "))
		}
	}
	f.skillRequests = nil
	return strings.Join(posts, " ")
}

func TestApplySkillsUploadsOnlyNewAndChangedFolders(t *testing.T) {
	api, client, root := setup(t, nil)
	writeSkill(t, root, "audit", nil)
	writeSkill(t, root, "pr-summary", map[string]string{"diff.sh": "git diff\n"})

	if got := skillActions(runSkills(t, client, root)); got != "audit:create pr-summary:create" {
		t.Fatalf("first apply = %s", got)
	}
	if got := api.uploads(); got != "/v1/skills /v1/skills" {
		t.Fatalf("first apply uploaded to %q; want two new skills", got)
	}
	local, _ := project.LoadSkills(root, nil)
	for i, want := range []funky.Skill{
		{ID: "sk_1", Name: "audit", Archive: local[0].Digest, Version: 1},
		{ID: "sk_2", Name: "pr-summary", Archive: local[1].Digest, Version: 1},
	} {
		if api.skills[i] != want {
			t.Errorf("skill %d = %+v; want %+v", i, api.skills[i], want)
		}
	}

	// The API adds a version on every upload, so nothing may be sent.
	if got := skillActions(runSkills(t, client, root)); got != "audit:unchanged pr-summary:unchanged" {
		t.Fatalf("second apply = %s; want no changes", got)
	}
	if got := api.uploads(); got != "" {
		t.Fatalf("second apply uploaded to %q; want no upload", got)
	}

	writeSkill(t, root, "pr-summary", map[string]string{"diff.sh": "git diff --stat\n"})
	changes := runSkills(t, client, root)
	if got := skillActions(changes); got != "audit:unchanged pr-summary:update" {
		t.Fatalf("third apply = %s", got)
	}
	if changes[1].Remote == nil || changes[1].Remote.ID != "sk_2" || changes[1].Remote.Version != 1 {
		t.Errorf("planned against %+v; want sk_2 at v1", changes[1].Remote)
	}
	if got := api.uploads(); got != "/v1/skills/sk_2" {
		t.Fatalf("third apply uploaded to %q; want only pr-summary's id", got)
	}
	local, _ = project.LoadSkills(root, nil)
	if got := api.skills[1]; got.Version != 2 || got.Archive != local[1].Digest {
		t.Errorf("pr-summary = %+v; want v2 holding the new files", got)
	}
	if len(api.skills) != 2 || api.skills[0].Version != 1 {
		t.Errorf("skills = %+v; want two skills, audit still at v1", api.skills)
	}

	if got := skillActions(runSkills(t, client, root)); got != "audit:unchanged pr-summary:unchanged" {
		t.Fatalf("fourth apply = %s; want no changes", got)
	}
}

// A project without a skills folder must not need /v1/skills to exist,
// and one without agent files must not list agent configs.
func TestPlanAsksNothingForWhatTheProjectLacks(t *testing.T) {
	api, client, root := setup(t, nil)
	asked := 0
	client.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		asked++
		return http.DefaultTransport.RoundTrip(r)
	})}

	if changes := planSkills(t, client, root); changes != nil {
		t.Errorf("skill changes = %+v; want none", changes)
	}
	changes, err := Plan(context.Background(), client, nil, nil)
	if err != nil || changes != nil {
		t.Errorf("agent changes = %+v, %v; want none", changes, err)
	}
	if asked != 0 || len(api.skillRequests) != 0 {
		t.Errorf("%d requests, skills: %v; want none", asked, api.skillRequests)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A skill has only its name to be found by, so a folder takes over a
// skill of its name that was uploaded some other way.
func TestPlanSkillsUpdatesASkillUploadedElsewhere(t *testing.T) {
	api, client, root := setup(t, nil)
	writeSkill(t, root, "audit", nil)
	api.skills = []funky.Skill{
		{ID: "other", Name: "report", Archive: "aa", Version: 7},
		{ID: "by-curl", Name: "audit", Archive: "bb", Version: 3},
	}

	changes := runSkills(t, client, root)
	if got := skillActions(changes); got != "audit:update" || changes[0].Remote.ID != "by-curl" {
		t.Fatalf("apply = %s against %+v; want an update of by-curl", got, changes[0].Remote)
	}
	if got := api.skills[1]; got.Version != 4 || got.Archive != changes[0].Skill.Digest {
		t.Errorf("by-curl = %+v; want v4 holding the folder's files", got)
	}
	if len(api.skills) != 2 || api.skills[0].Version != 7 {
		t.Errorf("skills = %+v; want report untouched and no new skill", api.skills)
	}
}

func TestPlanSkillsRejectsAmbiguousName(t *testing.T) {
	api, client, root := setup(t, nil)
	writeSkill(t, root, "audit", nil)
	api.skills = []funky.Skill{
		{ID: "a", Name: "audit", Archive: "aa", Version: 1},
		{ID: "x", Name: "report", Archive: "xx", Version: 1},
		{ID: "b", Name: "audit", Archive: "bb", Version: 1},
	}
	skills, _ := project.LoadSkills(root, nil)
	_, err := PlanSkills(context.Background(), client, skills)
	if err == nil {
		t.Fatal("want an error")
	}
	for _, want := range []string{filepath.Join(root, "skills", "audit"), `2 skills are named "audit" (a, b)`, "rename this folder"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v; want it to contain %q", err, want)
		}
	}
	if got := api.uploads(); got != "" {
		t.Errorf("uploaded to %q; want nothing sent", got)
	}
}

func TestApplySkillsStopsAtTheFirstFailure(t *testing.T) {
	api, client, root := setup(t, nil)
	writeSkill(t, root, "audit", nil)
	writeSkill(t, root, "pr-summary", nil)
	writeSkill(t, root, "report", nil)
	api.skills = []funky.Skill{{ID: "sk_1", Name: "pr-summary", Archive: "old", Version: 1}}

	changes := planSkills(t, client, root)
	if got := skillActions(changes); got != "audit:create pr-summary:update report:create" {
		t.Fatalf("plan = %s", got)
	}
	api.skills[0].Name = "renamed" // the skill changed under the plan

	results, err := ApplySkills(context.Background(), client, changes)
	var apiErr *funky.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 409 {
		t.Fatalf("err = %v; want the API's 409", err)
	}
	for _, want := range []string{"update skill pr-summary", filepath.Join(root, "skills", "pr-summary")} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v; want it to contain %q", err, want)
		}
	}
	if len(results) != 1 || results[0].Skill.Name != "audit" || results[0].Skill.Version != 1 {
		t.Errorf("results = %+v; want only audit, created", results)
	}
	if got := api.uploads(); got != "/v1/skills /v1/skills/sk_1" {
		t.Errorf("uploaded to %q; want to stop before report", got)
	}
}

func TestPlanSkillsErrorIsReadable(t *testing.T) {
	_, client, root := setup(t, nil)
	writeSkill(t, root, "audit", nil)
	client.Auth = funky.StaticToken("wrong")
	skills, _ := project.LoadSkills(root, nil)
	_, err := PlanSkills(context.Background(), client, skills)
	if err == nil || !strings.Contains(err.Error(), "listing skills") || !strings.Contains(err.Error(), "invalid or missing credential") {
		t.Fatalf("err = %v; want the API's message under \"listing skills\"", err)
	}
}
