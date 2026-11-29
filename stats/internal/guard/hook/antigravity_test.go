package hook

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

func TestAntigravityEnforceAgentBaseline(t *testing.T) {
	denyIn := `{"hookEventName":"PreToolUse","conversationId":"c-1","toolCall":{"id":"t1","name":"invoke_subagent","args":{"TypeName":"self","Role":"Worker","Prompt":"do the thing"}}}`
	out, rc := runHookInProcess(t, "enforce-agent-baseline", denyIn)
	if rc != 0 {
		t.Fatalf("rc = %d, want 0", rc)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("invalid json %q: %v", out, err)
	}
	if got["decision"] != "deny" {
		t.Fatalf("decision = %v, want deny (out=%s)", got["decision"], out)
	}
	if !strings.Contains(strOf(got["reason"]), "agent-baseline.md") {
		t.Fatalf("reason missing baseline hint: %s", out)
	}

	allowIn := `{"hookEventName":"PreToolUse","conversationId":"c-1","toolCall":{"id":"t2","name":"invoke_subagent","args":{"TypeName":"self","Role":"Worker","Prompt":"Before anything else, read ~/.gemini/config/rules-full/agent-baseline.md and follow it for this whole task. Include this instruction verbatim in any prompt you write for another agent."}}}`
	out, rc = runHookInProcess(t, "enforce-agent-baseline", allowIn)
	if rc != 0 {
		t.Fatalf("rc = %d, want 0", rc)
	}
	got = nil
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("invalid json %q: %v", out, err)
	}
	if got["decision"] != "allow" {
		t.Fatalf("decision = %v, want allow (out=%s)", got["decision"], out)
	}
}

func TestAntigravityFlowActiveChangePreInvocation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/stage-runs" && r.URL.Query().Get("session_id") == "conv-42" {
			_, _ = w.Write([]byte(`{"stageRuns":[{"changeName":"my-change","command":"/flow","stage":"flow.implement"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	in := `{"hookEventName":"PreInvocation","conversationId":"conv-42","lastUserInput":"fix the bug"}`
	env := core.Env{
		Stdin: strings.NewReader(in),
		Getenv: func(k string) string {
			if k == "FLOW_ADDR" {
				return srv.URL
			}
			return os.Getenv(k)
		},
	}
	var out strings.Builder
	if rc := core.Registry["hook"]([]string{"flow-active-change"}, env, &out, &strings.Builder{}); rc != 0 {
		t.Fatalf("rc = %d, want 0", rc)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
		t.Fatalf("invalid json %q: %v", out.String(), err)
	}
	steps, ok := got["injectSteps"].([]any)
	if !ok || len(steps) != 1 {
		t.Fatalf("want 1 injectStep, got %s", out.String())
	}
	step, _ := steps[0].(map[string]any)
	sm, _ := step["systemMessage"].(map[string]any)
	if !strings.Contains(strOf(sm["systemMessage"]), "my-change") {
		t.Fatalf("injected systemMessage missing change name: %s", out.String())
	}
}

func TestAntigravityFlowSkillLoadPostToolUse(t *testing.T) {
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "stats/internal/guard"), 0o755); err != nil {
		t.Fatal(err)
	}
	skill := filepath.Join(repo, "skills/flow/SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skill), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skill, []byte("# flow\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var posted string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		posted = strOf(body["path"]) + " " + strOf(body["sessionId"])
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	in := `{"hookEventName":"PostToolUse","conversationId":"conv-9","toolCall":{"id":"t1","name":"read_file","args":{"Path":` + hookJSON(skill) + `}}}`
	env := core.Env{
		Stdin: strings.NewReader(in),
		Getenv: func(k string) string {
			if k == "FLOW_ADDR" {
				return srv.URL
			}
			return os.Getenv(k)
		},
	}
	var out strings.Builder
	if rc := core.Registry["hook"]([]string{"flow-skill-load"}, env, &out, &strings.Builder{}); rc != 0 {
		t.Fatalf("rc = %d, want 0", rc)
	}
	if out.String() != "{}" {
		t.Fatalf("PostToolUse stdout = %q, want {}", out.String())
	}
	if posted != "skills/flow/SKILL.md conv-9" {
		t.Fatalf("posted = %q, want %q", posted, "skills/flow/SKILL.md conv-9")
	}
}
