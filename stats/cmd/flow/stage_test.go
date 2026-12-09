package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/tweety53/agents/stats/internal/smoke"
)

// --- stage begin: records identity and instant ---

// TestStageBeginRecordsIdentityAndInstant pins that `stage begin` sends
// the store exactly the identity a real begin mark needs: project (derived
// from the git repo, not typed by the caller), change name, command,
// stage, harness and session id -- and that a documented stage key is
// accepted, never rejected as a usage error.
// smoke: core — flow stage begin records the stage's identity and instant
func TestStageBeginRecordsIdentityAndInstant(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var gotBody []byte
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		var err error
		gotBody, err = readAll(r)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		if r.URL.Path != "/api/v1/stages/begin" {
			t.Errorf("request path = %s, want /api/v1/stages/begin", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"stageRunId":42,"attempt":1}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{
			"stage", "begin",
			"-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", "/flow", "-stage", "flow.implement",
			"-harness", "claude-code", "-session", "sess-123",
			"-session-token", "mf-session-token-identity-abc-20261024T000000Z",
			"kan-16",
		},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty on a clean success", stderr.String())
	}

	var got map[string]any
	if err := json.Unmarshal(gotBody, &got); err != nil {
		t.Fatalf("decode request body sent to store: %v\nbody: %s", err, gotBody)
	}
	if got["changeName"] != "kan-16" {
		t.Errorf("changeName = %v, want kan-16", got["changeName"])
	}
	if got["command"] != "/flow" {
		t.Errorf("command = %v, want /flow", got["command"])
	}
	if got["stage"] != "flow.implement" {
		t.Errorf("stage = %v, want %q", got["stage"], "flow.implement")
	}
	if got["harness"] != "claude-code" {
		t.Errorf("harness = %v, want claude-code", got["harness"])
	}
	if got["sessionId"] != "sess-123" {
		t.Errorf("sessionId = %v, want sess-123", got["sessionId"])
	}
	if got["sessionToken"] != "mf-session-token-identity-abc-20261024T000000Z" {
		t.Errorf("sessionToken = %v, want mf-session-token-identity-abc-20261024T000000Z", got["sessionToken"])
	}
	if got["projectKey"] == nil || got["projectKey"] == "" {
		t.Errorf("projectKey was not sent: %s", gotBody)
	}
	if got["startedAt"] == nil || got["startedAt"] == "" {
		t.Errorf("startedAt was not sent: %s", gotBody)
	}
}

// TestStageBeginDefaultsHarnessWhenUnset pins that a begin mark with no
// -harness flag and no FLOW_HARNESS still carries a non-empty harness --
// stage_runs.harness is NOT NULL, so an empty value would be rejected by
// the store rather than merely "missing".
func TestStageBeginDefaultsHarnessWhenUnset(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	env["FLOW_HARNESS"] = ""

	var gotBody []byte
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		var err error
		gotBody, err = readAll(r)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"stageRunId":1,"attempt":1}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"stage", "begin", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", "/flow", "-stage", "flow.implement", "-session-token", "mf-session-token-default-harness-20261024T000000Z", "kan-16"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}

	var got map[string]any
	if err := json.Unmarshal(gotBody, &got); err != nil {
		t.Fatalf("decode request body: %v", err)
	}
	if got["harness"] == nil || got["harness"] == "" {
		t.Errorf("harness = %v, want a non-empty default", got["harness"])
	}
}

// --- stage begin/end: an undocumented stage key is rejected before the
// network is ever touched ---

// TestStageBeginRejectsUndocumentedStageWithoutContactingStore is the
// CLI-level half of task 8's rejection requirement (internal/stages/
// names_test.go pins Validate itself): a stage key absent from README's
// Level 1 table must be refused as a usage error, and the store must
// never be contacted for it -- if it were, the fallback would swallow the
// caller's own mistake as if it were a store outage.
func TestStageBeginRejectsUndocumentedStageWithoutContactingStore(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	contacted := false
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		contacted = true
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"stage", "begin", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", "/flow", "-stage", "a stage nobody documented", "-session-token", "mf-session-token-undocumented-stage-20261024T000000Z", "kan-16"},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 2 {
		t.Fatalf("exit code = %d, want 2 (an undocumented stage is a usage error); stderr:\n%s", code, stderr.String())
	}
	if contacted {
		t.Error("the store was contacted for an undocumented stage key -- it must be rejected before any network call")
	}
	if stderr.Len() == 0 {
		t.Error("stderr is empty, want an error naming the documented alternatives")
	}
}

// --- stage begin: a sessionToken that cannot identify anything is rejected ---

// TestStageBeginRejectsShellSubstitutionSessionToken pins design.md's "the sessionToken
// is a literal, never a shell substitution": each of the three shapes the
// task names -- "$(", a backtick, and "$" followed by a name -- is
// rejected with its own case, the store is never contacted, and the error
// says why rather than just "invalid" (design.md: "a reader who does not
// know that will reintroduce the defect").
func TestStageBeginRejectsShellSubstitutionSessionToken(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		sessionToken string
		wantMessage  string
	}{
		{"command substitution", "mf-$(date +%s)-$$", "command substitution"},
		{"backtick", "mf-`date +%s`", "backtick"},
		{"shell variable", "mf-$SESSION_ID", "shell variable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := gitRepo(t)
			env := newTestEnv(t)

			contacted := false
			srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
				contacted = true
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{}`))
			}))
			defer srv.Close()

			var stdout, stderr bytes.Buffer
			code := run(context.Background(),
				[]string{"stage", "begin", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
					"-command", "/flow", "-stage", "flow.implement", "-session-token", tc.sessionToken, "kan-16"},
				env.get, strings.NewReader(""), &stdout, &stderr)

			if code != 2 {
				t.Fatalf("exit code = %d, want 2 (a shell-substitution sessionToken is a usage error); stderr:\n%s", code, stderr.String())
			}
			if contacted {
				t.Error("the store was contacted with a shell-substitution sessionToken -- it must be rejected before any network call")
			}
			if !strings.Contains(stderr.String(), tc.wantMessage) {
				t.Errorf("stderr = %q, want it to explain why (%q)", stderr.String(), tc.wantMessage)
			}
		})
	}
}

// TestStageBeginAcceptsLiteralSessionToken pins the positive case alongside the
// three rejections above: a literal sessionToken with no shell metacharacters at
// all is accepted and sent to the store unchanged -- covered in detail by
// TestStageBeginRecordsIdentityAndInstant's own "sessionToken" assertion; this
// pins specifically that a sessionToken merely containing "$" on its own (no
// "$(" and no following name character) is not mistaken for a
// substitution.
func TestStageBeginAcceptsLiteralSessionToken(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var gotBody []byte
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		var err error
		gotBody, err = readAll(r)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"stageRunId":1,"attempt":1}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"stage", "begin", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", "/flow", "-stage", "flow.implement", "-session-token", "mf-20260814-abc123-20261024T000000Z", "kan-16"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}

	var got map[string]any
	if err := json.Unmarshal(gotBody, &got); err != nil {
		t.Fatalf("decode request body: %v", err)
	}
	if got["sessionToken"] != "mf-20260814-abc123-20261024T000000Z" {
		t.Errorf("sessionToken = %v, want mf-20260814-abc123-20261024T000000Z", got["sessionToken"])
	}
}

// TestStageBeginCannotDetectShellExpandedSessionToken documents tasks.md
// task 1b's finding rather than a fix: a sessionToken written
// `-session-token $T` at the call site is expanded by the calling shell
// before this program's argv is ever populated, so what this test sends is
// exactly what the real CLI receives from that invocation -- an ordinary
// literal indistinguishable from one the caller typed by hand. The mark is
// accepted and sent to the store; the transcript for the real invocation
// would still record the unexpanded "$T" and never contain this literal,
// so the mark silently binds nothing. No check at this layer can tell
// these two cases apart (validateSessionToken's own doc comment explains
// why); the actual defence is downstream, in
// internal/harvest.Watcher.resolveSessionTokens's bounded give-up and
// warning when a token never matches any transcript. This test exists so a
// future change cannot "fix" this by asserting a rejection here without
// first reading why one was ruled out.
func TestStageBeginCannotDetectShellExpandedSessionToken(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	// The value a shell would leave behind after expanding an unquoted or
	// double-quoted $T -- ordinary characters, no "$", no backtick: this is
	// what -session-token $T actually delivers to argv, not the literal
	// text "$T" a caller reading the call site would assume was recorded.
	const expandedValue = "mf-20260815-142233-9f3c1a-20261024T000000Z"

	var gotBody []byte
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		var err error
		gotBody, err = readAll(r)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"stageRunId":1,"attempt":1}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"stage", "begin", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", "/flow", "-stage", "flow.implement", "-session-token", expandedValue, "kan-16"},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0 -- this shape is, and must remain, indistinguishable "+
			"from a hand-typed literal at this layer; stderr:\n%s", code, stderr.String())
	}

	var got map[string]any
	if err := json.Unmarshal(gotBody, &got); err != nil {
		t.Fatalf("decode request body: %v", err)
	}
	if got["sessionToken"] != expandedValue {
		t.Errorf("sessionToken = %v, want %v", got["sessionToken"], expandedValue)
	}
}

// TestStageBeginDefaultsSessionFromClaudeCodeEnv pins design.md's env bind:
// when -session is not given, a begin mark picks up CLAUDE_CODE_SESSION_ID
// so the row is born with session_id set and the harvester's transcript
// search never has to run for it.
func TestStageBeginDefaultsSessionFromClaudeCodeEnv(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	env["CLAUDE_CODE_SESSION_ID"] = "6af6b60e-72da-4615-8e3f-75d37bdf8f9d"

	var gotBody []byte
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		var err error
		gotBody, err = readAll(r)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"stageRunId":1,"attempt":1}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"stage", "begin", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", "/flow", "-stage", "flow.implement", "-session-token", "mf-session-token-env-bind-20261024T000000Z", "kan-16"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}

	var got map[string]any
	if err := json.Unmarshal(gotBody, &got); err != nil {
		t.Fatalf("decode request body: %v", err)
	}
	if got["sessionId"] != "6af6b60e-72da-4615-8e3f-75d37bdf8f9d" {
		t.Errorf("sessionId = %v, want the CLAUDE_CODE_SESSION_ID value", got["sessionId"])
	}
	if got["sessionToken"] != "mf-session-token-env-bind-20261024T000000Z" {
		t.Errorf("sessionToken = %v, want mf-session-token-env-bind-20261024T000000Z", got["sessionToken"])
	}
}

// TestStageBeginSessionFlagWinsOverClaudeCodeEnv pins the precedence design.md
// states: -session, when given, wins over CLAUDE_CODE_SESSION_ID.
func TestStageBeginSessionFlagWinsOverClaudeCodeEnv(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	env["CLAUDE_CODE_SESSION_ID"] = "6af6b60e-72da-4615-8e3f-75d37bdf8f9d"

	var gotBody []byte
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		var err error
		gotBody, err = readAll(r)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"stageRunId":1,"attempt":1}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"stage", "begin", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", "/flow", "-stage", "flow.implement", "-session", "sess-flag",
			"-session-token", "mf-session-token-flag-wins-20261024T000000Z", "kan-16"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}

	var got map[string]any
	if err := json.Unmarshal(gotBody, &got); err != nil {
		t.Fatalf("decode request body: %v", err)
	}
	if got["sessionId"] != "sess-flag" {
		t.Errorf("sessionId = %v, want sess-flag (the flag must win over the env var)", got["sessionId"])
	}
	if got["sessionToken"] != "mf-session-token-flag-wins-20261024T000000Z" {
		t.Errorf("sessionToken = %v, want mf-session-token-flag-wins-20261024T000000Z", got["sessionToken"])
	}
}

// TestStageBeginOmitsSessionWhenEnvUnset pins that when -session is not given and
// CLAUDE_CODE_SESSION_ID is not set, the begin mark omits
// sessionId entirely rather than sending it as an empty string (a mutation slot
// finding: a mark born with session_id = "" would skip the harvester's transcript
// search the same way a real session id does, but attribute nothing).
func TestStageBeginOmitsSessionWhenEnvUnset(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	env["CLAUDE_CODE_SESSION_ID"] = ""

	var gotBody []byte
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		var err error
		gotBody, err = readAll(r)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"stageRunId":1,"attempt":1}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"stage", "begin", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", "/flow", "-stage", "flow.implement", "-session-token", "mf-session-token-no-env-20261024T000000Z", "kan-16"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}

	var got map[string]any
	if err := json.Unmarshal(gotBody, &got); err != nil {
		t.Fatalf("decode request body: %v", err)
	}
	if _, ok := got["sessionId"]; ok {
		t.Errorf("sessionId = %v, want the field absent (not empty-string)", got["sessionId"])
	}
}

// --- stage end: records outcome and metrics ---

// TestStageEndRecordsOutcomeAndMetrics pins that `stage end` sends the
// store the outcome and the metrics its own flags describe, deep enough to
// round-trip through -findings' own JSON.
// smoke: core — flow stage end records the outcome and the metrics
func TestStageEndRecordsOutcomeAndMetrics(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var gotBody []byte
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/records/") {
			// The /flow flow.implement open-task-row gate's read: no rows.
			_, _ = w.Write([]byte(`{"change":"kan-16","dispatches":[]}`))
			return
		}
		var err error
		gotBody, err = readAll(r)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		if r.URL.Path != "/api/v1/stages/end" {
			t.Errorf("request path = %s, want /api/v1/stages/end", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"stageRunId":42,"attempt":2}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{
			"stage", "end",
			"-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", "/flow", "-stage", "flow.implement",
			"-outcome", "completed",
			"-fix-rounds", "2", "-panel-rounds", "1",
			"-findings", `{"critical":0,"major":1}`,
			"-reason", "the Findings KPI wraps",
			"kan-16",
		},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty on a clean success", stderr.String())
	}

	var got map[string]any
	if err := json.Unmarshal(gotBody, &got); err != nil {
		t.Fatalf("decode request body sent to store: %v\nbody: %s", err, gotBody)
	}
	if got["outcome"] != "completed" {
		t.Errorf("outcome = %v, want completed", got["outcome"])
	}
	metrics, ok := got["metrics"].(map[string]any)
	if !ok {
		t.Fatalf("metrics = %v, want an object", got["metrics"])
	}
	if metrics["fix_rounds"] != float64(2) {
		t.Errorf("metrics.fix_rounds = %v, want 2", metrics["fix_rounds"])
	}
	if metrics["reason"] != "the Findings KPI wraps" {
		t.Errorf("metrics.reason = %v, want the -reason text", metrics["reason"])
	}
	if metrics["panel_rounds"] != float64(1) {
		t.Errorf("metrics.panel_rounds = %v, want 1", metrics["panel_rounds"])
	}
	findings, ok := metrics["findings_by_severity"].(map[string]any)
	if !ok {
		t.Fatalf("metrics.findings_by_severity = %v, want an object", metrics["findings_by_severity"])
	}
	if findings["major"] != float64(1) {
		t.Errorf("metrics.findings_by_severity.major = %v, want 1", findings["major"])
	}
}

// TestStageEndRecordsScreenshot pins `stage end -screenshot` (kan-1081
// self-review, F1): an existing file is posted as metrics.screenshot, made
// absolute; a missing one is a usage error before any write.
func TestStageEndRecordsScreenshot(t *testing.T) {
	repo := gitRepo(t)
	env := newTestEnv(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "shot.png"), []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir) // a cwd other than -C: a relative -screenshot must resolve against -C

	var bodies [][]byte
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/records/") {
			// The /flow flow.implement open-task-row gate's read: no rows.
			_, _ = w.Write([]byte(`{"change":"kan-16","dispatches":[]}`))
			return
		}
		b, err := readAll(r)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		bodies = append(bodies, b)
		_, _ = w.Write([]byte(`{"stageRunId":1,"attempt":1}`))
	}))
	defer srv.Close()
	end := func(path string) (int, string) {
		bodies = nil
		var stdout, stderr bytes.Buffer
		code := run(context.Background(),
			[]string{"stage", "end", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
				"-command", "/flow", "-stage", "flow.implement", "-outcome", "completed", "-screenshot", path, "kan-16"},
			env.get, strings.NewReader(""), &stdout, &stderr)
		return code, stderr.String()
	}

	code, stderr := end("shot.png")
	if code != 0 || len(bodies) != 1 {
		t.Fatalf("exit=%d posts=%d stderr=%q, want 0 and one post", code, len(bodies), stderr)
	}
	var got struct {
		Metrics map[string]any `json:"metrics"`
	}
	if err := json.Unmarshal(bodies[0], &got); err != nil {
		t.Fatalf("decode %s: %v", bodies[0], err)
	}
	if want := filepath.Join(repo, "shot.png"); got.Metrics["screenshot"] != want {
		t.Errorf("metrics.screenshot = %v, want %s", got.Metrics["screenshot"], want)
	}
	if code, stderr := end("missing.png"); code != 2 || len(bodies) != 0 || !strings.Contains(stderr, "-screenshot missing.png") {
		t.Errorf("a missing file: exit=%d posts=%d stderr=%q, want 2 and no post", code, len(bodies), stderr)
	}
}

// TestStageEndOmitsMetricsWhenNoFlagsGiven pins that `stage end` sends no
// metrics field at all when none of -fix-rounds, -panel-rounds or
// -findings were given -- MergeMetrics requires a non-nil patch
// (store.ErrNilMetricsPatch), so the daemon must not be asked to merge an
// empty one for the common case of a stage with nothing but an outcome.
func TestStageEndOmitsMetricsWhenNoFlagsGiven(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var gotBody []byte
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		var err error
		gotBody, err = readAll(r)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"stageRunId":1,"attempt":1}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"stage", "end", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", "/flow", "-stage", "flow.implement", "-outcome", "completed", "kan-16"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}

	var got map[string]any
	if err := json.Unmarshal(gotBody, &got); err != nil {
		t.Fatalf("decode request body: %v", err)
	}
	if _, present := got["metrics"]; present {
		t.Errorf("request body carried a metrics field with no flags given: %s", gotBody)
	}
}

// --- a mark fails loudly when flowd is down ---

// TestStageMarkFailsLoudlyWhenStoreUnreachable pins `stage begin` and
// `stage end` against a dead flowd: one ⛔ line, exit 1, nothing written.
func TestStageMarkFailsLoudlyWhenStoreUnreachable(t *testing.T) {
	t.Parallel()
	t.Run("begin", func(t *testing.T) {
		repo := gitRepo(t)
		env := newTestEnv(t)

		var stdout, stderr bytes.Buffer
		code := run(context.Background(),
			[]string{"stage", "begin", "-addr", deadPortAddr(t), "-timeout", "300ms", "-C", repo,
				"-command", "/flow", "-stage", "flow.implement", "-session-token", "mf-session-token-fallback-begin-20261024T000000Z", "kan-16"},
			env.get, strings.NewReader(""), &stdout, &stderr)

		if code != 1 {
			t.Fatalf("exit code = %d, want 1 (a dead flowd fails loudly); stderr:\n%s", code, stderr.String())
		}
		if !strings.Contains(stderr.String(), "flowd unreachable") {
			t.Errorf("stderr = %q, want the flowd-unreachable line", stderr.String())
		}
		if got := countLines(stderr.String()); got != 1 {
			t.Errorf("stderr line count = %d, want exactly 1:\n%s", got, stderr.String())
		}
	})

	t.Run("end", func(t *testing.T) {
		repo := gitRepo(t)
		env := newTestEnv(t)

		var stdout, stderr bytes.Buffer
		code := run(context.Background(),
			[]string{"stage", "end", "-addr", deadPortAddr(t), "-timeout", "300ms", "-C", repo,
				"-command", "/flow", "-stage", "flow.implement", "-outcome", "completed", "kan-16"},
			env.get, strings.NewReader(""), &stdout, &stderr)

		if code != 1 {
			t.Fatalf("exit code = %d, want 1 (a dead flowd fails loudly); stderr:\n%s", code, stderr.String())
		}
		if !strings.Contains(stderr.String(), "flowd unreachable") {
			t.Errorf("stderr = %q, want the flowd-unreachable line", stderr.String())
		}
		if got := countLines(stderr.String()); got != 1 {
			t.Errorf("stderr line count = %d, want exactly 1:\n%s", got, stderr.String())
		}
	})
}

// TestStageEndNoOpenRunNamesMissingBegin pins the KAN-700 diagnosis: a
// stage end the store answers with "no open stage run" (HTTP 404 -- the
// store was reached and answered definitively) names the missing begin
// instead of printing the flowd-unreachable line a real outage gets. It
// exits 1:
// an end that closes nothing is not a success, and a zero exit let the
// slip go unnoticed (KAN-1132 design.md, gap 2).
func TestStageEndNoOpenRunNamesMissingBegin(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		// The merger gate's run-record read is the one other request (F14).
		if r.URL.Path != "/api/v1/stages/end" && !strings.HasPrefix(r.URL.Path, "/api/v1/records/") {
			t.Errorf("unexpected request path %q; an end mark alone was sent", r.URL.Path)
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("api: no open stage run for that change, command and stage"))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"stage", "end", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", "/flow", "-stage", "flow.review", "-outcome", "completed", "kan-700-demo"},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (an end that closed nothing); stderr:\n%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "no open stage run for kan-700-demo/flow.review — was `stage begin` recorded?") {
		t.Errorf("stderr = %q, want the missing-begin diagnosis", stderr.String())
	}
	if strings.Contains(stderr.String(), "flowd unreachable") {
		t.Errorf("stderr = %q, want no store-unreachable line -- the store was reached and answered", stderr.String())
	}
}

func TestStageBeginJiraKeyAndChangeNameTogetherIsAUsageError(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"stage", "begin", "-C", repo, "-command", "/flow-plan", "-stage", "plan.session",
			"-session-token", "fp-cli-plan-20261024T000000Z", "-jira-key", "KAN-900", "kan-900-slug"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2; stderr:\n%s", code, stderr.String())
	}
}

// TestRunStageBeginWarnsOnSupersededRuns pins KAN-618's CLI surface: a
// begin whose daemon answer names superseded runs still exits 0, but
// warns on stderr naming what was closed -- the marking slip is caught
// at write time, in the session that made it.
func TestRunStageBeginWarnsOnSupersededRuns(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"stageRunId":42,"attempt":2,"superseded":[{"id":41,"command":"/flow","stage":"flow.review","attempt":1}]}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{
			"stage", "begin",
			"-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", "/flow", "-stage", "flow.verify",
			"-harness", "claude-code", "-session-token", "ff-session-token-warn-abc-20261024T000000Z",
			"kan-618",
		},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	w := stderr.String()
	if !strings.Contains(w, "superseded") || !strings.Contains(w, "flow.review") {
		t.Errorf("stderr = %q, want a supersede warning naming flow.review", w)
	}
}

// --- stage mark: begin then end completed, per key, in order (FF1) ---

// TestStageMarkBeginsAndEndsEachKey pins `flow stage mark`'s whole
// contract on a live store: every -stages key is begun and then ended
// `completed`, key by key in the order given, each begin carrying the
// session token and harness a `stage begin` would.
func TestStageMarkBeginsAndEndsEachKey(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		mu.Lock()
		switch r.URL.Path {
		case "/api/v1/stages/begin":
			calls = append(calls, fmt.Sprintf("begin %v %v %v %v", body["stage"], body["sessionToken"], body["harness"], body["changeName"]))
		case "/api/v1/stages/end":
			calls = append(calls, fmt.Sprintf("end %v %v %v", body["stage"], body["outcome"], body["changeName"]))
		default:
			calls = append(calls, r.URL.Path)
		}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"stageRunId":1,"attempt":1}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"stage", "mark", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", "/flow-interactive", "-stages", "flow.plan,flow.implement", "-harness", "test-harness",
			"-session-token", "ff-session-token-mark-happy-20261024T000000Z", "kan-860"},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty on a clean success", stderr.String())
	}
	want := []string{
		"begin flow.plan ff-session-token-mark-happy-20261024T000000Z test-harness kan-860",
		"end flow.plan completed kan-860",
		"begin flow.implement ff-session-token-mark-happy-20261024T000000Z test-harness kan-860",
		"end flow.implement completed kan-860",
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("store calls =\n%s\nwant\n%s", strings.Join(calls, "\n"), strings.Join(want, "\n"))
	}
}

// TestStageMarkValidatesAllKeysFirst pins that every -stages key is
// validated before any store call: one undocumented key anywhere in the
// list is a usage error (exit 2) and the store is never contacted, so no
// earlier key is left half-marked. A missing -stages and a stray -stage are
// usage errors the same way.
func TestStageMarkValidatesAllKeysFirst(t *testing.T) {
	t.Parallel()
	cases := map[string][]string{
		"bad second key":  {"-stages", "flow.plan,flow.no-such-stage", "-session-token", "ff-mark-bad-key-20261024T000000Z"},
		"bad first key":   {"-stages", "flow.no-such-stage,flow.plan", "-session-token", "ff-mark-bad-key-20261024T000000Z"},
		"empty key":       {"-stages", "flow.plan,", "-session-token", "ff-mark-empty-key-20261024T000000Z"},
		"missing -stages": {"-session-token", "ff-mark-no-stages-20261024T000000Z"},
		"stray -stage":    {"-stage", "flow.plan", "-stages", "flow.plan", "-session-token", "ff-mark-stray-20261024T000000Z"},
	}
	for name, extra := range cases {
		t.Run(name, func(t *testing.T) {
			repo := gitRepo(t)
			env := newTestEnv(t)

			var mu sync.Mutex
			hits := 0
			srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				hits++
				mu.Unlock()
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"stageRunId":1,"attempt":1}`))
			}))
			defer srv.Close()

			args := append([]string{"stage", "mark", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
				"-command", "/flow-fast", "-harness", "test-harness"}, extra...)
			args = append(args, "kan-860")
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), args, env.get, strings.NewReader(""), &stdout, &stderr)

			if code != 2 {
				t.Fatalf("exit code = %d, want 2; stderr:\n%s", code, stderr.String())
			}
			mu.Lock()
			defer mu.Unlock()
			if hits != 0 {
				t.Errorf("store calls = %d, want 0 -- every key is validated before any store call", hits)
			}
		})
	}
}

// TestStageBeginDefaultsSessionToken: a begin given no -session-token is
// marked under <change>-<UTC time to the second>.
func TestStageBeginDefaultsSessionToken(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	var token string
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			SessionToken string `json:"sessionToken"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		token = body.SessionToken
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"stageRunId":1,"attempt":1}`))
	}))
	defer srv.Close()
	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"stage", "begin", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", "/flow", "-stage", "flow.plan", "kan-860"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 0 || !regexp.MustCompile(`^kan-860-\d{8}T\d{6}Z$`).MatchString(token) {
		t.Fatalf("exit %d token %q, want 0 and kan-860-<stamp>; stderr:\n%s", code, token, stderr.String())
	}
}

// TestStageEndSendsTheCallerToken pins that `stage end` carries the token
// `stage begin` infers for the same caller, so the store closes that caller's
// own run, and none outside a harness session.
func TestStageEndSendsTheCallerToken(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	var token *string
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		token = nil
		if s, ok := body["sessionToken"].(string); ok {
			token = &s
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"stageRunId":1,"attempt":1}`))
	}))
	defer srv.Close()
	for _, c := range []struct {
		session, want string
		args          []string
	}{
		{"s1", "cc-s1-a9", []string{"-caller-agent", "a9"}},
		{"", "", nil},
	} {
		env := newTestEnv(t)
		env["CLAUDE_CODE_SESSION_ID"] = c.session
		var stdout, stderr bytes.Buffer
		args := append(c.args, "stage", "end", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", "/flow", "-stage", "flow.plan", "-outcome", "completed", "kan-860")
		if code := run(context.Background(), args, env.get, strings.NewReader(""), &stdout, &stderr); code != 0 {
			t.Fatalf("exit %d; stderr:\n%s", code, stderr.String())
		}
		got := "<absent>"
		if token != nil {
			got = *token
		}
		if want := map[bool]string{true: c.want, false: "<absent>"}[c.want != ""]; got != want {
			t.Errorf("session %q: sessionToken = %q, want %q", c.session, got, want)
		}
	}
}

// TestStageMarkFailsLoudlyOnADeadStore pins `stage mark` against a dead
// flowd: it fails loudly with exit 1 rather than marking nothing silently.
func TestStageMarkFailsLoudlyOnADeadStore(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"stage", "mark", "-addr", deadPortAddr(t), "-timeout", "300ms", "-C", repo,
			"-command", "/flow-interactive", "-stages", "flow.plan,flow.implement",
			"-session-token", "ff-session-token-mark-dead-20261024T000000Z", "kan-860"},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (a dead flowd fails loudly); stderr:\n%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "flowd unreachable") {
		t.Errorf("stderr = %q, want the flowd-unreachable line", stderr.String())
	}
}

// TestStageBeginTakesFlagsAfterTheChangeName: `<name> -C <dir>` parses as
// `flow state` already does, while a second positional is still refused.
func TestStageBeginTakesFlagsAfterTheChangeName(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var gotBody []byte
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = readAll(r)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"stageRunId":42,"attempt":1}`))
	}))
	defer srv.Close()

	base := []string{
		"stage", "begin", "-addr", srv.URL, "-timeout", "500ms",
		"-command", "/flow", "-stage", "flow.verify", "-harness", "h",
		"-session-token", "mf-x-20261024T000000Z",
	}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), append(append([]string{}, base...), "demo", "-C", repo),
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	var got map[string]any
	if err := json.Unmarshal(gotBody, &got); err != nil {
		t.Fatalf("decode request body: %v\nbody: %s", err, gotBody)
	}
	if got["changeName"] != "demo" {
		t.Errorf("changeName = %v, want demo", got["changeName"])
	}

	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), append(append([]string{}, base...), "demo", "extra", "-C", repo),
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 2 {
		t.Errorf("two positionals exit = %d, want 2; stderr:\n%s", code, stderr.String())
	}
}

// TestStageEndReviewPanelResolvesWorktreeWithoutC pins that a completed
// /flow flow.review end run with no -C from the main checkout runs
// check-panel-findings-closed against the linked worktree carrying the
// change, not the cwd (kan-1025: the main checkout held no report file and
// the end was falsely refused).
func TestStageEndReviewPanelResolvesWorktreeWithoutC(t *testing.T) {
	smoke.Heavy(t)
	repo := gitRepo(t)
	env := newTestEnv(t)
	wt := filepath.Join(t.TempDir(), "wt")
	if out, err := exec.Command("git", "-C", repo, "worktree", "add", wt).CombinedOutput(); err != nil {
		t.Fatalf("worktree add: %v\n%s", err, out)
	}
	sdd := filepath.Join(wt, ".superpowers", "sdd")
	if err := os.MkdirAll(filepath.Join(sdd, "kan-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sdd, "panel-report-0-primary.md"), []byte("clean\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := "#!/usr/bin/env bash\ncase \"$*\" in\n" +
		"  *\"record dispatches\"*) echo '[{\"key\":\"panel-0-primary\",\"role\":\"reviewer\",\"slot\":\"primary\",\"outcome\":\"completed\"}]' ;;\n" +
		"  *\"state get\"*) echo '{\"worktrees\":{}}' ;;\n" +
		"  *) echo '[{\"ref\":\"F1\",\"status\":\"withdrawn: duplicate\",\"round\":0}]' ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "flow"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	reached := false
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		_, _ = w.Write([]byte(`{"stageRunId":1,"attempt":1}`))
	}))
	defer srv.Close()
	t.Chdir(repo)

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"stage", "end", "-addr", srv.URL, "-timeout", "500ms",
			"-command", "/flow", "-stage", "flow.review", "-outcome", "completed", "kan-1"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 0 || !reached {
		t.Fatalf("exit=%d reached=%v, want 0 and the daemon reached; stderr:\n%s", code, reached, stderr.String())
	}
}

// TestStageBeginAcceptsChangeFlag: `flow record` takes -change, so `flow
// stage` accepts it too (kan-1037); -change with a positional is a usage error.
func TestStageBeginAcceptsChangeFlag(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var gotBody []byte
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		var err error
		if gotBody, err = readAll(r); err != nil {
			t.Fatalf("read request body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"stageRunId":42,"attempt":1}`))
	}))
	defer srv.Close()

	begin := func(tail ...string) (int, string) {
		var stdout, stderr bytes.Buffer
		args := append([]string{
			"stage", "begin",
			"-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", "/flow", "-stage", "flow.plan",
			"-session-token", "mf-x-20261024T000000Z",
		}, tail...)
		return run(context.Background(), args, env.get, strings.NewReader(""), &stdout, &stderr), stderr.String()
	}

	if code, stderr := begin("-change", "demo"); code != 0 {
		t.Fatalf("-change demo: exit %d; stderr:\n%s", code, stderr)
	}
	var got map[string]any
	if err := json.Unmarshal(gotBody, &got); err != nil {
		t.Fatalf("decode body: %v\n%s", err, gotBody)
	}
	if got["changeName"] != "demo" {
		t.Errorf("changeName = %v, want demo", got["changeName"])
	}
	if code, _ := begin("-change", "demo", "demo"); code != 2 {
		t.Errorf("-change demo demo: exit %d, want 2", code)
	}
}

// TestStageResolvesTheRecordsAddress pins flow stage to the record family
// (kan-1038): with FLOW_ADDR at a dead port and FLOW_RECORDS_ADDR at a fake
// store, a stage begin reaches the records store, so a mark outlives the
// worktree's daemon.
func TestStageResolvesTheRecordsAddress(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	var reached bool
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"stageRunId":1,"attempt":1}`))
	}))
	defer srv.Close()
	env["FLOW_RECORDS_ADDR"] = srv.URL
	env["FLOW_ADDR"] = deadPortAddr(t)

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"stage", "begin", "-timeout", "500ms", "-C", repo,
			"-command", "/flow", "-stage", "flow.implement", "-session-token", "mf-session-token-default-harness-20261024T000000Z", "kan-16"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 0 || !reached {
		t.Fatalf("stage begin exit = %d, reached FLOW_RECORDS_ADDR = %v; stderr:\n%s", code, reached, stderr.String())
	}
}

// TestStageBeginRequestFlag pins `stage begin -request <n>` (KAN-1061):
// with -command /flow-interactive it sends "request"; with any other
// command, or a non-positive value, it exits 2 naming the flag and sends
// nothing.
func TestStageBeginRequestFlag(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var bodies [][]byte
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		b, err := readAll(r)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		bodies = append(bodies, b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"stageRunId":7,"attempt":1}`))
	}))
	defer srv.Close()

	begin := func(command, request string) (int, string) {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{
			"stage", "begin", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", command, "-stage", "flow.implement", "-request", request,
			"-harness", "claude-code", "-session-token", "fi-request-flag-20261030T100000Z",
			"kan-1061",
		}, env.get, strings.NewReader(""), &stdout, &stderr)
		return code, stderr.String()
	}

	if code, stderr := begin("/flow-interactive", "3"); code != 0 {
		t.Fatalf("-request 3 on /flow-interactive exit = %d, want 0; stderr:\n%s", code, stderr)
	}
	if len(bodies) != 1 {
		t.Fatalf("daemon got %d requests, want 1", len(bodies))
	}
	var got map[string]any
	if err := json.Unmarshal(bodies[0], &got); err != nil {
		t.Fatalf("decode %s: %v", bodies[0], err)
	}
	if got["request"] != float64(3) {
		t.Errorf("request = %v, want 3; body %s", got["request"], bodies[0])
	}

	for _, tc := range []struct{ command, request string }{{"/flow", "3"}, {"/flow-interactive", "-1"}, {"/flow-interactive", "0"}} {
		code, stderr := begin(tc.command, tc.request)
		if code != 2 || !strings.Contains(stderr, "-request") {
			t.Errorf("-command %s -request %s exit = %d, want 2 naming -request; stderr:\n%s", tc.command, tc.request, code, stderr)
		}
	}
	if len(bodies) != 1 {
		t.Errorf("daemon got %d requests, want only the accepted one", len(bodies))
	}
}

// TestStageErrorPrintsOneLine pins that a stage error is one stderr line
// naming the verb and pointing at -h, never the usage block, exit 2.
func TestStageErrorPrintsOneLine(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	for _, tc := range []struct {
		verb string
		args []string
	}{
		{"end", []string{"stage", "end", "-C", repo, "-command", "/flow", "-stage", "flow.verify", "kan-1"}},
		{"begin", []string{"stage", "begin", "-C", repo, "-command", "/flow", "-stage", "flow.nope", "-session-token", "mf-k1-20261024T002513Z", "kan-1"}},
		{"frob", []string{"stage", "frob"}},
	} {
		env := newTestEnv(t)
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), tc.args, env.get, strings.NewReader(""), &stdout, &stderr)
		lines := strings.Split(strings.TrimRight(stderr.String(), "\n"), "\n")
		if code != 2 || len(lines) != 1 ||
			!strings.HasPrefix(lines[0], "flow: stage "+tc.verb+": ") ||
			!strings.HasSuffix(lines[0], " (flow stage -h for usage)") ||
			strings.Contains(stderr.String(), "usage:") {
			t.Errorf("%s: exit %d, stderr %q; want exit 2 and one line `flow: stage %s: <error> (flow stage -h for usage)`", tc.verb, code, stderr.String(), tc.verb)
		}
	}
}

// TestStageHelpPrintsTheUsage pins that -h, alone, still prints the usage
// and exits 0.
func TestStageHelpPrintsTheUsage(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"stage", "-h"}, {"stage", "end", "-h"}} {
		env := newTestEnv(t)
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), args, env.get, strings.NewReader(""), &stdout, &stderr)
		if code != 0 || !strings.Contains(stdout.String()+stderr.String(), stageUsage) {
			t.Errorf("%v: exit %d, output %q; want exit 0 and the usage", args, code, stdout.String()+stderr.String())
		}
	}
}

// TestStageEndWithNoOpenRunExitsOne pins that an end the store answers with
// "no open stage run" exits 1 with the one-line missing-begin diagnosis.
func TestStageEndWithNoOpenRunExitsOne(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("api: no open stage run for that change, command and stage"))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"stage", "end", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", "/flow", "-stage", "flow.plan", "-outcome", "completed", "kan-1132-demo"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	want := "⚠ flow: no open stage run for kan-1132-demo/flow.plan — was `stage begin` recorded?\n"
	if code != 1 || stderr.String() != want {
		t.Fatalf("exit %d, stderr %q; want exit 1 and exactly %q", code, stderr.String(), want)
	}
}

// TestStageEndRequestFlag pins `stage end -request <n>`: it sends "request",
// so the daemon closes that request's open run, and refuses the flag as begin
// does on any other command.
func TestStageEndRequestFlag(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var bodies [][]byte
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		b, err := readAll(r)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		bodies = append(bodies, b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"stageRunId":7,"attempt":1}`))
	}))
	defer srv.Close()

	end := func(command, request string) (int, string) {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{
			"stage", "end", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", command, "-stage", "flow.implement", "-request", request,
			"-outcome", "completed", "kan-1061",
		}, env.get, strings.NewReader(""), &stdout, &stderr)
		return code, stderr.String()
	}

	if code, stderr := end("/flow-interactive", "3"); code != 0 {
		t.Fatalf("-request 3 on /flow-interactive exit = %d, want 0; stderr:\n%s", code, stderr)
	}
	if len(bodies) != 1 {
		t.Fatalf("daemon got %d requests, want 1", len(bodies))
	}
	var got map[string]any
	if err := json.Unmarshal(bodies[0], &got); err != nil {
		t.Fatalf("decode %s: %v", bodies[0], err)
	}
	if got["request"] != float64(3) {
		t.Errorf("request = %v, want 3; body %s", got["request"], bodies[0])
	}
	if code, stderr := end("/flow", "3"); code != 2 || !strings.Contains(stderr, "-request") {
		t.Errorf("-command /flow -request 3 exit = %d, want 2 naming -request; stderr:\n%s", code, stderr)
	}
}

// TestStageMarkRecordsSessionStartChoices pins that the /flow-interactive start mark's -no-jira and
// -new-session choices, given after the name too, reach the store as the flow.plan end's one-line
// reason, and that another command
// refuses them.
func TestStageMarkRecordsSessionStartChoices(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var mu sync.Mutex
	var reasons []string
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.URL.Path == "/api/v1/stages/end" {
			m, _ := body["metrics"].(map[string]any)
			mu.Lock()
			reasons = append(reasons, fmt.Sprint(m["reason"]))
			mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"stageRunId":1,"attempt":1}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"stage", "mark", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", "/flow-interactive", "-stages", "flow.plan", "interactive-20261209-1600", "-no-jira", "-new-session", "parallel\nwork"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	mu.Lock()
	got := strings.Join(reasons, "|")
	mu.Unlock()
	if got != "no jira; new session: parallel work" {
		t.Errorf("end reasons = %q", got)
	}

	stderr.Reset()
	code = run(context.Background(),
		[]string{"stage", "mark", "-addr", srv.URL, "-C", repo, "-no-jira", "-command", "/flow", "-stages", "flow.plan", "kan-1"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "-no-jira") {
		t.Errorf("a /flow mark with -no-jira: exit %d, stderr %q; want 2 naming the flag", code, stderr.String())
	}
}
