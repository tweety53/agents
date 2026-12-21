package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

var runsSubUpdatedAt = rtAt(170)

// runsFake is one change p/kan-1-a over rtInput, optionally with its
// self-review sub-change in the flow project, counting every call.
type runsFake struct {
	calls      map[string]int
	stages     []store.StageRun
	dispatches []records.Dispatch
	withSub    bool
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
	if name != "kan-1-a" && name != "self-review-kan-1-a" {
		return store.Change{}, store.ErrChangeNotFound
	}
	state := store.StateFinished
	if f.inProgress {
		state = store.StateInProgress
	}
	return store.Change{ProjectKey: project, Name: name, State: state, UpdatedAt: rtAt(180)}, nil
}

func (f *runsFake) FindChangesByName(_ context.Context, name string) ([]store.Change, error) {
	f.count("FindChangesByName", name)
	if f.failed("FindChangesByName") {
		return nil, errRunsFake
	}
	if !f.withSub {
		return nil, nil
	}
	return []store.Change{{ProjectKey: "flow", Name: name, State: store.StateFinished, UpdatedAt: runsSubUpdatedAt}}, nil
}

func (f *runsFake) subStages() []store.StageRun {
	return []store.StageRun{{ID: 9, Stage: selfReviewStage, Command: "/flow", StartedAt: rtAt(161), Metrics: json.RawMessage(`{"cost_usd":1.5}`)}}
}

func (f *runsFake) subDispatches() []records.Dispatch {
	return []records.Dispatch{rtDispatch("self-review-analyze-pass", "self-review-pass", 162, -1, "1")}
}

func (f *runsFake) QueryStageRuns(_ context.Context, q store.StageRunFilter) ([]store.StageRun, int, error) {
	f.count("QueryStageRuns", q.ChangeName)
	if q.Limit != 0 || q.ProjectKey == "" || q.ChangeName == "" {
		return nil, 0, fmt.Errorf("unscoped or paged stage-run query: %+v", q)
	}
	if q.ChangeName != "kan-1-a" {
		return f.subStages(), 1, nil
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
	if change != "kan-1-a" {
		return records.Run{Change: change, Dispatches: f.subDispatches()}, nil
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

func (f *runsFake) RolePairs(context.Context) (map[string]store.RolePolicy, error) {
	f.count("RolePairs", "")
	if f.failed("RolePairs") {
		return nil, errRunsFake
	}
	return map[string]store.RolePolicy{"explorer": {Base: []string{"sonnet/Explore@low"}}}, nil
}

func (f *runsFake) RunFiles(_ context.Context, _, change string) (map[string]string, error) {
	f.count("RunFiles", change)
	if f.failed("RunFiles") {
		return nil, errRunsFake
	}
	return map[string]string{"tasks.md": "- [x] 1. One\n- [ ] 2. Two\n"}, nil
}

func (f *runsFake) ChangeGuardRuns(_ context.Context, ws []store.GuardWindow) ([]store.ChangeGuards, error) {
	f.count("ChangeGuardRuns", ws[0].Change)
	if f.failed("ChangeGuardRuns") {
		return nil, errRunsFake
	}
	return []store.ChangeGuards{{Claimed: rtInput().Guards}}, nil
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

	if _, ok := got["selfReviewRun"]; ok {
		t.Errorf("selfReviewRun present without a sub-change: %s", got["selfReviewRun"])
	}
	if n := len(decodeInto[[]stageRunDTO](t, got["stageRuns"])); n != 2 {
		t.Errorf("stageRuns = %d, want 2", n)
	}
	if n := len(decodeInto[[]records.Dispatch](t, got["dispatches"])); n != len(rtInput().Dispatches) {
		t.Errorf("dispatches = %d, want %d", n, len(rtInput().Dispatches))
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
		change: "kan-1-a", runs: in.Stages, dispatches: in.Dispatches,
		headless: decodeInto[[]store.HeadlessRow](t, got["headless"]),
		policy:   map[string][]string{"explorer": {"sonnet/Explore@low"}},
	}))
	wantJSON(t, "timings", got["timings"], computeTimings(
		store.ChangeRef{ProjectKey: "p", Name: "kan-1-a"}, nil,
		store.RunInputs{Dispatches: in.Dispatches, Stages: in.Stages, Files: map[string]string{"tasks.md": "- [x] 1. One\n- [ ] 2. Two\n"}},
		store.ChangeGuards{Claimed: in.Guards}, nil, time.Now()))
}

// The page's "Time & cost breakdown" section reads the payload's timings; the
// per-run route that used to serve them is gone.
func TestRunRouteServesTheRunTimings(t *testing.T) {
	t.Parallel()
	got := decodeInto[map[string]json.RawMessage](t, getRun(t, newRunsFake())["timings"])
	for _, k := range []string{"totals", "lanes", "breakdowns", "costPerTask", "costPerVerifyRound"} {
		if v, ok := got[k]; !ok || string(v) == "null" {
			t.Errorf("timings lacks %s", k)
		}
	}
	if status, body := getRunPath(t, newRunsFake(), "/api/v1/stats/run/p/kan-1-a"); status != http.StatusNotFound || !strings.Contains(string(body), "no such API route") {
		t.Errorf("retired per-run route: status %d: %s", status, body)
	}
}

func TestRunRouteReadsEachSourceOnce(t *testing.T) {
	t.Parallel()
	own := map[string]int{
		"GetChange kan-1-a": 1, "QueryStageRuns kan-1-a": 1, "CostPerChange kan-1-a": 1,
		"LiveStateBoard kan-1-a": 1, "RunRecord kan-1-a": 1, "ChangeHeadless kan-1-a": 1,
		"ListDecisions kan-1-a": 1, "ListRequests kan-1-a": 1, "ListSelfReviewFindings kan-1-a": 1,
		"RunFiles kan-1-a": 1, "ChangeGuardRuns kan-1-a": 1, "RolePairs ": 1,
		"FindChangesByName self-review-kan-1-a": 1,
	}
	withSub := maps.Clone(own)
	for _, k := range []string{"RunRecord", "QueryStageRuns", "ListSelfReviewFindings"} {
		withSub[k+" self-review-kan-1-a"] = 1
	}
	for sub, want := range map[bool]map[string]int{false: own, true: withSub} {
		f := newRunsFake()
		f.withSub = sub
		getRun(t, f)
		if !maps.Equal(f.calls, want) {
			t.Errorf("sub=%v: calls = %v, want %v", sub, f.calls, want)
		}
	}
}

// A sub-run's own page has no sub-run of its own to look up.
func TestRunRouteSkipsTheSubLookupOnASubRun(t *testing.T) {
	t.Parallel()
	f := newRunsFake()
	if status, body := getRunPath(t, f, "/api/v1/runs/p/self-review-kan-1-a"); status != http.StatusOK {
		t.Fatalf("status %d: %s", status, body)
	}
	if n := f.calls["FindChangesByName self-review-self-review-kan-1-a"]; n != 0 {
		t.Errorf("sub lookups = %d, want 0", n)
	}
}

func TestRunRouteCarriesTheSelfReviewRunClosedAtItsFinish(t *testing.T) {
	t.Parallel()
	f := newRunsFake()
	f.withSub = true
	got := getRun(t, f)
	sub := decodeInto[struct {
		Project, Name string
		StageRuns     []stageRunDTO
		Dispatches    []records.Dispatch
		Findings      []records.SelfReviewFinding
	}](t, got["selfReviewRun"])
	if sub.Project != "flow" || sub.Name != "self-review-kan-1-a" || len(sub.Findings) != 1 {
		t.Errorf("selfReviewRun = %+v", sub)
	}
	want := runsSubUpdatedAt.UTC()
	if len(sub.StageRuns) != 1 || sub.StageRuns[0].EndedAt == nil {
		t.Fatalf("sub stageRuns = %+v", sub.StageRuns)
	}
	if len(sub.Dispatches) != 1 || sub.Dispatches[0].EndedAt == nil || !sub.Dispatches[0].EndedAt.Equal(want) {
		t.Errorf("sub dispatches not closed at %s: %+v", want, sub.Dispatches)
	}
	wantJSON(t, "sub endedAt", json.RawMessage(mustMarshal(t, sub.StageRuns[0].EndedAt)), toStageRunDTO(store.StageRun{EndedAt: &runsSubUpdatedAt}).EndedAt)

	runs, dispatches := f.subStages(), f.subDispatches()
	runs[0].EndedAt, dispatches[0].EndedAt = &runsSubUpdatedAt, &runsSubUpdatedAt
	costs := decodeInto[runCosts](t, got["costs"])
	if costs.SelfReview == nil {
		t.Fatal("costs.selfReview is null")
	}
	in := rtInput()
	in.Stages, in.Dispatches = closeOpenRows(in.Stages, in.Dispatches, rtAt(180))
	wantJSON(t, "costs", got["costs"], attributeRunCosts(runCostInput{
		change: "kan-1-a", runs: in.Stages, dispatches: in.Dispatches, subRuns: runs, subDispatches: dispatches,
		headless: decodeInto[[]store.HeadlessRow](t, got["headless"]),
		policy:   map[string][]string{"explorer": {"sonnet/Explore@low"}},
	}))
}

func TestRunRouteLeavesAnUnfinishedChangesSelfReviewOpen(t *testing.T) {
	t.Parallel()
	f := newRunsFake()
	f.withSub, f.inProgress = true, true
	sub := decodeInto[struct {
		StageRuns  []stageRunDTO
		Dispatches []records.Dispatch
	}](t, getRun(t, f)["selfReviewRun"])
	if len(sub.StageRuns) != 1 || sub.StageRuns[0].EndedAt != nil {
		t.Errorf("sub stageRuns closed on an unfinished change: %+v", sub.StageRuns)
	}
	if len(sub.Dispatches) != 1 || sub.Dispatches[0].EndedAt != nil {
		t.Errorf("sub dispatches closed on an unfinished change: %+v", sub.Dispatches)
	}
}

func TestRunRouteClosesOpenMainAndSubOnFinishedChange(t *testing.T) {
	t.Parallel()
	closedEnd := rtAt(90)
	for _, noBoard := range []bool{false, true} {
		t.Run(fmt.Sprintf("noBoard=%v", noBoard), func(t *testing.T) {
			t.Parallel()
			f := newRunsFake()
			f.withSub = true
			f.noBoard = noBoard
			f.stages = []store.StageRun{
				rtStage("flow.plan", 0, 90, "1"),
				{ID: 2, Command: "/flow", Stage: "flow.implement", StartedAt: rtAt(90), Metrics: json.RawMessage(`{"cost_usd":2}`)},
			}
			f.dispatches = []records.Dispatch{
				{Key: "task-1-implementer", Role: "implementer", Model: "opus", StartedAt: rtAt(10), EndedAt: &closedEnd, Outcome: "done", Metrics: json.RawMessage(`{"cost_usd":1}`)},
				rtDispatch("task-2-implementer", "implementer", 95, -1, "1"),
			}

			got := getRun(t, f)
			wantMainEnd := rtAt(180).UTC()
			wantMainEndStr := wantMainEnd.Format(time.RFC3339Nano)
			closedEndStr := closedEnd.UTC().Format(time.RFC3339Nano)
			stageRuns := decodeInto[[]stageRunDTO](t, got["stageRuns"])
			if len(stageRuns) != 2 || stageRuns[1].EndedAt == nil || *stageRuns[1].EndedAt != wantMainEndStr {
				t.Fatalf("main stageRuns[1].EndedAt = %v, want %s", stageRuns[1].EndedAt, wantMainEndStr)
			}
			if stageRuns[0].EndedAt == nil || *stageRuns[0].EndedAt != closedEndStr {
				t.Errorf("closed main stageRuns[0].EndedAt overwritten: got %v, want %s", stageRuns[0].EndedAt, closedEndStr)
			}

			dispatches := decodeInto[[]records.Dispatch](t, got["dispatches"])
			if len(dispatches) != 2 || dispatches[1].EndedAt == nil || !dispatches[1].EndedAt.Equal(wantMainEnd) {
				t.Fatalf("main dispatches[1].EndedAt = %+v, want %s", dispatches[1].EndedAt, wantMainEnd)
			}
			if !dispatches[0].EndedAt.Equal(closedEnd.UTC()) {
				t.Errorf("closed main dispatches[0].EndedAt overwritten: got %v, want %v", dispatches[0].EndedAt, closedEnd)
			}

			sub := decodeInto[subRunDTO](t, got["selfReviewRun"])
			wantSubEnd := runsSubUpdatedAt.UTC()
			wantSubEndStr := wantSubEnd.Format(time.RFC3339Nano)
			if len(sub.StageRuns) != 1 || sub.StageRuns[0].EndedAt == nil || *sub.StageRuns[0].EndedAt != wantSubEndStr {
				t.Errorf("sub stageRuns[0].EndedAt = %v, want %s", sub.StageRuns[0].EndedAt, wantSubEndStr)
			}
			if len(sub.Dispatches) != 1 || sub.Dispatches[0].EndedAt == nil || !sub.Dispatches[0].EndedAt.Equal(wantSubEnd) {
				t.Errorf("sub dispatches[0].EndedAt = %+v, want %s", sub.Dispatches[0].EndedAt, wantSubEnd)
			}

			costs := decodeInto[runCosts](t, got["costs"])
			for _, role := range costs.Main.Roles {
				if role.Running {
					t.Errorf("main role %s still running on FINISHED change", role.Role)
				}
			}
			if costs.SelfReview == nil {
				t.Fatal("costs.selfReview is nil")
			}
			for _, role := range costs.SelfReview.Roles {
				if role.Running {
					t.Errorf("self-review role %s still running on FINISHED change", role.Role)
				}
			}

			timings := decodeInto[RunTimings](t, got["timings"])
			if timings.Open {
				t.Errorf("timings.open = true on FINISHED change")
			}
			if timings.Counts.Rows.Value.Open != 0 {
				t.Errorf("timings.counts.rows.open = %d, want 0", timings.Counts.Rows.Value.Open)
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
	f.withSub = true
	f.fail = map[string]bool{
		"LiveStateBoard": true, "ChangeHeadless": true, "ListDecisions": true, "ListRequests": true,
		"ListSelfReviewFindings": true, "RunFiles": true, "RolePairs": true, "FindChangesByName": true, "ChangeGuardRuns": true,
	}
	got := getRun(t, f)
	for k, want := range map[string]string{"stateBoard": "null", "headless": "[]", "decisions": "[]", "findings": "[]"} {
		if string(got[k]) != want {
			t.Errorf("%s = %s, want %s", k, got[k], want)
		}
	}
	if _, ok := got["selfReviewRun"]; ok {
		t.Errorf("selfReviewRun present after its lookup failed: %s", got["selfReviewRun"])
	}
	if n := len(decodeInto[[]stageRunDTO](t, got["stageRuns"])); n != 2 {
		t.Errorf("stageRuns = %d, want 2", n)
	}
	if _, ok := decodeInto[map[string]json.RawMessage](t, got["timings"])["totals"]; !ok {
		t.Errorf("timings lacks totals: %s", got["timings"])
	}
	wantDegraded := `["state board","headless","decisions","requests","self-review findings","saved files","role pairs","self-review sub-run","guard runs"]`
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

// The store returns stage runs by started_at; the run's timings read them in
// id order, so a later-id row that started first is re-sorted behind.
func TestRunRouteTimesTheStageRunsInIDOrder(t *testing.T) {
	t.Parallel()
	in := rtInput()
	in.Stages, in.Dispatches = closeOpenRows(in.Stages, in.Dispatches, rtAt(180))
	late, early := in.Stages[1], in.Stages[0]
	late.ID, early.ID = 1, 2
	byID := []store.StageRun{late, early}
	f := newRunsFake()
	f.stages = []store.StageRun{early, late}
	files := map[string]string{"tasks.md": "- [x] 1. One\n- [ ] 2. Two\n"}
	guards := store.ChangeGuards{Claimed: in.Guards}
	ref := store.ChangeRef{ProjectKey: "p", Name: "kan-1-a"}
	now := time.Now()
	want := computeTimings(ref, nil, store.RunInputs{Dispatches: in.Dispatches, Stages: byID, Files: files}, guards, nil, now)
	unsorted := computeTimings(ref, nil, store.RunInputs{Dispatches: in.Dispatches, Stages: f.stages, Files: files}, guards, nil, now)
	if reflect.DeepEqual(want, unsorted) {
		t.Fatal("fixture does not depend on the stage-run order")
	}
	wantJSON(t, "timings", getRun(t, f)["timings"], want)
}
