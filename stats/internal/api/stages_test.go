package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/api"
	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/stages"
	"github.com/tweety53/agents/stats/internal/store"
)

// stageRunRecord is fakeStore's in-memory stand-in for a stage_runs row.
// store.StageRun itself carries only a numeric ChangeID (an internal
// database detail this fake never allocates), so the owning project and
// change's public identity is kept alongside it here instead.
type stageRunRecord struct {
	run        store.StageRun
	projectKey string
	changeName string
	jiraKey    string
}

// BeginStage looks the owning change up by public identity and reports
// store.ErrChangeNotFound when it is not registered, as store.Store does.
func (f *fakeStore) BeginStage(_ context.Context, in store.BeginStageInput) (store.StageRun, error) {
	if f.beginStageErr != nil {
		return store.StageRun{}, f.beginStageErr
	}
	isPlanSession := in.ChangeName == "" && in.JiraKey != ""
	if !isPlanSession {
		if _, ok := f.changes[changeKey(in.ProjectKey, in.ChangeName)]; !ok {
			return store.StageRun{}, fmt.Errorf("%w: %s/%s", store.ErrChangeNotFound, in.ProjectKey, in.ChangeName)
		}
	}

	attempt := 0
	for _, r := range f.stageRuns {
		if r.projectKey == in.ProjectKey && r.changeName == in.ChangeName &&
			r.run.Command == in.Command && r.run.Stage == in.Stage && r.run.Attempt > attempt {
			attempt = r.run.Attempt
		}
	}
	attempt++

	f.nextStageRunID++
	run := store.StageRun{
		ID:             f.nextStageRunID,
		RepoRoot:       in.RepoRoot,
		Harness:        in.Harness,
		SessionID:      in.SessionID,
		SessionToken:   in.SessionToken,
		Command:        in.Command,
		Stage:          in.Stage,
		Attempt:        attempt,
		StartedAt:      in.StartedAt,
		Metrics:        json.RawMessage(`{}`),
		RequestN:       in.RequestN,
		SupersededRuns: f.beginStageSuperseded,
	}
	f.stageRuns = append(f.stageRuns, stageRunRecord{run: run, projectKey: in.ProjectKey, changeName: in.ChangeName, jiraKey: in.JiraKey})
	return run, nil
}

func (f *fakeStore) EndStage(_ context.Context, stageRunID int64, endedAt time.Time, outcome string) error {
	if f.endStageErr != nil {
		return f.endStageErr
	}
	for i := range f.stageRuns {
		if f.stageRuns[i].run.ID == stageRunID {
			ea := endedAt
			oc := outcome
			f.stageRuns[i].run.EndedAt = &ea
			f.stageRuns[i].run.Outcome = &oc
			return nil
		}
	}
	return fmt.Errorf("%w: %d", store.ErrStageRunNotFound, stageRunID)
}

// MergeMetrics merges patch into the recorded run's metrics bag the same
// way store.Store.MergeMetrics documents: recursively, so a sibling key
// under a shared parent that patch does not mention survives.
func (f *fakeStore) MergeMetrics(_ context.Context, stageRunID int64, patch json.RawMessage) error {
	if f.mergeMetricsErr != nil {
		return f.mergeMetricsErr
	}
	for i := range f.stageRuns {
		if f.stageRuns[i].run.ID == stageRunID {
			merged, err := deepMergeJSON(f.stageRuns[i].run.Metrics, patch)
			if err != nil {
				return err
			}
			f.stageRuns[i].run.Metrics = merged
			return nil
		}
	}
	return fmt.Errorf("%w: %d", store.ErrStageRunNotFound, stageRunID)
}

// QueryStageRuns supports exactly the shape stageHandler.end's
// findOpenStageRun builds -- equality filters on project/name/command/stage,
// an isnull filter on ended_at, a single sort key, and a limit -- which is
// the entire query surface this fake's callers exercise.
func (f *fakeStore) QueryStageRuns(_ context.Context, q store.Query) ([]store.StageRun, int, error) {
	if f.queryStageRunsErr != nil {
		return nil, 0, f.queryStageRunsErr
	}

	var matches []stageRunRecord
	for _, r := range f.stageRuns {
		if stageRunMatchesFilters(r, q.Filters) {
			matches = append(matches, r)
		}
	}

	if len(q.Sort) > 0 && q.Sort[0].Field == "attempt" {
		desc := q.Sort[0].Desc
		for i := 1; i < len(matches); i++ {
			for j := i; j > 0; j-- {
				less := matches[j-1].run.Attempt < matches[j].run.Attempt
				if desc {
					less = matches[j-1].run.Attempt > matches[j].run.Attempt
				}
				if less {
					break
				}
				matches[j-1], matches[j] = matches[j], matches[j-1]
			}
		}
	}

	total := len(matches)
	if q.Limit > 0 && len(matches) > q.Limit {
		matches = matches[:q.Limit]
	}

	out := make([]store.StageRun, len(matches))
	for i, r := range matches {
		out[i] = r.run
	}
	return out, total, nil
}

func stageRunMatchesFilters(r stageRunRecord, filters []store.Filter) bool {
	for _, f := range filters {
		switch f.Field {
		case "project":
			if r.projectKey != f.Value {
				return false
			}
		case "project_key":
			if r.projectKey != f.Value {
				return false
			}
		case "name":
			if r.changeName != f.Value {
				return false
			}
		case "jira_key":
			if r.jiraKey != f.Value {
				return false
			}
		case "command":
			if r.run.Command != f.Value {
				return false
			}
		case "stage":
			if r.run.Stage != f.Value {
				return false
			}
		case "session_token":
			if r.run.SessionToken == nil || *r.run.SessionToken != f.Value {
				return false
			}
		case "request_n":
			if r.run.RequestN == nil || *r.run.RequestN != f.Value {
				return false
			}
		case "ended_at":
			switch f.Op {
			case store.OpNull:
				if r.run.EndedAt != nil {
					return false
				}
			case store.OpNotNull:
				if r.run.EndedAt == nil {
					return false
				}
			}
		}
	}
	return true
}

// deepMergeJSON merges patch into base recursively (objects merge key by key,
// any other value replaces), mirroring jsonb_deep_merge for this fake.
func deepMergeJSON(base, patch json.RawMessage) (json.RawMessage, error) {
	var baseVal, patchVal any
	if len(base) == 0 {
		base = []byte(`{}`)
	}
	if err := json.Unmarshal(base, &baseVal); err != nil {
		return nil, fmt.Errorf("fake store: decode base metrics: %w", err)
	}
	if err := json.Unmarshal(patch, &patchVal); err != nil {
		return nil, fmt.Errorf("fake store: decode metrics patch: %w", err)
	}
	merged := deepMergeValue(baseVal, patchVal)
	out, err := json.Marshal(merged)
	if err != nil {
		return nil, fmt.Errorf("fake store: encode merged metrics: %w", err)
	}
	return out, nil
}

func deepMergeValue(base, patch any) any {
	baseMap, baseIsMap := base.(map[string]any)
	patchMap, patchIsMap := patch.(map[string]any)
	if !baseIsMap || !patchIsMap {
		return patch
	}
	merged := make(map[string]any, len(baseMap)+len(patchMap))
	for k, v := range baseMap {
		merged[k] = v
	}
	for k, v := range patchMap {
		if existing, ok := merged[k]; ok {
			merged[k] = deepMergeValue(existing, v)
		} else {
			merged[k] = v
		}
	}
	return merged
}

var _ api.StageStore = (*fakeStore)(nil)

// --- test helpers ---

func newStageTestServer(t *testing.T, fs *fakeStore) *inprocServer {
	t.Helper()
	cfg := config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}
	srv, err := api.New(cfg, fs, fs, fs, fs, nil)
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	return newInprocServer(t, srv.Handler())
}

func postJSON(t *testing.T, url string, body any) (*http.Response, []byte) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal request body: %v", err)
	}
	resp, err := http.Post(url, "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer resp.Body.Close()
	respBody := readBody(t, resp)
	return resp, respBody
}

func readBody(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	buf := new(bytes.Buffer)
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return buf.Bytes()
}

// stageServer is a server over a fake store that already holds change "chg".
func stageServer(t *testing.T) (*fakeStore, *inprocServer) {
	t.Helper()
	fs := newFakeStore()
	fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
	srv := newStageTestServer(t, fs)
	t.Cleanup(srv.Close)
	return fs, srv
}

// stagePost POSTs a begin or end mark built from a default body with over
// applied (a nil value deletes the key), failing unless it answers want.
func stagePost(t *testing.T, srv *inprocServer, route string, over map[string]any, want int) []byte {
	t.Helper()
	req := map[string]any{
		"projectKey": "proj", "changeName": "chg", "command": "/flow", "stage": "flow.implement",
	}
	if route == "begin" {
		req["harness"], req["sessionToken"], req["startedAt"] = "claude-code", "mf-session-token", "2026-08-13T10:00:00Z"
	} else {
		req["endedAt"], req["outcome"] = "2026-08-13T10:05:00Z", "completed"
	}
	for k, v := range over {
		if v == nil {
			delete(req, k)
		} else {
			req[k] = v
		}
	}
	resp, body := postJSON(t, srv.URL+"/api/v1/stages/"+route, req)
	if resp.StatusCode != want {
		t.Fatalf("%s %v: status = %d, want %d; body: %s", route, over, resp.StatusCode, want, body)
	}
	return body
}

// beginThenEnd runs a begin under harness and an end carrying no harness (the
// only wire shape `stage end` sends), returning the stored run's metrics.
func beginThenEnd(t *testing.T, harness string) json.RawMessage {
	t.Helper()
	fs, srv := stageServer(t)
	stagePost(t, srv, "begin", map[string]any{"harness": harness}, http.StatusOK)
	stagePost(t, srv, "end", nil, http.StatusOK)
	if len(fs.stageRuns) != 1 {
		t.Fatalf("len(stageRuns) = %d, want 1", len(fs.stageRuns))
	}
	return fs.stageRuns[0].run.Metrics
}

func TestStageBeginRecordsIdentityAndInstant(t *testing.T) {
	t.Parallel()
	fs, srv := stageServer(t)
	body := stagePost(t, srv, "begin", map[string]any{"sessionId": "sess-1", "sessionToken": "mf-session-token-identity"}, http.StatusOK)
	if len(fs.stageRuns) != 1 {
		t.Fatalf("len(stageRuns) = %d, want 1", len(fs.stageRuns))
	}
	run := fs.stageRuns[0].run
	if run.Command != "/flow" || run.Stage != "flow.implement" || run.Harness != "claude-code" ||
		run.SessionID == nil || *run.SessionID != "sess-1" || run.SessionToken == nil || *run.SessionToken != "mf-session-token-identity" ||
		!run.StartedAt.Equal(time.Date(2026, 8, 13, 10, 0, 0, 0, time.UTC)) || run.Attempt != 1 {
		t.Errorf("recorded run = %+v, want the request's identity, instant and attempt 1", run)
	}
	var decoded struct {
		StageRunID int64 `json:"stageRunId"`
		Attempt    int   `json:"attempt"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil || decoded.StageRunID != run.ID || decoded.Attempt != 1 {
		t.Errorf("response = %s (%v), want StageRunID=%d Attempt=1", body, err, run.ID)
	}
}

// The daemon never persists an undocumented stage, an invalid session token,
// or a jiraKey outside a plan session: each is a 400 before anything is stored.
func TestStageMarksRefuseInvalidRequests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, route string
		over        map[string]any
	}{
		{"undocumented stage", "begin", map[string]any{"stage": "a stage nobody documented"}},
		{"missing session token", "begin", map[string]any{"sessionToken": nil}},
		{"command substitution token", "begin", map[string]any{"sessionToken": "mf-$(date +%s)-$$"}},
		{"backtick token", "begin", map[string]any{"sessionToken": "mf-`date +%s`"}},
		{"shell variable token", "begin", map[string]any{"sessionToken": "mf-$SESSION_ID"}},
		{"begin jiraKey outside a plan session", "begin", map[string]any{"changeName": nil, "jiraKey": "KAN-900", "stage": "flow.plan"}},
		{"end jiraKey outside a plan session", "end", map[string]any{"changeName": nil, "jiraKey": "KAN-900", "stage": "flow.plan"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs, srv := stageServer(t)
			stagePost(t, srv, tc.route, tc.over, http.StatusBadRequest)
			if len(fs.stageRuns) != 0 {
				t.Errorf("len(stageRuns) = %d, want 0", len(fs.stageRuns))
			}
		})
	}
}

// A begin for a change the store has never heard of is stored against a
// synthetic change row, not refused.
func TestMarkForUnknownChangeIsStored(t *testing.T) {
	t.Parallel()
	fs, srv := stageServer(t)
	stagePost(t, srv, "begin", map[string]any{"changeName": "chg-nobody-made", "mainCheckoutPath": "/repo/proj"}, http.StatusOK)
	change, ok := fs.changes[changeKey("proj", "chg-nobody-made")]
	if !ok || change.State != store.StateStarted || change.UpdatedBy == "" || change.UpdatedBy == "tester" {
		t.Errorf("synthetic change = %+v (present %v), want a STARTED row marked as synthetic", change, ok)
	}
	if len(fs.stageRuns) != 1 || fs.stageRuns[0].changeName != "chg-nobody-made" {
		t.Fatalf("stage runs = %+v, want the mark recorded against chg-nobody-made", fs.stageRuns)
	}
}

// An end records the instant and outcome on the run begin opened and merges
// its metrics into the bag recursively, never replacing what a harvester wrote.
func TestStageEndRecordsOutcomeAndMetrics(t *testing.T) {
	t.Parallel()
	fs, srv := stageServer(t)
	stagePost(t, srv, "begin", nil, http.StatusOK)
	if err := fs.MergeMetrics(context.Background(), fs.stageRuns[0].run.ID, json.RawMessage(`{"tokens":{"input":100}}`)); err != nil {
		t.Fatalf("seed metrics: %v", err)
	}
	stagePost(t, srv, "end", map[string]any{"metrics": json.RawMessage(`{"fix_rounds":2,"tokens":{"output":50}}`)}, http.StatusOK)
	run := fs.stageRuns[0].run
	if run.EndedAt == nil || !run.EndedAt.Equal(time.Date(2026, 8, 13, 10, 5, 0, 0, time.UTC)) || run.Outcome == nil || *run.Outcome != "completed" {
		t.Fatalf("EndedAt/Outcome = %v/%v, want 10:05 completed", run.EndedAt, run.Outcome)
	}
	var metrics struct {
		FixRounds int            `json:"fix_rounds"`
		Tokens    map[string]int `json:"tokens"`
	}
	if err := json.Unmarshal(run.Metrics, &metrics); err != nil {
		t.Fatalf("decode metrics: %v", err)
	}
	if metrics.FixRounds != 2 || metrics.Tokens["input"] != 100 || metrics.Tokens["output"] != 50 {
		t.Errorf("metrics = %s, want fix_rounds 2 with tokens input 100 (seeded) and output 50 merged", run.Metrics)
	}
}

// An end closes the run it names: the highest open attempt by default, the
// run carrying its session token (falling back to the highest when no open run
// carries it), and the run of its request.
func TestStageEndClosesTheRunItNames(t *testing.T) {
	t.Parallel()
	t.Run("highest open attempt", func(t *testing.T) {
		fs, srv := stageServer(t)
		stagePost(t, srv, "begin", map[string]any{"sessionToken": "mf-attempt-1"}, http.StatusOK)
		stagePost(t, srv, "begin", map[string]any{"sessionToken": "mf-attempt-2", "startedAt": "2026-08-13T10:01:00Z"}, http.StatusOK)
		if fs.stageRuns[0].run.Attempt != 1 || fs.stageRuns[1].run.Attempt != 2 {
			t.Fatalf("attempts = %d, %d; want 1, 2", fs.stageRuns[0].run.Attempt, fs.stageRuns[1].run.Attempt)
		}
		stagePost(t, srv, "end", nil, http.StatusOK)
		if fs.stageRuns[0].run.EndedAt != nil || fs.stageRuns[1].run.EndedAt == nil {
			t.Errorf("attempt 1 ended %v, attempt 2 ended %v; want only attempt 2 closed", fs.stageRuns[0].run.EndedAt, fs.stageRuns[1].run.EndedAt)
		}
	})

	t.Run("its session token, else the highest", func(t *testing.T) {
		fs, srv := stageServer(t)
		for i, token := range []string{"cc-s-a", "cc-s-b"} {
			stagePost(t, srv, "begin", map[string]any{"sessionToken": token, "startedAt": fmt.Sprintf("2026-08-13T10:0%d:00Z", i)}, http.StatusOK)
		}
		runA, runB := &fs.stageRuns[0].run, &fs.stageRuns[1].run
		stagePost(t, srv, "end", map[string]any{"sessionToken": "cc-s-a"}, http.StatusOK)
		if runA.EndedAt == nil || runB.EndedAt != nil {
			t.Fatalf("end under token A: A ended %v, B ended %v; want A closed, B open", runA.EndedAt, runB.EndedAt)
		}
		stagePost(t, srv, "end", map[string]any{"sessionToken": "cc-s-unknown", "outcome": "failed"}, http.StatusOK)
		if runB.EndedAt == nil || *runB.Outcome != "failed" || *runA.Outcome != "completed" {
			t.Fatalf("unmatched token: A %v, B %v; want B closed failed by the fallback, A still completed", runA.Outcome, runB.Outcome)
		}
	})

	t.Run("its request", func(t *testing.T) {
		fs, srv := stageServer(t)
		for i, n := range []int{137, 138} {
			stagePost(t, srv, "begin", map[string]any{"command": "/flow-interactive", "sessionToken": "cc-s-main", "request": n,
				"startedAt": fmt.Sprintf("2026-11-28T12:0%d:00Z", i)}, http.StatusOK)
		}
		stagePost(t, srv, "end", map[string]any{"command": "/flow-interactive", "sessionToken": "cc-s-main", "request": 137}, http.StatusOK)
		if fs.stageRuns[0].run.EndedAt == nil || fs.stageRuns[1].run.EndedAt != nil {
			t.Errorf("137 ended %v, 138 ended %v; want 137 closed, 138 open", fs.stageRuns[0].run.EndedAt, fs.stageRuns[1].run.EndedAt)
		}
	})
}

// An end with no open run, or whose run a concurrent supersede closed between
// lookup and write (store.ErrStageRunAlreadyClosed), is 404, never success.
func TestStageEndWithNoOpenRunIsNotFound(t *testing.T) {
	t.Parallel()
	t.Run("nothing open", func(t *testing.T) {
		_, srv := stageServer(t)
		stagePost(t, srv, "end", nil, http.StatusNotFound)
	})
	t.Run("race with a supersede", func(t *testing.T) {
		fs, srv := stageServer(t)
		stagePost(t, srv, "begin", nil, http.StatusOK)
		fs.endStageErr = store.ErrStageRunAlreadyClosed
		stagePost(t, srv, "end", nil, http.StatusNotFound)
	})
}

// tokens_available:false is stamped only for harnesses whose transcripts are
// not harvested (and as the literal JSON false with no "tokens" key, never a
// zero); a claude-code run ended without a harness on the wire gets no stamp.
func TestTokensAvailableFollowsTheBeginsHarness(t *testing.T) {
	t.Parallel()
	if raw := beginThenEnd(t, "no-transcript-harness"); !bytes.Contains(raw, []byte(`"tokens_available":false`)) || bytes.Contains(raw, []byte(`"tokens"`)) {
		t.Errorf("non-claude metrics = %s, want the literal tokens_available:false and no tokens key", raw)
	}
	if raw := beginThenEnd(t, "claude-code"); bytes.Contains(raw, []byte("tokens_available")) {
		t.Errorf("claude-code metrics = %s, want no tokens_available stamp", raw)
	}
}

// Replaying a journalled end whose metrics are nil, JSON null or {} must not
// panic on the stamp's map write.
func TestApplyEndStageMarkSurvivesLiteralNullMetrics(t *testing.T) {
	t.Parallel()
	for _, metrics := range [][]byte{nil, []byte("null"), []byte("{}")} {
		fs := newFakeStore()
		fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
		ctx := context.Background()
		if _, err := api.ApplyBeginStageMark(ctx, fs, slog.New(slog.NewTextHandler(io.Discard, nil)), api.BeginStageMark{
			ProjectKey: "proj", ChangeName: "chg", Harness: "no-transcript-harness", SessionToken: "mf-session-token-null-metrics",
			Command: "/flow", Stage: "flow.implement", StartedAt: time.Date(2026, 8, 13, 10, 0, 0, 0, time.UTC),
		}); err != nil {
			t.Fatalf("ApplyBeginStageMark: %v", err)
		}
		if _, err := api.ApplyEndStageMark(ctx, fs, api.EndStageMark{
			ProjectKey: "proj", ChangeName: "chg", Command: "/flow", Stage: "flow.implement",
			EndedAt: time.Date(2026, 8, 13, 10, 5, 0, 0, time.UTC), Outcome: "completed", Metrics: json.RawMessage(metrics),
		}); err != nil {
			t.Fatalf("ApplyEndStageMark(metrics=%s): %v", metrics, err)
		}
		if len(fs.stageRuns) != 1 || !bytes.Contains(fs.stageRuns[0].run.Metrics, []byte(`"tokens_available":false`)) {
			t.Errorf("metrics=%s: stored runs %+v, want one carrying tokens_available:false", metrics, fs.stageRuns)
		}
	}
}

// A begin that closed still-open runs of its session reports them: the apply
// result carries them, the daemon logs a WARN naming them (a nil logger, the
// replay path's shape, must not panic) and the wire answer lists them.
func TestBeginStageReportsSupersededRuns(t *testing.T) {
	t.Parallel()
	superseded := store.SupersededRun{ID: 41, Command: "/flow", Stage: "flow.review", Attempt: 1}
	fs, srv := stageServer(t)
	fs.beginStageSuperseded = []store.SupersededRun{superseded}

	var logBuf bytes.Buffer
	mark := api.BeginStageMark{
		ProjectKey: "proj", ChangeName: "chg", Harness: "claude-code", SessionToken: "ff-session-token-superseded",
		Command: "/flow", Stage: "flow.verify", StartedAt: time.Date(2026, 9, 18, 11, 0, 0, 0, time.UTC),
	}
	result, err := api.ApplyBeginStageMark(context.Background(), fs, slog.New(slog.NewTextHandler(&logBuf, nil)), mark)
	if err != nil {
		t.Fatalf("ApplyBeginStageMark: %v", err)
	}
	if len(result.Superseded) != 1 || result.Superseded[0] != superseded {
		t.Errorf("result.Superseded = %+v, want [%+v]", result.Superseded, superseded)
	}
	if logLine := logBuf.String(); !strings.Contains(logLine, "flow.review") || !strings.Contains(logLine, "level=WARN") {
		t.Errorf("daemon log = %q, want a WARN line naming flow.review", logLine)
	}
	mark.SessionToken = "ff-session-token-superseded-2"
	if _, err := api.ApplyBeginStageMark(context.Background(), fs, nil, mark); err != nil {
		t.Fatalf("ApplyBeginStageMark (nil logger): %v", err)
	}

	var wire struct {
		Superseded []store.SupersededRun `json:"superseded"`
	}
	body := stagePost(t, srv, "begin", map[string]any{"sessionToken": "ff-session-token-wire", "stage": "flow.verify"}, http.StatusOK)
	if err := json.Unmarshal(body, &wire); err != nil || len(wire.Superseded) != 1 || wire.Superseded[0] != superseded {
		t.Errorf("response %s (%v), want the superseded run listed", body, err)
	}
}

// TestChangeFinishedOnCompletedCleanup pins that /flow-interactive's
// completed flow.cleanup mark moves its synthetic change row to FINISHED,
// and that its begin or a stopped end does not.
func TestChangeFinishedOnCompletedCleanup(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"/flow-interactive"} {
		for _, outcome := range []string{"completed", "stopped"} {
			t.Run(command+" "+outcome, func(t *testing.T) {
				t.Parallel()
				fs := newFakeStore()
				fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
				if _, err := api.ApplyBeginStageMark(context.Background(), fs, nil, api.BeginStageMark{
					ProjectKey: "proj", ChangeName: "chg", Harness: "claude-code",
					SessionToken: "fc-session-token-finish", Command: command, Stage: "flow.cleanup",
					StartedAt: time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC),
				}); err != nil {
					t.Fatalf("ApplyBeginStageMark: %v", err)
				}
				if got := fs.changes[changeKey("proj", "chg")].State; got != store.StateStarted {
					t.Fatalf("state after begin = %q, want STARTED", got)
				}
				if _, err := api.ApplyEndStageMark(context.Background(), fs, api.EndStageMark{
					ProjectKey: "proj", ChangeName: "chg", Command: command, Stage: "flow.cleanup",
					EndedAt: time.Date(2026, 10, 29, 12, 5, 0, 0, time.UTC), Outcome: outcome,
				}); err != nil {
					t.Fatalf("ApplyEndStageMark: %v", err)
				}
				want := store.StateStarted
				if outcome == "completed" {
					want = store.StateFinished
				}
				if got := fs.changes[changeKey("proj", "chg")].State; got != want {
					t.Errorf("state = %q, want %q", got, want)
				}
			})
		}
	}
}

// TestApplyBeginStageMarkRefusesRequestOffInteractive pins KAN-1061's
// request tag: only a /flow-interactive begin may carry one, and only a
// positive one; anything else is ErrInvalidMark before the store is
// touched, and an accepted one reaches BeginStage as RequestN.
func TestApplyBeginStageMarkRefusesRequestOffInteractive(t *testing.T) {
	t.Parallel()
	mark := func(command string, request int) api.BeginStageMark {
		return api.BeginStageMark{
			ProjectKey: "proj", ChangeName: "chg", Harness: "claude-code",
			SessionToken: "fi-request-tag-20261030T100000Z", Command: command, Stage: "flow.implement",
			StartedAt: time.Date(2026, 10, 30, 10, 0, 0, 0, time.UTC), Request: &request,
		}
	}
	for name, m := range map[string]api.BeginStageMark{
		"/flow":                   mark("/flow", 3),
		"/flow-interactive zero":  mark("/flow-interactive", 0),
		"/flow-interactive minus": mark("/flow-interactive", -1),
	} {
		t.Run(name, func(t *testing.T) {
			fs := newFakeStore()
			fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
			if _, err := api.ApplyBeginStageMark(context.Background(), fs, nil, m); !errors.Is(err, api.ErrInvalidMark) {
				t.Errorf("ApplyBeginStageMark error = %v, want ErrInvalidMark", err)
			}
			if len(fs.stageRuns) != 0 {
				t.Errorf("store holds %d stage runs, want none for a refused mark", len(fs.stageRuns))
			}
		})
	}

	fs := newFakeStore()
	fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
	if _, err := api.ApplyBeginStageMark(context.Background(), fs, nil, mark("/flow-interactive", 3)); err != nil {
		t.Fatalf("ApplyBeginStageMark /flow-interactive: %v", err)
	}
	if len(fs.stageRuns) != 1 || fs.stageRuns[0].run.RequestN == nil || *fs.stageRuns[0].run.RequestN != 3 {
		t.Fatalf("stage runs = %+v, want one carrying request 3", fs.stageRuns)
	}
}

// A -request begin naming a change the store does not know is refused, naming
// the session's change name, and never bootstraps one; without a request it does.
func TestApplyBeginStageMarkRefusesRequestOnUnknownChange(t *testing.T) {
	t.Parallel()
	request := 130
	mark := api.BeginStageMark{
		ProjectKey: "proj", ChangeName: "chg-r130", Harness: "claude-code",
		SessionToken: "fi-request-unknown-20261129T100000Z", Command: "/flow-interactive", Stage: "flow.land",
		StartedAt: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC), Request: &request,
	}
	fs := newFakeStore()
	_, err := api.ApplyBeginStageMark(context.Background(), fs, nil, mark)
	if !errors.Is(err, api.ErrInvalidMark) || !strings.Contains(err.Error(), "session's change name") {
		t.Fatalf("ApplyBeginStageMark error = %v, want ErrInvalidMark naming the session's change name", err)
	}
	if len(fs.changes) != 0 || len(fs.stageRuns) != 0 {
		t.Fatalf("store holds %d changes, %d stage runs; want none for a refused mark", len(fs.changes), len(fs.stageRuns))
	}

	mark.Request = nil
	mark.Stage = "flow.plan"
	if _, err := api.ApplyBeginStageMark(context.Background(), fs, nil, mark); err != nil {
		t.Fatalf("ApplyBeginStageMark without request: %v", err)
	}
	if got := fs.changes[changeKey("proj", "chg-r130")].UpdatedBy; got != stages.SyntheticChangeUpdatedBy {
		t.Errorf("bootstrapped change updatedBy = %q, want the synthetic sentinel", got)
	}
}

// TestFinishedWriteFailureLeavesCleanupOpen: a failed FINISHED write refuses
// the completed flow.cleanup end and leaves its run open, so the retry works.
func TestFinishedWriteFailureLeavesCleanupOpen(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
	if _, err := api.ApplyBeginStageMark(context.Background(), fs, nil, api.BeginStageMark{
		ProjectKey: "proj", ChangeName: "chg", Harness: "claude-code",
		SessionToken: "fc-session-token-finish", Command: "/flow-interactive", Stage: "flow.cleanup",
		StartedAt: time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatal(err)
	}
	end := api.EndStageMark{ProjectKey: "proj", ChangeName: "chg", Command: "/flow-interactive", Stage: "flow.cleanup",
		EndedAt: time.Date(2026, 10, 29, 12, 5, 0, 0, time.UTC), Outcome: "completed"}
	fs.putErr = errors.New("store down")
	if _, err := api.ApplyEndStageMark(context.Background(), fs, end); err == nil {
		t.Fatal("end succeeded with the FINISHED write failing")
	}
	fs.putErr = nil
	if _, err := api.ApplyEndStageMark(context.Background(), fs, end); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if got := fs.changes[changeKey("proj", "chg")].State; got != store.StateFinished {
		t.Errorf("state = %q, want FINISHED", got)
	}
}

// stageCompletedAnswer GETs the stage-completed route and decodes it.
func stageCompletedAnswer(t *testing.T, base, project, change, stage string) bool {
	t.Helper()
	status, _, body := doRequest(t, http.MethodGet,
		base+"/api/v1/stages/"+project+"/"+change+"/"+stage+"/completed", nil)
	if status != http.StatusOK {
		t.Fatalf("GET completed status %d, body %s", status, body)
	}
	var out struct{ Completed bool }
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return out.Completed
}

// TestStageCompletedRoute pins the route's answers: false when the store
// reports no completed run of the stage, true when it does, scoped to the
// stage named in the path, and a store failure is a 5xx, never a false.
func TestStageCompletedRoute(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.stageCompletedKeys = map[string]bool{"flow.self-review": true}
	ts := newTestServer(t, fs)

	if !stageCompletedAnswer(t, ts.URL, "proj", "kan-1073", "flow.self-review") {
		t.Error("completed = false for a stage the store reports completed")
	}
	if stageCompletedAnswer(t, ts.URL, "proj", "kan-1073", "flow.verify") {
		t.Error("completed = true for a stage the store does not report completed")
	}

	failing := newFakeStore()
	failing.stageCompletedErr = errors.New("store exploded")
	status, _, body := doRequest(t, http.MethodGet,
		newTestServer(t, failing).URL+"/api/v1/stages/proj/kan-1073/flow.self-review/completed", nil)
	if status < 500 {
		t.Errorf("store failure status %d, body %s; want 5xx", status, body)
	}
}
