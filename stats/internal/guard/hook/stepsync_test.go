package hook

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

func TestStepsSync_EmitsAdditionalContext(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/stage-runs":
			if gotSort := r.URL.Query().Get("sort"); gotSort != "-started_at" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"stageRuns": []map[string]any{
					{"projectKey": "agents", "changeName": "kan-1", "stage": "flow.implement"},
				},
			})
		case r.URL.Path == "/api/v1/changes/agents/kan-1/steps":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"steps": []map[string]any{
					{"id": "plan", "title": "Plan & plan-check", "status": "done"},
					{"id": "implement", "title": "Implement tasks (2/4)", "status": "in_progress"},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	env := core.Env{
		Getenv: func(k string) string {
			if k == "FLOW_RECORDS_ADDR" {
				return srv.URL
			}
			if k == "FLOW_ADDR" {
				return "http://127.0.0.1:1" // unreachable if mistakenly used
			}
			return ""
		},
		LookupEnv: func(k string) (string, bool) {
			if k == "FLOW_RECORDS_ADDR" {
				return srv.URL, true
			}
			return "", false
		},
	}

	var out bytes.Buffer
	stepsSync(env, map[string]any{
		"session_id": "sess-1",
		"tool_name":  "Bash",
		"tool_input": map[string]any{"command": "flow tasks tick kan-1 2"},
	}, &out, &bytes.Buffer{})

	var decoded struct {
		HSO struct {
			Event string `json:"hookEventName"`
			Ctx   string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out.Bytes(), &decoded); err != nil {
		t.Fatalf("decode %q: %v", out.String(), err)
	}
	if decoded.HSO.Event != "PostToolUse" {
		t.Fatalf("event = %q, want PostToolUse", decoded.HSO.Event)
	}
	if !strings.Contains(decoded.HSO.Ctx, "[in_progress] Implement tasks (2/4)") {
		t.Fatalf("unexpected context: %q", decoded.HSO.Ctx)
	}

	// Subagent calls (agent_id set) produce no output.
	out.Reset()
	stepsSync(env, map[string]any{
		"session_id": "sess-1",
		"agent_id":   "sub-1",
		"tool_name":  "Bash",
		"tool_input": map[string]any{"command": "flow record finding -change kan-1"},
	}, &out, &bytes.Buffer{})
	if out.Len() != 0 {
		t.Fatalf("expected empty output for subagent call, got %q", out.String())
	}

	// flow interactive land matches.
	out.Reset()
	stepsSync(env, map[string]any{
		"session_id": "sess-1",
		"tool_name":  "Bash",
		"tool_input": map[string]any{"command": "cd /tmp && flow interactive land -change kan-1 -n 1"},
	}, &out, &bytes.Buffer{})
	if out.Len() == 0 {
		t.Fatalf("expected output for flow interactive land")
	}

	// Non-flow bash commands and commit messages mentioning flow produce no output.
	for _, nonCmd := range []string{"git status", `git commit -m "fix: flow stage handling"`} {
		out.Reset()
		stepsSync(env, map[string]any{
			"session_id": "sess-1",
			"tool_name":  "Bash",
			"tool_input": map[string]any{"command": nonCmd},
		}, &out, &bytes.Buffer{})
		if out.Len() != 0 {
			t.Fatalf("expected empty output for %q, got %q", nonCmd, out.String())
		}
	}
}
