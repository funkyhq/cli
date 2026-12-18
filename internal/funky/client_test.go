package funky

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// request is what the server saw of one call.
type request struct {
	Method, Path, Query string
	Auth, ContentType   string
	Body                []byte
}

// serve starts an API whose answers are handler's, and records each
// request it gets.
func serve(t *testing.T, handler func(r request) (status int, body string)) (*Client, *[]request) {
	t.Helper()
	var seen []request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req := request{
			Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.RawQuery,
			Auth: r.Header.Get("Authorization"), ContentType: r.Header.Get("Content-Type"),
			Body: body,
		}
		seen = append(seen, req)
		status, answer := handler(req)
		w.WriteHeader(status)
		fmt.Fprint(w, answer)
	}))
	t.Cleanup(srv.Close)
	return NewClient(srv.URL+"/", StaticToken("test-key")), &seen
}

// Not text, and not valid JSON or UTF-8: an upload must arrive as it was sent.
var archive = []byte{0x1f, 0x8b, 0x08, 0x00, 0xff, 0xfe, '"', '\n', 0x00}

const reportV1 = `{"id":"sk-1","version":1,"name":"report","sha256":"abc123"}`

func TestCreateSkillUploadsTheArchiveAsTheBody(t *testing.T) {
	client, seen := serve(t, func(request) (int, string) { return 201, reportV1 })

	skill, err := client.CreateSkill(context.Background(), archive)
	if err != nil {
		t.Fatal(err)
	}
	want := Skill{ID: "sk-1", Version: 1, Name: "report", SHA256: "abc123"}
	if *skill != want {
		t.Errorf("skill = %+v; want %+v", *skill, want)
	}
	got := (*seen)[0]
	if got.Method != "POST" || got.Path != "/v1/skills" {
		t.Errorf("request = %s %s; want POST /v1/skills", got.Method, got.Path)
	}
	if !bytes.Equal(got.Body, archive) {
		t.Errorf("body = %v; want the archive's bytes, %v", got.Body, archive)
	}
	if got.ContentType != "application/zip" || got.Auth != "Bearer test-key" {
		t.Errorf("Content-Type = %q, Authorization = %q", got.ContentType, got.Auth)
	}
}

func TestSkillRevisions(t *testing.T) {
	client, seen := serve(t, func(r request) (int, string) {
		switch {
		case r.Method == "PUT" && r.Path == "/v1/skills/sk-1" && r.Query == "expected_version=1":
			if !bytes.Equal(r.Body, archive) || r.ContentType != "application/zip" {
				t.Error("revision must send the ZIP as the request body")
			}
			return 200, `{"id":"sk-1","version":2,"name":"report"}`
		case r.Method == "GET" && r.Path == "/v1/skills/sk-1/versions/1":
			return 200, reportV1
		}
		return 404, ""
	})
	s, err := client.UpdateSkill(t.Context(), "sk-1", archive, 1)
	if err != nil || s.ID != "sk-1" || s.Version != 2 {
		t.Fatal(s, err)
	}
	s, err = client.GetSkillVersion(t.Context(), "sk-1", 1)
	if err != nil || s.Version != 1 || len(*seen) != 2 {
		t.Fatal(s, err)
	}
}

func TestListSkills(t *testing.T) {
	client, seen := serve(t, func(r request) (int, string) {
		if r.Method != "GET" || r.Path != "/v1/skills" || r.Query != "" {
			return 404, ""
		}
		return 200, `{"data":[` + reportV1 + `]}`
	})
	list, err := client.ListSkills(t.Context())
	if err != nil || len(list) != 1 || list[0].SHA256 != "abc123" || len(*seen) != 1 {
		t.Fatal(list, err)
	}
}

func TestSkillErrorsAreTheAPIs(t *testing.T) {
	cases := map[string]struct {
		status int
		answer string
		want   APIError
	}{
		"another name than the skill has": {
			status: 409,
			answer: `{"type":"error","error":{"type":"conflict_error","message":"skill sk-1 is named report, and this archive's SKILL.md says audit"},"request_id":"req-1"}`,
			want: APIError{Status: 409, Type: "conflict_error", RequestID: "req-1",
				Message: "skill sk-1 is named report, and this archive's SKILL.md says audit"},
		},
		"no skill storage": {
			status: 404,
			answer: `{"type":"error","error":{"type":"not_found_error","message":"no skill storage configured: set FUNKY_SKILLS_DIR"}}`,
			want:   APIError{Status: 404, Type: "not_found_error", Message: "no skill storage configured: set FUNKY_SKILLS_DIR"},
		},
		"an answer that is not the API's": {
			status: 413,
			answer: "request entity too large\n",
			want:   APIError{Status: 413, Message: "request entity too large"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			client, _ := serve(t, func(request) (int, string) { return tc.status, tc.answer })
			calls := map[string]func() error{
				"CreateSkill": func() error { _, err := client.CreateSkill(context.Background(), archive); return err },
				"ListSkills":  func() error { _, err := client.ListSkills(context.Background()); return err },
			}
			for call, do := range calls {
				var apiErr *APIError
				if err := do(); !errors.As(err, &apiErr) || *apiErr != tc.want {
					t.Errorf("%s: err = %v; want %+v", call, err, tc.want)
				}
			}
		})
	}
}

// The raw upload shares its request path with the JSON calls, which
// must go on sending JSON.
func TestAgentConfigCallsStillSendJSON(t *testing.T) {
	client, seen := serve(t, func(request) (int, string) { return 200, `{"id":"ac-1","version":2}` })

	cfg, err := client.UpdateAgentConfig(context.Background(), "ac-1", AgentSpec{SystemPrompt: new("hi")}, 1)
	if err != nil || cfg.ID != "ac-1" || cfg.Version != 2 {
		t.Fatalf("config = %+v, %v", cfg, err)
	}
	got := (*seen)[0]
	var body map[string]any
	if err := json.Unmarshal(got.Body, &body); err != nil || body["system_prompt"] != "hi" || body["expected_version"] != float64(1) {
		t.Errorf("body = %s; want the JSON of the request", got.Body)
	}
	if got.Method != "PUT" || got.Path != "/v1/agent-configs/ac-1" || got.ContentType != "application/json" {
		t.Errorf("Content-Type = %q; want application/json", got.ContentType)
	}
}
