package apply

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/funkyhq/cli/internal/project"
)

const DefaultLockFile = "funky-lock.json"

type Origin struct {
	BaseURL        string `json:"base_url"`
	OrganizationID string `json:"organization_id,omitempty"`
	ProjectID      string `json:"project_id,omitempty"`
}

type Resource struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Version int    `json:"version,omitempty"`
	Hash    string `json:"hash"`
}

// Lock records bindings, never prompts, credentials or config bodies.
type Lock struct {
	Version   int                 `json:"version"`
	Origin    Origin              `json:"origin"`
	Resources map[string]Resource `json:"resources"`

	path            string
	original        []byte
	projectVerified bool
}

func ReadLock(path string) (*Lock, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("--lock-file must be a file path")
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: lockfile must be a regular file", path)
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &Lock{Version: 1, Resources: map[string]Resource{}, path: path}, nil
	}
	if err != nil {
		return nil, err
	}
	l := &Lock{path: path, original: raw}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(l); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if !json.Valid(raw) || l.Version != 1 || l.Resources == nil || l.Origin.BaseURL == "" {
		return nil, fmt.Errorf("%s: invalid or unsupported lockfile", path)
	}
	ids := map[string]string{}
	for file, r := range l.Resources {
		if !r.valid(file) {
			return nil, fmt.Errorf("%s: invalid resource for %q", path, file)
		}
		if other, dup := ids[r.ID]; dup {
			return nil, fmt.Errorf("%s: %s and %s both manage %s", path, file, other, r.ID)
		}
		ids[r.ID] = file
	}
	return l, nil
}

// Bind checks the destination after the files have been validated locally.
func (l *Lock) Bind(origin Origin) error {
	if l.original == nil {
		l.Origin = origin
	}
	if l.Origin.BaseURL != origin.BaseURL || different(l.Origin.ProjectID, origin.ProjectID) || different(l.Origin.OrganizationID, origin.OrganizationID) {
		return fmt.Errorf("%s belongs to a different API, organization or project; select the original project or use --lock-file", l.path)
	}
	l.projectVerified = origin.ProjectID != "" && origin.ProjectID == l.Origin.ProjectID
	return nil
}

func (l *Lock) LoadFiles(root string, args []string, additions ...project.Candidate) (project.Files, error) {
	tracked := make(map[string]string, len(l.Resources))
	for key, resource := range l.Resources {
		tracked[strings.TrimPrefix(key, "./")] = resource.Kind
	}
	for _, candidate := range additions {
		tracked[candidate.Path] = candidate.Kind
	}
	files, err := project.Load(root, args, tracked)
	for _, file := range files.Missing {
		if _, ok := l.Resources["./"+file]; !ok {
			return project.Files{}, fmt.Errorf("%s disappeared during discovery; run apply again", file)
		}
	}
	return files, err
}

func (r Resource) valid(file string) bool {
	hash, err := hex.DecodeString(r.Hash)
	if err != nil || len(hash) != sha256.Size || !strings.HasPrefix(file, "./") ||
		!project.ValidPath(file[2:]) || strings.ContainsAny(r.ID, "/\\") {
		return false
	}
	switch r.Kind {
	case "agent":
		return (path.Ext(file) == ".yaml" || path.Ext(file) == ".yml") &&
			strings.HasPrefix(r.ID, "agent_") && r.Version > 0
	case "skill":
		// Pre-versioning lockfiles omit the version. Cloud migrated those IDs to v1.
		return project.ValidSkillName(path.Base(file)) && strings.HasPrefix(r.ID, "skill_") && r.Version >= 0
	}
	return false
}

func different(a, b string) bool { return a != "" && b != "" && a != b }

// Begin serializes local writers, including the first apply, and catches a
// lockfile change while the user was reviewing the plan.
func (l *Lock) Begin() (func(), error) {
	guard := l.path + ".writing"
	if err := os.Mkdir(guard, 0700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("cannot lock %s: %w. If no other apply is running, remove the empty directory %q and retry", l.path, err, guard)
		}
		return nil, fmt.Errorf("cannot lock %s: %w", l.path, err)
	}
	release := func() { _ = os.Remove(guard) }
	raw, err := os.ReadFile(l.path)
	if (err != nil && !errors.Is(err, os.ErrNotExist)) || !bytes.Equal(raw, l.original) || (err == nil && l.original == nil) {
		release()
		return nil, fmt.Errorf("%s changed or became unreadable while planning; run apply again", l.path)
	}
	return release, nil
}

// Record each successful write immediately. A later failure must not turn an
// already created agent into another create on retry.
func (l *Lock) save() error {
	raw, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(l.path), ".funky-lock-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), l.path)
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
