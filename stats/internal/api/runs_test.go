package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

var rtT0 = time.Date(2034, 1, 1, 10, 0, 0, 0, time.UTC)

func rtAt(min float64) time.Time { return rtT0.Add(time.Duration(min * float64(time.Minute))) }

func rtDispatch(key, role string, from, to float64, cost string) records.Dispatch {
	d := records.Dispatch{Key: key, Role: role, Model: "opus", Effort: "high", StartedAt: rtAt(from), Metrics: json.RawMessage(`{}`)}
	if to >= 0 {
		end := rtAt(to)
		d.EndedAt = &end
		d.Outcome = "done"
	}
	if cost != "" {
		d.Metrics = json.RawMessage(`{"tokens":{"input":1},"cost_usd":` + cost + `}`)
	}
	return d
}

func rtStage(stage string, from, to float64, cost string) store.StageRun {
	end, outcome := rtAt(to), "done"
	root := "/x/gymie-worktrees/kan-1-a"
	return store.StageRun{Stage: stage, StartedAt: rtAt(from), EndedAt: &end, Outcome: &outcome, RepoRoot: &root, Metrics: json.RawMessage(`{"cost_usd":` + cost + `}`)}
}

type rtRows struct {
	Stages     []store.StageRun
	Dispatches []records.Dispatch
}

// rtInput is one run of 160 minutes: overlapping task rows, a group key, a
// frontend verify row, a visual verifier and an open row without tokens.
func rtInput() rtRows {
	visual := rtDispatch("visual-verify-1-gymie", "visual-verifier", 120, 130, "0.5")
	visual.Kind, visual.Round, visual.Part, visual.Attempt = "visual-verify", intPtr(1), "gymie", 2
	return rtRows{
		Stages: []store.StageRun{rtStage("flow.implement", 0, 100, "6"), rtStage("flow.verify", 100, 160, "4")},
		Dispatches: []records.Dispatch{
			rtDispatch("task-1-implementer", "implementer", 0, 30, "2"),
			rtDispatch("task-1-reviewer", "reviewer", 20, 40, "1"),
			rtDispatch("task-13+14-implementer", "implementer", 35, 55, "3"),
			rtDispatch("verify-fix-3-gymie-frontend", "runner", 100, 120, "1.5"),
			visual,
			rtDispatch("task-4-implementer", "implementer", 150, -1, ""),
		},
	}
}

// runsFake is one change of project p over rtInput, counting every call.
type runsFake struct {
	calls      map[string]int
	stages     []store.StageRun
	dispatches []records.Dispatch
	noBoard    bool
	// inProgress puts the change on the board as not finished.
	inProgress bool
	// fail names reads that return an error.
	fail map[string]bool
}

var errRunsFake = fmt.Errorf("boom")

// failed reports whether read name is set to fail.
func (f *runsFake) failed(name string) bool { return f.fail[name] }

func newRunsFake() *runsFake { return &runsFake{calls: map[string]int{}, stages: rtInput().Stages} }

func (f *runsFake) count(name, change string) { f.calls[name+" "+change]++ }

func (f *runsFake) GetChange(_ context.Context, project, name string) (store.Change, error) {
	f.count("GetChange", name)
	if name != "kan-1-a" {
		return store.Change{}, store.ErrChangeNotFound
	}
	state := store.StateFinished
	if f.inProgress {
		state = store.StateInProgress
	}
	return store.Change{ProjectKey: project, Name: name, State: state, UpdatedAt: rtAt(180)}, nil
}

func (f *runsFake) QueryStageRuns(_ context.Context, q store.StageRunFilter) ([]store.StageRun, int, error) {
	f.count("QueryStageRuns", q.ChangeName)
	if q.Limit != 0 || q.ProjectKey == "" || q.ChangeName == "" {
		return nil, 0, fmt.Errorf("unscoped or paged stage-run query: %+v", q)
	}
	return f.stages, len(f.stages), nil
}

func (f *runsFake) CostPerChange(_ context.Context, p store.Period, _, change *string) ([]store.CostPerChangeRow, error) {
	f.count("CostPerChange", *change)
	if !p.From.Equal(time.Unix(0, 0)) {
		return nil, fmt.Errorf("window starts at %s", p.From)
	}
	cost := float64(len(f.stages))
	return []store.CostPerChangeRow{{RunCount: len(f.stages), MeasuredRuns: len(f.stages), TotalCostUSD: &cost}}, nil
}

func (f *runsFake) LiveStateBoard(_ context.Context, p store.Period, project, change *string) ([]store.LiveStateRow, error) {
	f.count("LiveStateBoard", *change)
	if f.failed("LiveStateBoard") {
		return []store.LiveStateRow{{Name: *change}}, errRunsFake
	}
	// A change updated at this very instant lies in a period ending past now.
	if f.noBoard || !p.To.After(time.Now()) {
		return nil, nil
	}
	state := store.StateFinished
	if f.inProgress {
		state = store.StateInProgress
	}
	return []store.LiveStateRow{{ProjectKey: *project, Name: *change, State: state, RunCount: 2}}, nil
}

func (f *runsFake) RunRecord(_ context.Context, _, change string) (records.Run, error) {
	f.count("RunRecord", change)
	if f.failed("RunRecord") {
		return records.Run{}, errRunsFake
	}
	if f.dispatches != nil {
		return records.Run{Change: change, Dispatches: f.dispatches}, nil
	}
	return records.Run{Change: change, Dispatches: rtInput().Dispatches}, nil
}

func (f *runsFake) ChangeHeadless(_ context.Context, _, change string) ([]store.HeadlessRow, error) {
	f.count("ChangeHeadless", change)
	if f.failed("ChangeHeadless") {
		return nil, errRunsFake
	}
	cost := 0.25
	return []store.HeadlessRow{{Role: "pair-judge", Model: "opus", Effort: "low", CostUSD: &cost, RecordedAt: rtAt(1)}}, nil
}

func (f *runsFake) ListDecisions(_ context.Context, _, change string) ([]records.Decision, error) {
	f.count("ListDecisions", change)
	if f.failed("ListDecisions") {
		return nil, errRunsFake
	}
	return []records.Decision{{Decision: json.RawMessage(`{"size":"small"}`)}}, nil
}

func (f *runsFake) ListRequests(_ context.Context, _, change string) ([]records.Request, error) {
	f.count("ListRequests", change)
	if f.failed("ListRequests") {
		return nil, errRunsFake
	}
	return nil, nil
}

func (f *runsFake) ListSelfReviewFindings(_ context.Context, _, change string) ([]records.SelfReviewFinding, error) {
	f.count("ListSelfReviewFindings", change)
	if f.failed("ListSelfReviewFindings") {
		return nil, errRunsFake
	}
	return []records.SelfReviewFinding{{Note: "found in " + change}}, nil
}

func (f *runsFake) RunFiles(_ context.Context, _, change string) (map[string]string, error) {
	f.count("RunFiles", change)
	if f.failed("RunFiles") {
		return nil, errRunsFake
	}
	return map[string]string{"tasks.md": "- [x] 1. One\n- [ ] 2. Two\n"}, nil
}

// serveGet answers GET path from h in process.
func serveGet(h http.Handler, path string) *http.Response {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Result()
}

func getRunPath(t *testing.T, f *runsFake, path string) (int, []byte) {
	t.Helper()
	srv, err := New(config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}, nil, nil, nil, nil, nil, ServerConfig{Runs: f})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	resp := serveGet(srv.Handler(), path)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return resp.StatusCode, body
}

func getRun(t *testing.T, f *runsFake) map[string]json.RawMessage {
	t.Helper()
	status, body := getRunPath(t, f, "/api/v1/runs/p/kan-1-a")
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, body)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return got
}

func wantJSON(t *testing.T, name string, got json.RawMessage, want any) {
	t.Helper()
	b, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal %s: %v", name, err)
	}
	if string(got) != string(b) {
		t.Errorf("%s:\n got %s\nwant %s", name, got, b)
	}
}

func decodeInto[T any](t *testing.T, raw json.RawMessage) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return v
}

func TestRunRouteRefusals(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]int{
		"/api/v1/runs/p/kan-404":   http.StatusNotFound,
		"/api/v1/runs/a%2Fb/kan-1": http.StatusBadRequest,
		"/api/v1/runs/p/kan%252F1": http.StatusBadRequest,
	} {
		if status, body := getRunPath(t, newRunsFake(), path); status != want {
			t.Errorf("%s: status %d, want %d: %s", path, status, want, body)
		}
	}
}

func TestRunRouteServesEverySource(t *testing.T) {
	t.Parallel()
	f := newRunsFake()
	got := getRun(t, f)

	if n := len(decodeInto[[]stageRunDTO](t, got["stageRuns"])); n != 2 {
		t.Errorf("stageRuns = %d, want 2", n)
	}
	dispatches := decodeInto[[]dispatchDTO](t, got["dispatches"])
	if len(dispatches) != len(rtInput().Dispatches) {
		t.Fatalf("dispatches = %d, want %d", len(dispatches), len(rtInput().Dispatches))
	}
	if d := dispatches[4]; d.Label != "Checking the UI, round 1 · gymie, attempt 2" || d.Kind != "visual-verify" || d.Round == nil || *d.Round != 1 || d.Part != "gymie" || d.Attempt != 2 {
		t.Errorf("visual-verify dispatch = %+v", d)
	}
	if h := decodeInto[[]store.HeadlessRow](t, got["headless"]); len(h) != 1 || h[0].Role != "pair-judge" {
		t.Errorf("headless = %+v", h)
	}
	if d := decodeInto[[]records.Decision](t, got["decisions"]); len(d) != 1 || string(d[0].Decision) != `{"size":"small"}` {
		t.Errorf("decisions = %+v", d)
	}
	if fs := decodeInto[[]records.SelfReviewFinding](t, got["findings"]); len(fs) != 1 || fs[0].Note != "found in kan-1-a" {
		t.Errorf("findings = %+v", fs)
	}
	if steps := decodeInto[[]StepDTO](t, got["steps"]); len(steps) == 0 || steps[0].Detail != "2 tasks" {
		t.Errorf("steps = %+v", steps)
	}
	board := decodeInto[*stateBoardRowDTO](t, got["stateBoard"])
	if board == nil || board.Name != "kan-1-a" || board.RunCount != 2 || len(board.Tasks) != 2 {
		t.Errorf("stateBoard = %+v", board)
	}
	if s := decodeInto[runSummary](t, got["summary"]); s.RunCount != 2 || s.TotalCostUSD == nil || *s.TotalCostUSD != 2 {
		t.Errorf("summary = %+v", s)
	}
	in := rtInput()
	in.Stages, in.Dispatches = closeOpenRows(in.Stages, in.Dispatches, rtAt(180))
	wantJSON(t, "costs", got["costs"], attributeRunCosts(runCostInput{
		runs: in.Stages, dispatches: in.Dispatches,
		headless: decodeInto[[]store.HeadlessRow](t, got["headless"]),
	}))
}

func TestRunRouteReadsEachSourceOnce(t *testing.T) {
	t.Parallel()
	want := map[string]int{
		"GetChange kan-1-a": 1, "QueryStageRuns kan-1-a": 1, "CostPerChange kan-1-a": 1,
		"LiveStateBoard kan-1-a": 1, "RunRecord kan-1-a": 1, "ChangeHeadless kan-1-a": 1,
		"ListDecisions kan-1-a": 1, "ListRequests kan-1-a": 1, "ListSelfReviewFindings kan-1-a": 1,
		"RunFiles kan-1-a": 1,
	}
	f := newRunsFake()
	getRun(t, f)
	if !maps.Equal(f.calls, want) {
		t.Errorf("calls = %v, want %v", f.calls, want)
	}
}

func TestRunRouteLeavesAnUnfinishedChangesRowsOpen(t *testing.T) {
	t.Parallel()
	f := newRunsFake()
	f.inProgress = true
	f.stages = []store.StageRun{{Stage: selfReviewStage, StartedAt: rtAt(161)}}
	f.dispatches = []records.Dispatch{rtDispatch("self-review-kan-1-a-pass", "self-review-pass", 162, -1, "1")}
	got := getRun(t, f)
	if runs := decodeInto[[]stageRunDTO](t, got["stageRuns"]); len(runs) != 1 || runs[0].EndedAt != nil {
		t.Errorf("stageRuns = %+v, want one still open", runs)
	}
	if ds := decodeInto[[]records.Dispatch](t, got["dispatches"]); len(ds) != 1 || ds[0].EndedAt != nil {
		t.Errorf("dispatches = %+v, want one still open", ds)
	}
}

func TestRunRouteClosesOpenRowsOnFinishedChange(t *testing.T) {
	t.Parallel()
	closedEnd := rtAt(90)
	for _, noBoard := range []bool{false, true} {
		t.Run(fmt.Sprintf("noBoard=%v", noBoard), func(t *testing.T) {
			t.Parallel()
			f := newRunsFake()
			f.noBoard = noBoard
			f.stages = []store.StageRun{
				rtStage("flow.plan", 0, 90, "1"),
				{ID: 2, Command: "/flow", Stage: "flow.implement", StartedAt: rtAt(90), Metrics: json.RawMessage(`{"cost_usd":2}`)},
				{ID: 3, Command: "/flow", Stage: selfReviewStage, StartedAt: rtAt(161), Metrics: json.RawMessage(`{"cost_usd":1}`)},
			}
			f.dispatches = []records.Dispatch{
				{Key: "task-1-implementer", Role: "implementer", Model: "opus", StartedAt: rtAt(10), EndedAt: &closedEnd, Outcome: "done", Metrics: json.RawMessage(`{"cost_usd":1}`)},
				rtDispatch("task-2-implementer", "implementer", 95, -1, "1"),
				rtDispatch("self-review-kan-1-a-pass", "self-review-pass", 162, -1, "1"),
			}

			got := getRun(t, f)
			wantMainEnd := rtAt(180).UTC()
			wantMainEndStr := wantMainEnd.Format(time.RFC3339Nano)
			closedEndStr := closedEnd.UTC().Format(time.RFC3339Nano)
			stageRuns := decodeInto[[]stageRunDTO](t, got["stageRuns"])
			if len(stageRuns) != 3 || stageRuns[1].EndedAt == nil || *stageRuns[1].EndedAt != wantMainEndStr {
				t.Fatalf("main stageRuns[1].EndedAt = %v, want %s", stageRuns[1].EndedAt, wantMainEndStr)
			}
			if stageRuns[0].EndedAt == nil || *stageRuns[0].EndedAt != closedEndStr {
				t.Errorf("closed main stageRuns[0].EndedAt overwritten: got %v, want %s", stageRuns[0].EndedAt, closedEndStr)
			}

			dispatches := decodeInto[[]records.Dispatch](t, got["dispatches"])
			if len(dispatches) != 3 || dispatches[1].EndedAt == nil || !dispatches[1].EndedAt.Equal(wantMainEnd) {
				t.Fatalf("main dispatches[1].EndedAt = %+v, want %s", dispatches[1].EndedAt, wantMainEnd)
			}
			if !dispatches[0].EndedAt.Equal(closedEnd.UTC()) {
				t.Errorf("closed main dispatches[0].EndedAt overwritten: got %v, want %v", dispatches[0].EndedAt, closedEnd)
			}

			costs := decodeInto[runCosts](t, got["costs"])
			for _, role := range costs.Main.Roles {
				if role.Running {
					t.Errorf("main role %s still running on FINISHED change", role.Role)
				}
			}
			if len(costs.SelfReview.Roles) != 1 {
				t.Errorf("self-review roles = %+v, want the pass", costs.SelfReview.Roles)
			}
			for _, role := range costs.SelfReview.Roles {
				if role.Running {
					t.Errorf("self-review role %s still running on FINISHED change", role.Role)
				}
			}
		})
	}
}

func TestCloseOpenRowsClampsEndedAtToStartedAt(t *testing.T) {
	t.Parallel()
	at := rtAt(100)
	afterAt := rtAt(120)
	beforeAt := rtAt(80)
	closedEnd := rtAt(90)

	runs, dispatches := closeOpenRows(
		[]store.StageRun{
			{ID: 1, StartedAt: beforeAt},
			{ID: 2, StartedAt: afterAt},
			{ID: 3, StartedAt: beforeAt, EndedAt: &closedEnd},
		},
		[]records.Dispatch{
			{Key: "d-before", StartedAt: beforeAt},
			{Key: "d-after", StartedAt: afterAt},
			{Key: "d-closed", StartedAt: beforeAt, EndedAt: &closedEnd},
		},
		at,
	)

	if !runs[0].EndedAt.Equal(at) {
		t.Errorf("runs[0].EndedAt = %v, want %v", runs[0].EndedAt, at)
	}
	if !runs[1].EndedAt.Equal(afterAt) {
		t.Errorf("runs[1].EndedAt = %v, want clamped StartedAt %v", runs[1].EndedAt, afterAt)
	}
	if !runs[2].EndedAt.Equal(closedEnd) {
		t.Errorf("runs[2].EndedAt = %v, want unchanged %v", runs[2].EndedAt, closedEnd)
	}
	if !dispatches[0].EndedAt.Equal(at) {
		t.Errorf("dispatches[0].EndedAt = %v, want %v", dispatches[0].EndedAt, at)
	}
	if !dispatches[1].EndedAt.Equal(afterAt) {
		t.Errorf("dispatches[1].EndedAt = %v, want clamped StartedAt %v", dispatches[1].EndedAt, afterAt)
	}
	if !dispatches[2].EndedAt.Equal(closedEnd) {
		t.Errorf("dispatches[2].EndedAt = %v, want unchanged %v", dispatches[2].EndedAt, closedEnd)
	}
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

func TestRunRouteReturnsEveryStageRun(t *testing.T) {
	t.Parallel()
	f := newRunsFake()
	f.stages = make([]store.StageRun, 250)
	for i := range f.stages {
		f.stages[i] = rtStage("flow.implement", float64(i), float64(i+1), "1")
		f.stages[i].ID = int64(i + 1)
	}
	got := getRun(t, f)
	if n := len(decodeInto[[]stageRunDTO](t, got["stageRuns"])); n != 250 {
		t.Errorf("stageRuns = %d, want 250", n)
	}
	if s := decodeInto[runSummary](t, got["summary"]); s.RunCount != 250 || *s.TotalCostUSD != 250 {
		t.Errorf("summary = %+v", s)
	}
}

func TestRunRouteWithoutAStateBoardRow(t *testing.T) {
	t.Parallel()
	f := newRunsFake()
	f.noBoard = true
	if got := getRun(t, f); string(got["stateBoard"]) != "null" {
		t.Errorf("stateBoard = %s, want null", got["stateBoard"])
	}
}

// A secondary read failing leaves its section empty; the page still serves.
func TestRunRouteDegradesAFailedSecondaryRead(t *testing.T) {
	t.Parallel()
	f := newRunsFake()
	f.fail = map[string]bool{
		"LiveStateBoard": true, "ChangeHeadless": true, "ListDecisions": true, "ListRequests": true,
		"ListSelfReviewFindings": true, "RunFiles": true,
	}
	got := getRun(t, f)
	for k, want := range map[string]string{"stateBoard": "null", "headless": "[]", "decisions": "[]", "findings": "[]"} {
		if string(got[k]) != want {
			t.Errorf("%s = %s, want %s", k, got[k], want)
		}
	}
	if n := len(decodeInto[[]stageRunDTO](t, got["stageRuns"])); n != 2 {
		t.Errorf("stageRuns = %d, want 2", n)
	}
	wantDegraded := `["state board","headless","decisions","requests","self-review findings","saved files"]`
	if string(got["degraded"]) != wantDegraded {
		t.Errorf("degraded = %s, want %s", got["degraded"], wantDegraded)
	}
}

// A page whose reads all succeed names no degraded section.
func TestRunRouteNamesNoDegradedSectionWhenAllReadsSucceed(t *testing.T) {
	t.Parallel()
	if got := getRun(t, newRunsFake()); string(got["degraded"]) != "[]" {
		t.Errorf("degraded = %s, want []", got["degraded"])
	}
}

// A primary read failing fails the request.
func TestRunRouteFailsOnAPrimaryRead(t *testing.T) {
	t.Parallel()
	f := newRunsFake()
	f.fail = map[string]bool{"RunRecord": true}
	if status, body := getRunPath(t, f, "/api/v1/runs/p/kan-1-a"); status != http.StatusInternalServerError {
		t.Errorf("status %d: %s", status, body)
	}
}

// The plan readers see only the change's own saved files.
func TestSavedOfServesOnlyTheChange(t *testing.T) {
	t.Parallel()
	saved := savedOf("kan-1-a", map[string]string{"tasks.md": "x"})
	if b, ok := saved("p", "kan-1-a", "tasks.md"); !ok || string(b) != "x" {
		t.Errorf("own file = %q, %v", b, ok)
	}
	if _, ok := saved("p", "self-review-kan-1-a", "tasks.md"); ok {
		t.Error("another change's file served")
	}
	if _, ok := saved("p", "kan-1-a", "plan.md"); ok {
		t.Error("an unsaved file served")
	}
}
