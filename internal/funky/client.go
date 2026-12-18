// Package funky is a minimal client for the Funky API's /v1 surface.
package funky

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// AgentSpec contains the fields managed by apply. A replacement must
// include empty lists and explicit nulls to clear previously set values.
type AgentSpec struct {
	Name          string         `json:"name" yaml:"name"`
	Harness       string         `json:"harness" yaml:"harness"`
	Model         string         `json:"model" yaml:"model"`
	BYOKProvider  *string        `json:"byok_provider" yaml:"byok_provider"`
	SystemPrompt  *string        `json:"system_prompt" yaml:"system_prompt"`
	Network       Network        `json:"network" yaml:"network"`
	Packages      Packages       `json:"packages" yaml:"packages"`
	SkillIDs      []string       `json:"skill_ids" yaml:"skill_ids"`
	SkillVersions map[string]int `json:"skill_versions,omitempty" yaml:"skill_versions"`
	VaultIDs      []string       `json:"vault_ids,omitzero" yaml:"vault_ids"`
}

type Packages struct {
	Pip []string `json:"pip" yaml:"pip"`
	NPM []string `json:"npm" yaml:"npm"`
}

type Network struct {
	Type string `json:"type" yaml:"type"`
	// Required for limited networks, forbidden for unrestricted ones.
	AllowedHosts *[]string `json:"allowed_hosts,omitempty" yaml:"allowed_hosts"`
}

type AgentConfig struct {
	AgentSpec
	ID         string `json:"id"`
	Version    int    `json:"version"`
	ArchivedAt string `json:"archived_at"`
}

type Harness struct {
	ID            string         `json:"id"`
	Connected     bool           `json:"connected"`
	BYOKProviders []string       `json:"byok_providers"`
	Models        []HarnessModel `json:"models"`
}

type HarnessModel struct {
	ID string `json:"id"`
}

// A skill ID is stable across revisions. Cloud hashes the normalized ZIP.
type Skill struct {
	ID        string `json:"id"`
	Version   int    `json:"version"`
	Name      string `json:"name"`
	SHA256    string `json:"sha256"`
	FileCount int    `json:"file_count"`
	SizeBytes int    `json:"size_bytes"`
}

// APIError is the API's error envelope.
type APIError struct {
	Status    int
	Type      string
	Code      string
	Param     string
	Message   string
	RequestID string
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("funky: %s (HTTP %d): %s", e.Code, e.Status, e.Message)
	}
	if e.Type == "" {
		return fmt.Sprintf("funky: HTTP %d: %s", e.Status, e.Message)
	}
	return fmt.Sprintf("funky: %s (HTTP %d): %s", e.Type, e.Status, e.Message)
}

// TokenSource supplies the bearer token for each request.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// StaticToken is a token that never changes, like an API key.
type StaticToken string

func (t StaticToken) Token(context.Context) (string, error) { return string(t), nil }

type Client struct {
	BaseURL string
	Auth    TokenSource
	HTTP    *http.Client
}

func NewClient(baseURL string, auth TokenSource) *Client {
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), Auth: auth, HTTP: http.DefaultClient}
}

func list[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	var page struct {
		Data []T `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, path, nil, &page); err != nil {
		return nil, err
	}
	if page.Data == nil {
		return nil, fmt.Errorf("funky: missing data in %s response", path)
	}
	return page.Data, nil
}

func (c *Client) ListHarnesses(ctx context.Context) ([]Harness, error) {
	return list[Harness](ctx, c, "/v1/harnesses")
}

func (c *Client) ListAgentConfigs(ctx context.Context) ([]AgentConfig, error) {
	return list[AgentConfig](ctx, c, "/v1/agent-configs?include_archived=true")
}

func (c *Client) CreateAgentConfig(ctx context.Context, spec AgentSpec) (*AgentConfig, error) {
	var out AgentConfig
	if err := c.do(ctx, http.MethodPost, "/v1/agent-configs", spec, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) UpdateAgentConfig(ctx context.Context, id string, spec AgentSpec, version int) (*AgentConfig, error) {
	var out AgentConfig
	body := struct {
		AgentSpec
		ExpectedVersion int `json:"expected_version"`
	}{spec, version}
	if err := c.do(ctx, http.MethodPut, "/v1/agent-configs/"+url.PathEscape(id), body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) ArchiveAgentConfig(ctx context.Context, id string) error {
	var out AgentConfig
	if err := c.do(ctx, http.MethodPost, "/v1/agent-configs/"+url.PathEscape(id)+"/archive", nil, &out); err != nil {
		return err
	}
	if out.ID != id || out.ArchivedAt == "" {
		return fmt.Errorf("Cloud did not confirm archival of %s", id)
	}
	return nil
}

func (c *Client) ListSkills(ctx context.Context) ([]Skill, error) {
	return list[Skill](ctx, c, "/v1/skills")
}

func (c *Client) CreateSkill(ctx context.Context, archive []byte) (*Skill, error) {
	var out Skill
	if err := c.send(ctx, http.MethodPost, "/v1/skills", "application/zip", archive, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) UpdateSkill(ctx context.Context, id string, archive []byte, version int) (*Skill, error) {
	var out Skill
	path := fmt.Sprintf("/v1/skills/%s?expected_version=%d", url.PathEscape(id), version)
	if err := c.send(ctx, http.MethodPut, path, "application/zip", archive, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GetSkillVersion(ctx context.Context, id string, version int) (*Skill, error) {
	var out Skill
	path := fmt.Sprintf("/v1/skills/%s/versions/%d", url.PathEscape(id), version)
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteSkill(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/v1/skills/"+url.PathEscape(id), nil, nil)
}

// do sends body as JSON, or no body when it is nil.
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	if body == nil {
		return c.send(ctx, method, path, "", nil, out)
	}
	buf, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return c.send(ctx, method, path, "application/json", buf, out)
}

// send makes one request, with body sent as it is when contentType is
// set, and decodes a JSON answer into out.
func (c *Client) send(ctx context.Context, method, path, contentType string, body []byte, out any) error {
	var reader io.Reader
	if contentType != "" {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reader)
	if err != nil {
		return err
	}
	token, err := c.Auth.Token(ctx)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return ParseError(resp.StatusCode, raw)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("funky api: decoding %s %s: %w", method, path, err)
	}
	return nil
}

// ParseError reads the error envelope Funky's services share.
func ParseError(status int, raw []byte) error {
	var env struct {
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Param   string `json:"param"`
			Message string `json:"message"`
		} `json:"error"`
		RequestID string `json:"request_id"`
	}
	if json.Unmarshal(raw, &env) == nil && env.Error.Message != "" {
		return &APIError{Status: status, Type: env.Error.Type, Code: env.Error.Code, Param: env.Error.Param, Message: env.Error.Message, RequestID: env.RequestID}
	}
	msg := strings.TrimSpace(string(raw))
	if msg == "" {
		msg = http.StatusText(status)
	}
	return &APIError{Status: status, Message: msg}
}
