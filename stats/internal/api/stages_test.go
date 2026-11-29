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
	"net/http/httptest"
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

// BeginStage looks the owning change up by its public identity -- exactly
// as store.Store.BeginStage does via its INSERT ... SELECT -- and reports
// store.ErrChangeNotFound when no such change is registered in f.changes,
// so stageHandler.begin's synthetic-change bootstrap has something real to
// react to.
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

// deepMergeJSON merges patch into base recursively -- a JSON object at a
// shared key merges key by key at every depth, and any other value type
// simply replaces what was there -- mirroring jsonb_deep_merge
// (0003_stage_runs.sql) closely enough for this fake's purposes: this
// package's tests assert on merge outcomes, not on the SQL function
// itself, which internal/store's own tests already pin directly.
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

func newStageTestServer(t *testing.T, fs *fakeStore) *httptest.Server {
	t.Helper()
	cfg := config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}
	srv, err := api.New(cfg, fs, fs, fs, fs, nil)
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	return httptest.NewServer(srv.Handler())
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

// --- begin ---

// TestStageBeginRecordsIdentityAndInstant pins that a begin mark, once
// accepted, is recorded against the store carrying exactly the identity
// and start instant the request named -- command, stage, harness, session
// id and started-at -- not merely that the request "succeeded".
func TestStageBeginRecordsIdentityAndInstant(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
	srv := newStageTestServer(t, fs)
	defer srv.Close()

	session := "sess-1"
	req := map[string]any{
		"projectKey":   "proj",
		"changeName":   "chg",
		"harness":      "claude-code",
		"sessionId":    session,
		"sessionToken": "mf-session-token-identity",
		"command":      "/flow",
		"stage":        "flow.implement",
		"startedAt":    "2026-08-13T10:00:00Z",
	}
	resp, body := postJSON(t, srv.URL+"/api/v1/stages/begin", req)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", resp.StatusCode, body)
	}

	if len(fs.stageRuns) != 1 {
		t.Fatalf("len(stageRuns) = %d, want 1", len(fs.stageRuns))
	}
	run := fs.stageRuns[0].run
	if run.Command != "/flow" {
		t.Errorf("Command = %q, want /flow", run.Command)
	}
	if run.Stage != "flow.implement" {
		t.Errorf("Stage = %q, want %q", run.Stage, "flow.implement")
	}
	if run.Harness != "claude-code" {
		t.Errorf("Harness = %q, want claude-code", run.Harness)
	}
	if run.SessionID == nil || *run.SessionID != session {
		t.Errorf("SessionID = %v, want %q", run.SessionID, session)
	}
	if run.SessionToken == nil || *run.SessionToken != "mf-session-token-identity" {
		t.Errorf("SessionToken = %v, want %q", run.SessionToken, "mf-session-token-identity")
	}
	wantStart, _ := time.Parse(time.RFC3339, "2026-08-13T10:00:00Z")
	if !run.StartedAt.Equal(wantStart) {
		t.Errorf("StartedAt = %v, want %v", run.StartedAt, wantStart)
	}
	if run.Attempt != 1 {
		t.Errorf("Attempt = %d, want 1", run.Attempt)
	}

	var decoded struct {
		StageRunID int64 `json:"stageRunId"`
		Attempt    int   `json:"attempt"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if decoded.StageRunID != run.ID || decoded.Attempt != 1 {
		t.Errorf("response = %+v, want StageRunID=%d Attempt=1", decoded, run.ID)
	}
}

// TestStageBeginRejectsUndocumentedStage is the server-side half of
// task 8's rejection requirement: even though the CLI validates first
// (cmd/flow/stage_test.go), the daemon itself must never persist a
// stage name absent from internal/stages' documented table.
func TestStageBeginRejectsUndocumentedStage(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
	srv := newStageTestServer(t, fs)
	defer srv.Close()

	req := map[string]any{
		"projectKey": "proj",
		"changeName": "chg",
		"harness":    "claude-code",
		"command":    "/flow",
		"stage":      "a stage nobody documented",
		"startedAt":  "2026-08-13T10:00:00Z",
	}
	resp, body := postJSON(t, srv.URL+"/api/v1/stages/begin", req)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body: %s", resp.StatusCode, body)
	}
	if len(fs.stageRuns) != 0 {
		t.Errorf("len(stageRuns) = %d, want 0 -- an undocumented stage must never be recorded", len(fs.stageRuns))
	}
}

// TestStageBeginRejectsInvalidSessionToken is the server-side half of KAN-172,
// task 1's sessionToken rejection: even though the CLI validates first
// (cmd/flow/stage_test.go's own identical cases), the daemon itself
// must never persist a sessionToken that cannot identify anything, and must
// answer 400 carrying the reason -- not mapStoreError's generic 500,
// which would swallow it (api.ErrInvalidSessionToken's own doc comment). Each
// case is the shape design.md names: a missing sessionToken, and the three
// shell-substitution shapes that would be recorded identically by every
// caller (`$(...)`, a backtick, and `$VAR`).
func TestStageBeginRejectsInvalidSessionToken(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		sessionToken any // nil omits the field entirely, pinning the "missing" case
	}{
		{"missing", nil},
		{"command substitution", "mf-$(date +%s)-$$"},
		{"backtick", "mf-`date +%s`"},
		{"shell variable", "mf-$SESSION_ID"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs := newFakeStore()
			fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
			srv := newStageTestServer(t, fs)
			defer srv.Close()

			req := map[string]any{
				"projectKey": "proj",
				"changeName": "chg",
				"harness":    "claude-code",
				"command":    "/flow",
				"stage":      "flow.implement",
				"startedAt":  "2026-08-13T10:00:00Z",
			}
			if tc.sessionToken != nil {
				req["sessionToken"] = tc.sessionToken
			}

			resp, body := postJSON(t, srv.URL+"/api/v1/stages/begin", req)
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body: %s", resp.StatusCode, body)
			}
			if len(fs.stageRuns) != 0 {
				t.Errorf("len(stageRuns) = %d, want 0 -- an invalid sessionToken must never be recorded", len(fs.stageRuns))
			}
		})
	}
}

// TestMarkForUnknownChangeIsStored pins design.md's "a mark for an unknown
// change is stored, not dropped": a begin mark naming a change the store
// has never heard of is recorded against a synthetic change row for the
// project, rather than refused.
func TestMarkForUnknownChangeIsStored(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	// Deliberately no pre-registered change for "proj"/"chg-nobody-made".
	srv := newStageTestServer(t, fs)
	defer srv.Close()

	req := map[string]any{
		"projectKey":       "proj",
		"mainCheckoutPath": "/repo/proj",
		"changeName":       "chg-nobody-made",
		"harness":          "claude-code",
		"sessionToken":     "mf-session-token-unknown-change",
		"command":          "/flow",
		"stage":            "flow.implement",
		"startedAt":        "2026-08-13T10:00:00Z",
	}
	resp, body := postJSON(t, srv.URL+"/api/v1/stages/begin", req)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (a mark for an unknown change must be stored, not refused); body: %s", resp.StatusCode, body)
	}

	change, ok := fs.changes[changeKey("proj", "chg-nobody-made")]
	if !ok {
		t.Fatal("no synthetic change row was created for the unknown change")
	}
	if change.State != store.StateStarted {
		t.Errorf("synthetic change state = %q, want STARTED", change.State)
	}
	if change.UpdatedBy == "" || change.UpdatedBy == "tester" {
		t.Errorf("synthetic change UpdatedBy = %q, want a value marking it as synthetic", change.UpdatedBy)
	}

	if len(fs.stageRuns) != 1 {
		t.Fatalf("len(stageRuns) = %d, want 1 -- the mark itself must still be recorded", len(fs.stageRuns))
	}
	if fs.stageRuns[0].changeName != "chg-nobody-made" {
		t.Errorf("recorded stage run's change = %q, want chg-nobody-made", fs.stageRuns[0].changeName)
	}
}

// --- end ---

// TestStageEndRecordsOutcomeAndMetrics pins that ending a stage records
// the end instant and outcome on the run `begin` opened, and that metrics
// passed alongside are merged into its metrics bag rather than replacing
// it -- a second end call's metrics must not erase what a first call (or
// a concurrent harvester merge) already wrote.
func TestStageEndRecordsOutcomeAndMetrics(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
	srv := newStageTestServer(t, fs)
	defer srv.Close()

	beginReq := map[string]any{
		"projectKey":   "proj",
		"changeName":   "chg",
		"harness":      "claude-code",
		"sessionToken": "mf-session-token-end-metrics",
		"command":      "/flow",
		"stage":        "flow.implement",
		"startedAt":    "2026-08-13T10:00:00Z",
	}
	if resp, body := postJSON(t, srv.URL+"/api/v1/stages/begin", beginReq); resp.StatusCode != http.StatusOK {
		t.Fatalf("begin: status = %d; body: %s", resp.StatusCode, body)
	}

	// Seed a sibling metrics key the way a harvester merge would, before
	// `end` runs -- MergeMetrics' deep-merge guarantee is what this test
	// actually exercises: `end`'s own outcome-adjacent metrics must not
	// erase it.
	if err := fs.MergeMetrics(context.Background(), fs.stageRuns[0].run.ID, json.RawMessage(`{"tokens":{"input":100}}`)); err != nil {
		t.Fatalf("seed metrics: %v", err)
	}

	endReq := map[string]any{
		"projectKey": "proj",
		"changeName": "chg",
		"command":    "/flow",
		"stage":      "flow.implement",
		"endedAt":    "2026-08-13T10:05:00Z",
		"outcome":    "completed",
		"metrics":    json.RawMessage(`{"fix_rounds":2,"tokens":{"output":50}}`),
	}
	resp, body := postJSON(t, srv.URL+"/api/v1/stages/end", endReq)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("end: status = %d, want 200; body: %s", resp.StatusCode, body)
	}

	if len(fs.stageRuns) != 1 {
		t.Fatalf("len(stageRuns) = %d, want 1", len(fs.stageRuns))
	}
	run := fs.stageRuns[0].run
	if run.EndedAt == nil {
		t.Fatal("EndedAt is nil, want the end instant recorded")
	}
	wantEnd, _ := time.Parse(time.RFC3339, "2026-08-13T10:05:00Z")
	if !run.EndedAt.Equal(wantEnd) {
		t.Errorf("EndedAt = %v, want %v", *run.EndedAt, wantEnd)
	}
	if run.Outcome == nil || *run.Outcome != "completed" {
		t.Errorf("Outcome = %v, want completed", run.Outcome)
	}

	var metrics map[string]any
	if err := json.Unmarshal(run.Metrics, &metrics); err != nil {
		t.Fatalf("decode metrics: %v", err)
	}
	if metrics["fix_rounds"] != float64(2) {
		t.Errorf(`metrics["fix_rounds"] = %v, want 2`, metrics["fix_rounds"])
	}
	tokens, ok := metrics["tokens"].(map[string]any)
	if !ok {
		t.Fatalf("metrics[tokens] = %v, want an object", metrics["tokens"])
	}
	if tokens["input"] != float64(100) {
		t.Errorf(`the harvester-seeded tokens.input key was destroyed by end's merge: got %v, want 100 -- MergeMetrics must merge recursively, never replace the "tokens" object wholesale`, tokens["input"])
	}
	if tokens["output"] != float64(50) {
		t.Errorf(`metrics.tokens.output = %v, want 50`, tokens["output"])
	}
}

// TestStageEndClosesHighestOpenAttempt pins findOpenStageRun's tie-break
// (stages.go: `ORDER BY attempt DESC LIMIT 1`) directly: when two attempts
// for the same (project, change, command, stage) triple are open at once
// -- design.md's "A replayed begin mark can open a second attempt" records
// exactly this path, a `stage begin` that times out client-side after
// committing, is journalled, and replayed, opening a genuine second
// attempt -- `stage end` must close the higher-numbered attempt. This test
// deliberately gives the two begins distinct session tokens: a real replay
// carries the *same* token as the attempt it replays, and
// store.insertStageRunAndSupersede would then close the earlier attempt
// itself, at begin time, before `stage end` is ever called (see
// stageruns_test.go's TestBeginStageSupersedesAnOpenRunStartedAtTheSameInstant
// for that path). Distinct tokens keep both attempts open against this
// test's fakeStore -- which implements no supersede logic at all -- so
// this test can pin findOpenStageRun's own tie-break in isolation. Closing
// the wrong one would attribute that end's outcome and metrics to an
// attempt no live session is actually writing to.
func TestStageEndClosesHighestOpenAttempt(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
	srv := newStageTestServer(t, fs)
	defer srv.Close()

	beginReq := map[string]any{
		"projectKey": "proj",
		"changeName": "chg",
		"harness":    "claude-code",
		"command":    "/flow",
		"stage":      "flow.implement",
	}

	// A normal begin -- attempt 1.
	beginReq["startedAt"] = "2026-08-13T10:00:00Z"
	beginReq["sessionToken"] = "mf-session-token-highest-attempt-1"
	if resp, body := postJSON(t, srv.URL+"/api/v1/stages/begin", beginReq); resp.StatusCode != http.StatusOK {
		t.Fatalf("first begin: status = %d; body: %s", resp.StatusCode, body)
	}

	// A second begin for the identical triple, simulating a replayed begin
	// mark -- BeginStage has no idempotency key, so this genuinely opens a
	// second attempt exactly as design.md describes.
	beginReq["startedAt"] = "2026-08-13T10:01:00Z"
	beginReq["sessionToken"] = "mf-session-token-highest-attempt-2"
	if resp, body := postJSON(t, srv.URL+"/api/v1/stages/begin", beginReq); resp.StatusCode != http.StatusOK {
		t.Fatalf("second (replayed) begin: status = %d; body: %s", resp.StatusCode, body)
	}

	if len(fs.stageRuns) != 2 {
		t.Fatalf("len(stageRuns) = %d, want 2 open attempts", len(fs.stageRuns))
	}
	if fs.stageRuns[0].run.Attempt != 1 || fs.stageRuns[1].run.Attempt != 2 {
		t.Fatalf("attempts = %d, %d; want 1, 2", fs.stageRuns[0].run.Attempt, fs.stageRuns[1].run.Attempt)
	}

	endReq := map[string]any{
		"projectKey": "proj",
		"changeName": "chg",
		"command":    "/flow",
		"stage":      "flow.implement",
		"endedAt":    "2026-08-13T10:05:00Z",
		"outcome":    "completed",
	}
	if resp, body := postJSON(t, srv.URL+"/api/v1/stages/end", endReq); resp.StatusCode != http.StatusOK {
		t.Fatalf("end: status = %d, want 200; body: %s", resp.StatusCode, body)
	}

	attempt1 := fs.stageRuns[0].run
	attempt2 := fs.stageRuns[1].run
	if attempt1.EndedAt != nil {
		t.Errorf("attempt 1 (the orphan) was closed by end; findOpenStageRun must resolve to the higher attempt only -- EndedAt = %v", *attempt1.EndedAt)
	}
	if attempt2.EndedAt == nil {
		t.Fatal("attempt 2 (the live one) was not closed by end -- EndedAt is nil")
	}
	if attempt2.Outcome == nil || *attempt2.Outcome != "completed" {
		t.Errorf("attempt 2's Outcome = %v, want completed", attempt2.Outcome)
	}
}

// TestStageEndClosesTheRunCarryingItsToken pins that two sessions inside the
// same (change, command, stage) close their own runs: an end carrying a
// session token closes the open run begun under that token, never the other
// session's higher attempt, and a token no open run carries falls back to the
// highest open attempt.
func TestStageEndClosesTheRunCarryingItsToken(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
	srv := newStageTestServer(t, fs)
	defer srv.Close()

	for i, token := range []string{"cc-s-a", "cc-s-b"} {
		begin := map[string]any{
			"projectKey": "proj", "changeName": "chg", "harness": "claude-code",
			"command": "/flow-interactive", "stage": "flow.verify",
			"startedAt": fmt.Sprintf("2026-08-13T10:0%d:00Z", i), "sessionToken": token,
		}
		if resp, body := postJSON(t, srv.URL+"/api/v1/stages/begin", begin); resp.StatusCode != http.StatusOK {
			t.Fatalf("begin %s: status = %d; body: %s", token, resp.StatusCode, body)
		}
	}
	end := func(token, outcome string) {
		t.Helper()
		req := map[string]any{
			"projectKey": "proj", "changeName": "chg", "command": "/flow-interactive", "stage": "flow.verify",
			"endedAt": "2026-08-13T10:05:00Z", "outcome": outcome, "sessionToken": token,
		}
		if resp, body := postJSON(t, srv.URL+"/api/v1/stages/end", req); resp.StatusCode != http.StatusOK {
			t.Fatalf("end %s: status = %d; body: %s", token, resp.StatusCode, body)
		}
	}
	runA, runB := &fs.stageRuns[0].run, &fs.stageRuns[1].run

	end("cc-s-a", "completed")
	if runA.EndedAt == nil || runB.EndedAt != nil {
		t.Fatalf("end under token A: A ended %v, B ended %v; want A closed, B open", runA.EndedAt, runB.EndedAt)
	}
	end("cc-s-unknown", "failed")
	if runB.EndedAt == nil || *runB.Outcome != "failed" || *runA.Outcome != "completed" {
		t.Fatalf("unmatched token: A %v, B %v; want B closed failed by the fallback, A still completed", runA.Outcome, runB.Outcome)
	}
}

// TestStageEndWithARequestClosesThatRequestsRun pins that an end carrying a
// request closes the open run of that request even when another request's
// run, begun later under the same token, is open in the same stage.
func TestStageEndWithARequestClosesThatRequestsRun(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
	srv := newStageTestServer(t, fs)
	defer srv.Close()

	for i, n := range []int{137, 138} {
		begin := map[string]any{
			"projectKey": "proj", "changeName": "chg", "harness": "claude-code",
			"command": "/flow-interactive", "stage": "flow.implement",
			"startedAt": fmt.Sprintf("2026-11-28T12:0%d:00Z", i), "sessionToken": "cc-s-main", "request": n,
		}
		if resp, body := postJSON(t, srv.URL+"/api/v1/stages/begin", begin); resp.StatusCode != http.StatusOK {
			t.Fatalf("begin %d: status = %d; body: %s", n, resp.StatusCode, body)
		}
	}
	req := map[string]any{
		"projectKey": "proj", "changeName": "chg", "command": "/flow-interactive", "stage": "flow.implement",
		"endedAt": "2026-11-28T12:05:00Z", "outcome": "completed", "sessionToken": "cc-s-main", "request": 137,
	}
	if resp, body := postJSON(t, srv.URL+"/api/v1/stages/end", req); resp.StatusCode != http.StatusOK {
		t.Fatalf("end: status = %d; body: %s", resp.StatusCode, body)
	}
	run137, run138 := &fs.stageRuns[0].run, &fs.stageRuns[1].run
	if run137.EndedAt == nil || run138.EndedAt != nil {
		t.Fatalf("end -request 137: 137 ended %v, 138 ended %v; want 137 closed, 138 open", run137.EndedAt, run138.EndedAt)
	}
}

// TestStageEndWithNoOpenRunIsNotFound pins that `end` reports a clear
// not-found rather than silently succeeding, or panicking, when no
// matching stage run is currently open.
func TestStageEndWithNoOpenRunIsNotFound(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
	srv := newStageTestServer(t, fs)
	defer srv.Close()

	endReq := map[string]any{
		"projectKey": "proj",
		"changeName": "chg",
		"command":    "/flow",
		"stage":      "flow.implement",
		"outcome":    "completed",
	}
	resp, body := postJSON(t, srv.URL+"/api/v1/stages/end", endReq)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body: %s", resp.StatusCode, body)
	}
}

// TestStageEndRaceWithASupersedeIsReportedAsNoOpenRun is fix round 4's F9,
// pinned at ApplyEndStageMark's own translation: an end mark whose target
// run was closed by a concurrent supersede in the gap between
// findOpenStageRun's lookup and this call's own EndStage write must be
// reported as the definitive refusal ErrNoOpenStageRun (404), never as
// success -- design.md's end-mark-cannot-resurrect. This fakeStore has no
// real transaction to race, so the gap is simulated directly: EndStage is
// made to answer exactly as store.EndStage itself now does when it finds
// the row already closed, store.ErrStageRunAlreadyClosed, and what this
// test actually pins is ApplyEndStageMark's translation of that into
// ErrNoOpenStageRun rather than a raw, unmapped failure.
func TestStageEndRaceWithASupersedeIsReportedAsNoOpenRun(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
	srv := newStageTestServer(t, fs)
	defer srv.Close()

	beginReq := map[string]any{
		"projectKey":   "proj",
		"changeName":   "chg",
		"harness":      "claude-code",
		"command":      "/flow",
		"stage":        "flow.implement",
		"startedAt":    "2026-08-13T10:00:00Z",
		"sessionToken": "mf-session-token-race-with-supersede",
	}
	if resp, body := postJSON(t, srv.URL+"/api/v1/stages/begin", beginReq); resp.StatusCode != http.StatusOK {
		t.Fatalf("begin: status = %d; body: %s", resp.StatusCode, body)
	}

	// A concurrent supersede lands between findOpenStageRun's lookup and
	// this end mark's own EndStage write.
	fs.endStageErr = store.ErrStageRunAlreadyClosed

	endReq := map[string]any{
		"projectKey": "proj",
		"changeName": "chg",
		"command":    "/flow",
		"stage":      "flow.implement",
		"endedAt":    "2026-08-13T10:05:00Z",
		"outcome":    "completed",
	}
	resp, body := postJSON(t, srv.URL+"/api/v1/stages/end", endReq)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (ErrNoOpenStageRun, not success or a raw store error); body: %s", resp.StatusCode, body)
	}
}

// --- stage end: token unavailability, derived from the recorded harness ---

// beginThenEnd runs a full begin/end round trip against srv: a begin mark
// carrying harness, followed by an end mark carrying no harness at all --
// the wire shape design.md's own canonical example
// (`flow stage end --change ... --outcome completed`) uses, and the only
// shape `stage end` has sent since task 10's post-commit review (finding
// F1; cmd/flow/stage.go no longer has a -harness flag on `stage end`).
func beginThenEnd(t *testing.T, srv *httptest.Server, harness string) {
	t.Helper()

	beginReq := map[string]any{
		"projectKey":   "proj",
		"changeName":   "chg",
		"harness":      harness,
		"sessionToken": "mf-session-token-" + harness,
		"command":      "/flow",
		"stage":        "flow.implement",
		"startedAt":    "2026-08-13T10:00:00Z",
	}
	if resp, body := postJSON(t, srv.URL+"/api/v1/stages/begin", beginReq); resp.StatusCode != http.StatusOK {
		t.Fatalf("begin: status = %d; body: %s", resp.StatusCode, body)
	}

	endReq := map[string]any{
		"projectKey": "proj",
		"changeName": "chg",
		"command":    "/flow",
		"stage":      "flow.implement",
		"endedAt":    "2026-08-13T10:05:00Z",
		"outcome":    "completed",
	}
	if resp, body := postJSON(t, srv.URL+"/api/v1/stages/end", endReq); resp.StatusCode != http.StatusOK {
		t.Fatalf("end: status = %d, want 200; body: %s", resp.StatusCode, body)
	}
}

// TestNonClaudeHarnessMarksTokensUnavailable pins that a stage run begun
// under any harness but "claude-code" has its metrics.tokens_available
// set to the JSON boolean false once it ends -- design.md's "An
// unavailable metric is recorded as unavailable": a harness with no
// machine-readable transcript can never have its token metrics harvested,
// so `stage end` says so explicitly rather than leaving the field
// silently absent and indistinguishable from "not harvested yet".
//
// The end mark here carries no harness of its own (see beginThenEnd's own
// doc comment) -- the flag is derived entirely from what `stage begin`
// already recorded, which is the fix for finding F1.
func TestNonClaudeHarnessMarksTokensUnavailable(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
	srv := newStageTestServer(t, fs)
	defer srv.Close()

	beginThenEnd(t, srv, "no-transcript-harness")

	if len(fs.stageRuns) != 1 {
		t.Fatalf("len(stageRuns) = %d, want 1", len(fs.stageRuns))
	}
	var metrics map[string]any
	if err := json.Unmarshal(fs.stageRuns[0].run.Metrics, &metrics); err != nil {
		t.Fatalf("decode metrics: %v", err)
	}
	available, present := metrics["tokens_available"]
	if !present {
		t.Fatalf("metrics did not carry tokens_available for a non-claude-code harness: %s", fs.stageRuns[0].run.Metrics)
	}
	if b, ok := available.(bool); !ok || b != false {
		t.Errorf("metrics.tokens_available = %#v (%T), want the JSON boolean false", available, available)
	}
}

// TestClaudeCodeHarnessEndedWithoutHarnessIsNotMarkedUnavailable is
// finding F1's own regression test: a genuine claude-code stage run ended
// exactly the way design.md's canonical example ends one -- no -harness
// flag, no harness field on the wire at all -- must not be marked
// tokens_available: false. The flag must come from what `stage begin`
// recorded (harness: "claude-code"), never from anything the end mark
// itself does or does not carry.
//
// Mutation check: reverting ApplyEndStageMark to resolve tokens_available
// from a freshly-resolved value instead of openRun.Harness makes this
// test fail while TestNonClaudeHarnessMarksTokensUnavailable stays green
// -- confirmed locally -- which is exactly the false-negative finding F1
// reported: a measured run marked unavailable.
func TestClaudeCodeHarnessEndedWithoutHarnessIsNotMarkedUnavailable(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
	srv := newStageTestServer(t, fs)
	defer srv.Close()

	beginThenEnd(t, srv, "claude-code")

	if len(fs.stageRuns) != 1 {
		t.Fatalf("len(stageRuns) = %d, want 1", len(fs.stageRuns))
	}
	var metrics map[string]any
	if len(fs.stageRuns[0].run.Metrics) > 0 {
		if err := json.Unmarshal(fs.stageRuns[0].run.Metrics, &metrics); err != nil {
			t.Fatalf("decode metrics: %v", err)
		}
	}
	if _, present := metrics["tokens_available"]; present {
		t.Errorf("metrics carried tokens_available for a claude-code harness ended without one: %v", metrics["tokens_available"])
	}
}

// TestUnavailableIsNeverWrittenAsZero pins the shape design.md's
// absence-is-not-a-value rule requires: a non-claude-code harness's ended
// stage run carries tokens_available: false and nothing else that could
// be misread as a measured value -- in particular, no "tokens" key at all
// (which would invite a reader to see {"tokens":{"input":0}} rather than
// "not measured"), and tokens_available itself is the JSON boolean false,
// never the number 0 (which a looser round-trip could otherwise hide).
func TestUnavailableIsNeverWrittenAsZero(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
	srv := newStageTestServer(t, fs)
	defer srv.Close()

	beginThenEnd(t, srv, "no-transcript-harness")

	if len(fs.stageRuns) != 1 {
		t.Fatalf("len(stageRuns) = %d, want 1", len(fs.stageRuns))
	}
	raw := fs.stageRuns[0].run.Metrics

	// The exact bytes matter here, not just the decoded shape: this
	// asserts the stored encoding is the literal token `false`, not `0`
	// or `"false"`, which a looser round-trip through map[string]any
	// could otherwise hide.
	if !bytes.Contains(raw, []byte(`"tokens_available":false`)) {
		t.Fatalf("stored metrics do not carry the literal `\"tokens_available\":false`: %s", raw)
	}

	var metrics map[string]any
	if err := json.Unmarshal(raw, &metrics); err != nil {
		t.Fatalf("decode metrics: %v", err)
	}
	if _, present := metrics["tokens"]; present {
		t.Errorf("metrics carried a \"tokens\" key for an unavailable harness: %v", metrics["tokens"])
	}
}

// TestApplyEndStageMarkSurvivesLiteralNullMetrics is the regression test
// for a startup panic reconciling an on-disk journal entry whose recorded
// metrics were the literal JSON `null`: json.Unmarshal into a map
// pointer sets the map itself to nil for that input, so the unguarded
// `patch["tokens_available"] = ...` assignment that followed panicked
// with "assignment to entry in nil map" the moment flowd's journal
// replay (internal/reconcile) reached such an entry -- reproduced here
// against ApplyEndStageMark directly, the same call reconcile makes, for
// every metrics shape that must not panic.
func TestApplyEndStageMarkSurvivesLiteralNullMetrics(t *testing.T) {
	t.Parallel()
	for _, metrics := range [][]byte{nil, []byte("null"), []byte("{}")} {
		fs := newFakeStore()
		fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
		ctx := context.Background()

		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		if _, err := api.ApplyBeginStageMark(ctx, fs, logger, api.BeginStageMark{
			ProjectKey:   "proj",
			ChangeName:   "chg",
			Harness:      "no-transcript-harness",
			SessionToken: "mf-session-token-null-metrics",
			Command:      "/flow",
			Stage:        "flow.implement",
			StartedAt:    time.Date(2026, 8, 13, 10, 0, 0, 0, time.UTC),
		}); err != nil {
			t.Fatalf("ApplyBeginStageMark: %v", err)
		}

		if _, err := api.ApplyEndStageMark(ctx, fs, api.EndStageMark{
			ProjectKey: "proj",
			ChangeName: "chg",
			Command:    "/flow",
			Stage:      "flow.implement",
			EndedAt:    time.Date(2026, 8, 13, 10, 5, 0, 0, time.UTC),
			Outcome:    "completed",
			Metrics:    json.RawMessage(metrics),
		}); err != nil {
			t.Fatalf("ApplyEndStageMark(metrics=%s): %v", metrics, err)
		}

		if len(fs.stageRuns) != 1 {
			t.Fatalf("metrics=%s: len(stageRuns) = %d, want 1", metrics, len(fs.stageRuns))
		}
		if !bytes.Contains(fs.stageRuns[0].run.Metrics, []byte(`"tokens_available":false`)) {
			t.Errorf("metrics=%s: stored metrics = %s, want it to carry \"tokens_available\":false", metrics, fs.stageRuns[0].run.Metrics)
		}
	}
}

// TestApplyEndStageMarkTokensAvailableFollowsHarvestedHarnesses pins the
// kan-479 set semantics: tokens_available: false is stamped only for
// harnesses whose transcripts internal/harvest does NOT read: claude-code
// is harvested, while a harness with no transcript at all
// (no-transcript-harness) keeps the honest stamp.
func TestApplyEndStageMarkTokensAvailableFollowsHarvestedHarnesses(t *testing.T) {
	t.Parallel()
	t.Run("claude-code gets no stamp", func(t *testing.T) {
		fs := newFakeStore()
		fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
		srv := newStageTestServer(t, fs)
		defer srv.Close()

		beginThenEnd(t, srv, "claude-code")

		var metrics map[string]any
		if len(fs.stageRuns[0].run.Metrics) > 0 {
			if err := json.Unmarshal(fs.stageRuns[0].run.Metrics, &metrics); err != nil {
				t.Fatalf("decode metrics: %v", err)
			}
		}
		if _, present := metrics["tokens_available"]; present {
			t.Errorf("metrics carried tokens_available for a claude-code run: %v", metrics["tokens_available"])
		}
	})

	t.Run("no-transcript harness still gets the stamp", func(t *testing.T) {
		fs := newFakeStore()
		fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
		srv := newStageTestServer(t, fs)
		defer srv.Close()

		beginThenEnd(t, srv, "no-transcript-harness")

		var metrics map[string]any
		if err := json.Unmarshal(fs.stageRuns[0].run.Metrics, &metrics); err != nil {
			t.Fatalf("decode metrics: %v", err)
		}
		available, present := metrics["tokens_available"]
		if !present {
			t.Fatalf("metrics carried no tokens_available for a no-transcript-harness run: %s", fs.stageRuns[0].run.Metrics)
		}
		if b, isBool := available.(bool); !isBool || b != false {
			t.Errorf("metrics.tokens_available = %#v, want the JSON boolean false", available)
		}
	})
}

func TestStageBeginWithJiraKeyRecordsAPlanSession(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	srv := newStageTestServer(t, fs)
	defer srv.Close()

	req := map[string]any{
		"projectKey":       "proj",
		"mainCheckoutPath": "/tmp/proj",
		"jiraKey":          "KAN-900",
		"harness":          "claude-code",
		"sessionToken":     "fp-plan-identity",
		"command":          "/flow-plan",
		"stage":            "plan.session",
		"startedAt":        "2026-09-01T10:00:00Z",
	}
	resp, body := postJSON(t, srv.URL+"/api/v1/stages/begin", req)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", resp.StatusCode, body)
	}
	if len(fs.stageRuns) != 1 {
		t.Fatalf("len(stageRuns) = %d, want 1", len(fs.stageRuns))
	}
	if fs.stageRuns[0].jiraKey != "KAN-900" || fs.stageRuns[0].changeName != "" {
		t.Errorf("recorded (jiraKey, changeName) = (%q, %q), want (KAN-900, \"\")", fs.stageRuns[0].jiraKey, fs.stageRuns[0].changeName)
	}
	if len(fs.changes) != 0 {
		t.Errorf("a plan session bootstrapped %d synthetic change(s), want none", len(fs.changes))
	}
}

func TestStageBeginRejectsJiraKeyOutsidePlanSession(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	srv := newStageTestServer(t, fs)
	defer srv.Close()
	req := map[string]any{
		"projectKey": "proj", "jiraKey": "KAN-900", "harness": "claude-code",
		"sessionToken": "mf-x", "command": "/flow", "stage": "flow.plan", "startedAt": "2026-09-01T10:00:00Z",
	}
	resp, _ := postJSON(t, srv.URL+"/api/v1/stages/begin", req)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
}

func TestStageEndWithJiraKeyClosesThePlanSession(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	srv := newStageTestServer(t, fs)
	defer srv.Close()
	begin := map[string]any{
		"projectKey": "proj", "mainCheckoutPath": "/tmp/proj", "jiraKey": "KAN-900", "harness": "claude-code",
		"sessionToken": "fp-plan-end", "command": "/flow-plan", "stage": "plan.session", "startedAt": "2026-09-01T10:00:00Z",
	}
	if resp, body := postJSON(t, srv.URL+"/api/v1/stages/begin", begin); resp.StatusCode != http.StatusOK {
		t.Fatalf("begin status = %d; body: %s", resp.StatusCode, body)
	}
	end := map[string]any{
		"projectKey": "proj", "jiraKey": "KAN-900", "command": "/flow-plan", "stage": "plan.session",
		"endedAt": "2026-09-01T10:30:00Z", "outcome": "staged",
	}
	resp, body := postJSON(t, srv.URL+"/api/v1/stages/end", end)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("end status = %d; body: %s", resp.StatusCode, body)
	}
	if fs.stageRuns[0].run.EndedAt == nil || fs.stageRuns[0].run.Outcome == nil || *fs.stageRuns[0].run.Outcome != "staged" {
		t.Errorf("plan session not closed: %+v", fs.stageRuns[0].run)
	}
}

func TestStageEndRejectsJiraKeyOutsidePlanSession(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	srv := newStageTestServer(t, fs)
	defer srv.Close()
	req := map[string]any{
		"projectKey": "proj", "jiraKey": "KAN-900", "command": "/flow", "stage": "flow.plan",
		"endedAt": "2026-09-01T10:30:00Z", "outcome": "completed",
	}
	resp, _ := postJSON(t, srv.URL+"/api/v1/stages/end", req)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
}

// TestApplyBeginStageMarkCarriesSupersededRuns pins KAN-618's daemon-side
// warning: when the store reports that a begin closed still-open runs of
// the same session, the apply result carries them and the daemon logs a
// warning naming what was closed -- the marking slip surfaced at write
// time, not left for a deferred pass to explain. A nil logger (the
// reconcile replay path's legitimate shape) must not panic.
func TestApplyBeginStageMarkCarriesSupersededRuns(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
	fs.beginStageSuperseded = []store.SupersededRun{
		{ID: 41, Command: "/flow", Stage: "flow.review", Attempt: 1},
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))

	result, err := api.ApplyBeginStageMark(context.Background(), fs, logger, api.BeginStageMark{
		ProjectKey:   "proj",
		ChangeName:   "chg",
		Harness:      "claude-code",
		SessionToken: "ff-session-token-superseded",
		Command:      "/flow",
		Stage:        "flow.verify",
		StartedAt:    time.Date(2026, 9, 18, 11, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("ApplyBeginStageMark: %v", err)
	}
	want := store.SupersededRun{ID: 41, Command: "/flow", Stage: "flow.review", Attempt: 1}
	if len(result.Superseded) != 1 || result.Superseded[0] != want {
		t.Errorf("result.Superseded = %+v, want [%+v]", result.Superseded, want)
	}
	if logLine := logBuf.String(); !strings.Contains(logLine, "flow.review") || !strings.Contains(logLine, "level=WARN") {
		t.Errorf("daemon log = %q, want a WARN line naming flow.review", logLine)
	}

	if _, err := api.ApplyBeginStageMark(context.Background(), fs, nil, api.BeginStageMark{
		ProjectKey: "proj", ChangeName: "chg", Harness: "claude-code",
		SessionToken: "ff-session-token-superseded-2", Command: "/flow", Stage: "flow.plan",
		StartedAt: time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("ApplyBeginStageMark (nil logger): %v", err)
	}
}

// TestStageBeginResponseCarriesSupersededRuns pins the wire side: a begin
// whose store answer names superseded runs returns them under
// "superseded" in the response body, so the CLI can print the warning.
func TestStageBeginResponseCarriesSupersededRuns(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey("proj", "chg")] = store.Change{ProjectKey: "proj", Name: "chg", State: store.StateStarted}
	fs.beginStageSuperseded = []store.SupersededRun{
		{ID: 41, Command: "/flow", Stage: "flow.review", Attempt: 1},
	}
	srv := newStageTestServer(t, fs)
	defer srv.Close()

	req := map[string]any{
		"projectKey": "proj", "changeName": "chg", "harness": "claude-code",
		"sessionToken": "ff-session-token-wire", "command": "/flow",
		"stage": "flow.verify", "startedAt": "2026-08-13T10:00:00Z",
	}
	resp, body := postJSON(t, srv.URL+"/api/v1/stages/begin", req)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", resp.StatusCode, body)
	}
	var wire struct {
		StageRunID int64 `json:"stageRunId"`
		Attempt    int   `json:"attempt"`
		Superseded []struct {
			ID      int64  `json:"id"`
			Command string `json:"command"`
			Stage   string `json:"stage"`
			Attempt int    `json:"attempt"`
		} `json:"superseded"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatalf("unmarshal response %s: %v", body, err)
	}
	if len(wire.Superseded) != 1 {
		t.Fatalf("superseded = %+v (%s), want one entry", wire.Superseded, body)
	}
	got := wire.Superseded[0]
	if got.ID != 41 || got.Command != "/flow" || got.Stage != "flow.review" || got.Attempt != 1 {
		t.Errorf("superseded entry = %+v, want id 41 /flow flow.review attempt 1", got)
	}
}

// TestChangeFinishedOnCompletedCleanup pins that /flow-fast's and
// /flow-interactive's completed flow.cleanup mark moves their synthetic
// change row to FINISHED, and that its begin or a stopped end does not.
func TestChangeFinishedOnCompletedCleanup(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"/flow-fast", "/flow-interactive"} {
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
		"/flow-fast":              mark("/flow-fast", 3),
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

// TestApplyBeginStageMarkRefusesRequestOnUnknownChange: a -request begin
// naming a change the store does not know -- a request branch
// "<name>-r<n>" in place of the session's change -- is refused, naming the
// right form, and never bootstraps a synthetic change; the same begin with
// no request (session start's mark) still bootstraps one.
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
		SessionToken: "fc-session-token-finish", Command: "/flow-fast", Stage: "flow.cleanup",
		StartedAt: time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatal(err)
	}
	end := api.EndStageMark{ProjectKey: "proj", ChangeName: "chg", Command: "/flow-fast", Stage: "flow.cleanup",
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
