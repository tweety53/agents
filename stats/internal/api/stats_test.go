package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/api"
	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
	"github.com/tweety53/agents/stats/internal/storetest"
)

// --- fakeStore's StatsStore surface -----------------------------------
//
// These five methods exist purely so fakeStore (changes_test.go,
// stages_test.go) keeps satisfying api.StatsStore for the New() call sites
// in those files that pass it as every one of New's three store
// parameters and never exercise a stats route. Every stats_test.go test
// below that actually asserts on aggregation output uses statsFake
// instead (see below), which gives each test full, independent control
// over exactly the rows and errors it needs.
func (f *fakeStore) LiveStateBoard(_ context.Context, _ store.Period, project, _ *string) ([]store.LiveStateRow, error) {
	f.lastStatsProject = project
	return f.liveStateBoard, f.liveStateBoardErr
}
func (f *fakeStore) CostPerChange(_ context.Context, _ store.Period, project, _, _ *string) ([]store.CostPerChangeRow, error) {
	f.lastStatsProject = project
	return f.costPerChange, f.costPerChangeErr
}
func (f *fakeStore) StageLeaderboard(_ context.Context, _ store.Period, project, _ *string) ([]store.StageLeaderboardRow, error) {
	f.lastStatsProject = project
	return f.stageLeaderboard, f.stageLeaderboardErr
}
func (f *fakeStore) StageLeaderboardProjects(context.Context, store.Period) ([]store.ProjectSpend, error) {
	return nil, nil
}
func (f *fakeStore) TrendFinishedChanges(context.Context, store.Period) ([]store.TrendChange, error) {
	return f.trendFinishedChanges, f.trendFinishedChangesErr
}
func (f *fakeStore) DailyCosts(context.Context, store.Period, *string, *string) ([]store.WeeklyCostPoint, error) {
	return nil, nil
}
func (f *fakeStore) WeeklyCosts(_ context.Context, _ store.Period, project, _ *string) ([]store.WeeklyCostPoint, error) {
	f.lastStatsProject = project
	return nil, nil
}
func (f *fakeStore) WeeklyModelEffortCosts(_ context.Context, _ store.Period, _ *string) ([]store.WeeklyModelEffortPoint, error) {
	return nil, nil
}
func (f *fakeStore) ReviewerProjects(context.Context, store.Period) ([]store.ProjectDispatches, error) {
	return nil, nil
}
func (f *fakeStore) Reviewers(_ context.Context, _ store.Period, project, _ *string, _ string) ([]store.ReviewerRow, error) {
	f.lastStatsProject = project
	return f.reviewers, f.reviewersErr
}

// CountRunsWithoutModel, ListModels and AllRecordedRunsUnmeasured
// have no fakeStore field of their own: this type exists purely to keep
// satisfying api.StatsStore at call sites that never exercise a stats route
// at all (this section's own header comment) -- no test here needs any of
// them to return anything but a harmless zero value.
func (f *fakeStore) GuardHealth(_ context.Context, _ store.Period, _ *string) ([]store.GuardHealthRow, error) {
	return nil, nil
}
func (f *fakeStore) GuardHealthProjects(_ context.Context, _ store.Period) ([]store.ProjectGuardRuns, error) {
	return nil, nil
}
func (f *fakeStore) SelfReviewFindingsInPeriod(_ context.Context, _ store.Period, _ *string) ([]store.SelfReviewFindingRow, error) {
	return nil, nil
}
func (f *fakeStore) SelfReviewFindingsPage(_ context.Context, _ store.Period, _ *string, _, _ string, _, _ int) (store.SelfReviewPage, error) {
	return store.SelfReviewPage{}, nil
}
func (f *fakeStore) ReviewDynamics(_ context.Context, _ store.Period, _ *string, _ string) (store.ReviewDynamics, error) {
	return store.ReviewDynamics{}, nil
}
func (f *fakeStore) CountRunsWithoutModel(_ context.Context, _ store.Period, _ *string) (int, error) {
	return 0, nil
}
func (f *fakeStore) ListModels(_ context.Context, _ store.Period, _ *string) ([]string, error) {
	return nil, nil
}
func (f *fakeStore) AllRecordedRunsUnmeasured(_ context.Context, _ store.Period, _ *string) (bool, error) {
	return false, nil
}

var _ api.StatsStore = (*fakeStore)(nil)

// --- statsFake: a StatsStore built for this file's own tests -----------
//
// fakeStore's QueryStageRuns (stages_test.go) only understands the filter
// fields findOpenStageRun needs (project, name, command, stage, ended_at)
// and only sorts by "attempt". This file's own handlers (recorded,
// costPerChangeByRepo, listStageRuns) filter on started_at and sort on it
// too, so statsFake implements its own small, independently correct
// in-memory QueryStageRuns rather than stretching fakeStore's to cover
// both shapes. It satisfies api.StatsStore in full, and every stats_test.go
// test that asserts real numbers builds its server around one of these
// rather than around package-shared fakeStore.
type statsRun struct {
	run        store.StageRun
	projectKey string
	changeName string
}

type statsFake struct {
	pageAsked        string
	liveStateBoard   []store.LiveStateRow
	lastChange       *string
	costPerChange    []store.CostPerChangeRow
	stageLeaderboard []store.StageLeaderboardRow
	trendChanges     []store.TrendChange
	trendCalled      bool
	weeklyCosts      []store.WeeklyCostPoint
	dailyCosts       []store.WeeklyCostPoint
	reviewers        []store.ReviewerRow
	// stageLeaderboardProjects backs StageLeaderboardProjects; the method
	// takes no project, so projectsCalled is all a test can observe of it.
	stageLeaderboardProjects []store.ProjectSpend
	projectsCalled           bool
	projectsErr              error
	// reviewerProjects backs ReviewerProjects; reviewerProjectsCalled is
	// all a test can observe of a call that takes no project.
	reviewerProjects       []store.ProjectDispatches
	reviewerProjectsCalled bool
	reviewerProjectsErr    error
	// weeklyModelEffortCosts backs the weekly-model-effort-costs view.
	weeklyModelEffortCosts []store.WeeklyModelEffortPoint
	// guardHealth backs GuardHealth; guardHealthProjects backs
	// GuardHealthProjects, and guardHealthProjectsCalled is set when it ran.
	guardHealth               []store.GuardHealthRow
	guardHealthProjects       []store.ProjectGuardRuns
	guardHealthProjectsCalled bool
	selfReview                []store.SelfReviewFindingRow
	reviewDynamics            store.ReviewDynamics
	lastKind                  string // the review kind the last Reviewers/ReviewDynamics call asked for
	aggErr                    error

	countRunsWithoutModel    int
	countRunsWithoutModelErr error
	models                   []string
	modelsErr                error

	// allRecordedRunsUnmeasured and allRecordedRunsUnmeasuredErr let a
	// test drive task 5's third arm directly, independent of stageRuns'
	// own fixtures -- statsFake's other aggregation fields already work
	// this way (see this type's own header comment), and
	// AllRecordedRunsUnmeasured's real implementation is exercised
	// separately, against real Postgres, by
	// internal/store/aggregate_test.go's own TestAllRecordedRunsUnmeasured*
	// cases.
	allRecordedRunsUnmeasured    bool
	allRecordedRunsUnmeasuredErr error

	stageRuns         []statsRun
	queryStageRunsErr error
	lastQuery         store.Query
	lastProject       *string
	lastModel         *string

	// projectKeysByDisplayName and projectKeysByDisplayNameCalls give
	// this file's own tests the same control over task 3's project
	// display-name resolution that fakeStore's identically-shaped fields
	// give changes_test.go -- see fakeStore.ProjectKeysByDisplayName's own
	// doc comment.
	projectKeysByDisplayName      map[string][]string
	projectKeysByDisplayNameErr   error
	projectKeysByDisplayNameCalls []string
}

func (f *statsFake) ProjectKeysByDisplayName(_ context.Context, displayName string) ([]string, error) {
	f.projectKeysByDisplayNameCalls = append(f.projectKeysByDisplayNameCalls, displayName)
	if f.projectKeysByDisplayNameErr != nil {
		return nil, f.projectKeysByDisplayNameErr
	}
	return f.projectKeysByDisplayName[displayName], nil
}

func (f *statsFake) LiveStateBoard(_ context.Context, _ store.Period, p, c *string) ([]store.LiveStateRow, error) {
	f.lastProject, f.lastChange = p, c
	return f.liveStateBoard, f.aggErr
}
func (f *statsFake) CostPerChange(_ context.Context, _ store.Period, p, m, c *string) ([]store.CostPerChangeRow, error) {
	f.lastProject, f.lastModel = p, m
	if c == nil {
		return f.costPerChange, f.aggErr
	}
	var out []store.CostPerChangeRow
	for _, r := range f.costPerChange {
		if r.ChangeName == *c {
			out = append(out, r)
		}
	}
	return out, f.aggErr
}
func (f *statsFake) StageLeaderboard(_ context.Context, _ store.Period, p, m *string) ([]store.StageLeaderboardRow, error) {
	f.lastProject, f.lastModel = p, m
	return f.stageLeaderboard, f.aggErr
}
func (f *statsFake) StageLeaderboardProjects(context.Context, store.Period) ([]store.ProjectSpend, error) {
	f.projectsCalled = true
	if f.projectsErr != nil {
		return nil, f.projectsErr
	}
	return f.stageLeaderboardProjects, f.aggErr
}
func (f *statsFake) TrendFinishedChanges(context.Context, store.Period) ([]store.TrendChange, error) {
	f.trendCalled = true
	return f.trendChanges, f.aggErr
}
func (f *statsFake) DailyCosts(context.Context, store.Period, *string, *string) ([]store.WeeklyCostPoint, error) {
	return f.dailyCosts, f.aggErr
}
func (f *statsFake) WeeklyCosts(_ context.Context, _ store.Period, p, m *string) ([]store.WeeklyCostPoint, error) {
	f.lastProject, f.lastModel = p, m
	return f.weeklyCosts, f.aggErr
}
func (f *statsFake) WeeklyModelEffortCosts(_ context.Context, _ store.Period, p *string) ([]store.WeeklyModelEffortPoint, error) {
	f.lastProject = p
	return f.weeklyModelEffortCosts, f.aggErr
}
func (f *statsFake) ReviewerProjects(context.Context, store.Period) ([]store.ProjectDispatches, error) {
	f.reviewerProjectsCalled = true
	if f.reviewerProjectsErr != nil {
		return nil, f.reviewerProjectsErr
	}
	return f.reviewerProjects, f.aggErr
}
func (f *statsFake) Reviewers(_ context.Context, _ store.Period, p, m *string, kind string) ([]store.ReviewerRow, error) {
	f.lastProject, f.lastModel, f.lastKind = p, m, kind
	return f.reviewers, f.aggErr
}
func (f *statsFake) SelfReviewFindingsInPeriod(_ context.Context, _ store.Period, p *string) ([]store.SelfReviewFindingRow, error) {
	f.lastProject = p
	return f.selfReview, f.aggErr
}

// SelfReviewFindingsPage records the page asked for and answers the fixture rows, total 7.
func (f *statsFake) SelfReviewFindingsPage(_ context.Context, _ store.Period, p *string, show, status string, limit, offset int) (store.SelfReviewPage, error) {
	f.lastProject, f.pageAsked = p, fmt.Sprintf("%s/%s/%d/%d", show, status, limit, offset)
	return store.SelfReviewPage{Rows: f.selfReview, Total: 7, ToReview: 3, Approved: 2, Declined: 2}, f.aggErr
}
func (f *statsFake) ReviewDynamics(_ context.Context, _ store.Period, p *string, kind string) (store.ReviewDynamics, error) {
	f.lastProject, f.lastKind = p, kind
	return f.reviewDynamics, f.aggErr
}
func (f *statsFake) GuardHealth(_ context.Context, _ store.Period, p *string) ([]store.GuardHealthRow, error) {
	f.lastProject = p
	return f.guardHealth, f.aggErr
}
func (f *statsFake) GuardHealthProjects(_ context.Context, _ store.Period) ([]store.ProjectGuardRuns, error) {
	f.guardHealthProjectsCalled = true
	return f.guardHealthProjects, f.aggErr
}
func (f *statsFake) CountRunsWithoutModel(_ context.Context, _ store.Period, p *string) (int, error) {
	f.lastProject = p
	return f.countRunsWithoutModel, f.countRunsWithoutModelErr
}
func (f *statsFake) ListModels(_ context.Context, _ store.Period, p *string) ([]string, error) {
	f.lastProject = p
	return f.models, f.modelsErr
}
func (f *statsFake) AllRecordedRunsUnmeasured(_ context.Context, _ store.Period, p *string) (bool, error) {
	f.lastProject = p
	return f.allRecordedRunsUnmeasured, f.allRecordedRunsUnmeasuredErr
}

func (f *statsFake) QueryStageRuns(_ context.Context, q store.Query) ([]store.StageRun, int, error) {
	f.lastQuery = q
	if f.queryStageRunsErr != nil {
		return nil, 0, f.queryStageRunsErr
	}

	var matches []statsRun
	for _, r := range f.stageRuns {
		if statsRunMatches(r, q.Filters) {
			matches = append(matches, r)
		}
	}

	if len(q.Sort) > 0 {
		sk := q.Sort[0]
		sort.SliceStable(matches, func(i, j int) bool {
			var less bool
			switch sk.Field {
			case "started_at":
				less = matches[i].run.StartedAt.Before(matches[j].run.StartedAt)
			case "command":
				less = matches[i].run.Command < matches[j].run.Command
			default:
				less = matches[i].run.ID < matches[j].run.ID
			}
			if sk.Desc {
				return !less && matches[i].run.ID != matches[j].run.ID
			}
			return less
		})
	}

	total := len(matches)
	if q.Limit > 0 && q.Limit != store.NoLimit {
		start := q.Offset
		if start > len(matches) {
			start = len(matches)
		}
		end := start + q.Limit
		if end > len(matches) {
			end = len(matches)
		}
		matches = matches[start:end]
	}

	out := make([]store.StageRun, len(matches))
	for i, m := range matches {
		out[i] = m.run
		// The real store reads these two through its changes join --
		// COALESCE(c.project_key, sr.project_key) keeps an unattached plan
		// session's own project visible while its change name stays nil --
		// so the fake mirrors both from its wrapper, which exists to carry
		// exactly that join result for filtering.
		if m.changeName != "" {
			changeName := m.changeName
			out[i].ChangeName = &changeName
		}
		if m.projectKey != "" {
			projectKey := m.projectKey
			out[i].ProjectKey = &projectKey
		}
	}
	return out, total, nil
}

func statsRunMatches(r statsRun, filters []store.Filter) bool {
	for _, f := range filters {
		switch f.Field {
		case "project":
			if r.projectKey != f.Value {
				return false
			}
		case "name":
			if r.changeName != f.Value {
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
		case "started_at":
			t, ok := f.Value.(time.Time)
			if !ok {
				return false
			}
			switch f.Op {
			case store.OpGte:
				if r.run.StartedAt.Before(t) {
					return false
				}
			case store.OpLt:
				if !r.run.StartedAt.Before(t) {
					return false
				}
			}
		}
	}
	return true
}

var _ api.StatsStore = (*statsFake)(nil)

func newStatsTestServer(t *testing.T, sts api.StatsStore, opts ...api.Option) *httptest.Server {
	t.Helper()
	cfg := config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}
	srv, err := api.New(cfg, newFakeStore(), newFakeStore(), sts, newFakeStore(), nil, opts...)
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

// statsEnvelope mirrors statsResponse's exported wire shape loosely enough
// for these tests: Rows is decoded generically (json.RawMessage) so each
// test decodes it into the concrete row DTO it actually expects.
type statsEnvelope struct {
	View               string          `json:"view"`
	From               string          `json:"from"`
	To                 string          `json:"to"`
	Project            *string         `json:"project"`
	Model              *string         `json:"model"`
	BoundaryConvention string          `json:"boundaryConvention"`
	Recorded           bool            `json:"recorded"`
	Unmeasured         bool            `json:"unmeasured"`
	ExcludedNoModel    *int            `json:"excludedNoModel"`
	Rows               json.RawMessage `json:"rows"`
}

func getStats(t *testing.T, ts *httptest.Server, path string) (int, statsEnvelope, []byte) {
	t.Helper()
	resp, err := http.Get(ts.URL + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	var body []byte
	buf := make([]byte, 65536)
	for {
		n, err := resp.Body.Read(buf)
		body = append(body, buf[:n]...)
		if err != nil {
			break
		}
	}
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, statsEnvelope{}, body
	}
	var env statsEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode response for %s: %v (body: %s)", path, err, body)
	}
	return resp.StatusCode, env, body
}

const (
	fromParam = "2026-08-01T00:00:00Z"
	toParam   = "2026-09-01T00:00:00Z"
)

func periodPath(view string) string {
	return fmt.Sprintf("/api/v1/stats/%s?from=%s&to=%s", view, fromParam, toParam)
}

// --- TestEveryViewAcceptsAPeriod ---------------------------------------

// smoke: core — every stats view answers for a period
func TestEveryViewAcceptsAPeriod(t *testing.T) {
	t.Parallel()
	views := []string{
		"state-board", "cost-per-change", "stage-leaderboard", "trend", "weekly-costs", "daily-costs",
	}
	for _, view := range views {
		t.Run(view, func(t *testing.T) {
			sts := &statsFake{}
			ts := newStatsTestServer(t, sts)
			status, env, body := getStats(t, ts, periodPath(view))
			if status != http.StatusOK {
				t.Fatalf("GET /api/v1/stats/%s: status %d, body %s", view, status, body)
			}
			if env.View != view {
				t.Errorf("view = %q, want %q", env.View, view)
			}
		})
	}
}

// TestReviewersWireCarriesNoDeferredShare pins that the reviewers view no
// longer carries a deferred share: nothing is deferred (KAN-862) -- nor,
// since KAN-989, the findings-per-dispatch or withdrawn share.
func TestReviewersWireCarriesNoDeferredShare(t *testing.T) {
	t.Parallel()
	sts := &statsFake{reviewers: []store.ReviewerRow{
		{Slot: "exp-failure-modes", Experimental: true, Description: "What the diff does under error, timeout and partial write",
			Dispatches: 4, Changes: 3, Critical: 1, Important: 2, Minor: 5},
	}}
	ts := newStatsTestServer(t, sts)
	status, _, body := getStats(t, ts, periodPath("reviewers"))
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	if strings.Contains(string(body), "deferredShare") {
		t.Errorf("reviewers body carries deferredShare: %s", body)
	}
	for _, gone := range []string{"withdrawnShare", "findingsPerDispatch"} {
		if strings.Contains(string(body), gone) {
			t.Errorf("reviewers body carries %s: %s", gone, body)
		}
	}
	if !strings.Contains(string(body), `"critical":1`) {
		t.Errorf("reviewers body lost critical: %s", body)
	}
}

// TestStatsReviewersProjects: reviewers?projects=1 carries each project's
// reviewer dispatch count; without it the aggregate does not run.
func TestStatsReviewersProjects(t *testing.T) {
	t.Parallel()
	sts := &statsFake{reviewerProjects: []store.ProjectDispatches{{ProjectKey: "p", Dispatches: 4}}}
	ts := newStatsTestServer(t, sts)

	status, _, body := getStats(t, ts, periodPath("reviewers")+"&project=p&projects=1")
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	var got struct {
		Projects json.RawMessage `json:"projects"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode: %v (body %s)", err, body)
	}
	if string(got.Projects) != `[{"projectKey":"p","dispatches":4}]` {
		t.Errorf("projects = %s, want [{\"projectKey\":\"p\",\"dispatches\":4}]", got.Projects)
	}

	for _, q := range []string{"", "&projects=0"} {
		sts.reviewerProjectsCalled = false
		status, _, body = getStats(t, ts, periodPath("reviewers")+q)
		if status != http.StatusOK {
			t.Fatalf("status %d, body %s", status, body)
		}
		if sts.reviewerProjectsCalled {
			t.Errorf("ReviewerProjects ran with query %q", q)
		}
	}
}

// TestStageLeaderboardMainFields: the route's rows carry mainCostUsd and
// mainSharePct, null when absent (decision leaderboard-main-columns).
func TestStageLeaderboardMainFields(t *testing.T) {
	t.Parallel()
	cost, share := 3.2, 45.6
	sts := &statsFake{stageLeaderboard: []store.StageLeaderboardRow{
		{Command: "/flow", Stage: "a", MainCostUSD: &cost, MainSharePct: &share},
		{Command: "/flow", Stage: "b"},
	}}
	ts := newStatsTestServer(t, sts)
	status, env, body := getStats(t, ts, periodPath("stage-leaderboard"))
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	var rows []map[string]any
	mustDecodeRows(t, env, body, &rows)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	if rows[0]["mainCostUsd"] != 3.2 || rows[0]["mainSharePct"] != 45.6 {
		t.Errorf("row a = %v, want mainCostUsd 3.2 mainSharePct 45.6", rows[0])
	}
	for _, k := range []string{"mainCostUsd", "mainSharePct"} {
		v, ok := rows[1][k]
		if !ok || v != nil {
			t.Errorf("row b %s = %v (present %v), want null", k, v, ok)
		}
	}
}

// TestStatsStageLeaderboardProjects: the stage-leaderboard response carries
// every project's spend in the window, whatever project its rows narrow to
// (decision leaderboard-project-chips-with-spend); no view but weekly-costs
// gains it.
func TestStatsStageLeaderboardProjects(t *testing.T) {
	t.Parallel()
	const key = "agents-a740d89c"
	sts := &statsFake{stageLeaderboardProjects: []store.ProjectSpend{{ProjectKey: key, TotalCostUSD: 12.5}}}
	ts := newStatsTestServer(t, sts)

	status, _, body := getStats(t, ts, periodPath("stage-leaderboard")+"&project="+key+"&projects=1")
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	var got struct {
		Projects []map[string]any `json:"projects"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode: %v (body %s)", err, body)
	}
	if len(got.Projects) != 1 || got.Projects[0]["projectKey"] != key || got.Projects[0]["totalCostUsd"] != 12.5 {
		t.Errorf("projects = %v, want [{projectKey %s totalCostUsd 12.5}]", got.Projects, key)
	}
	if !sts.projectsCalled {
		t.Error("StageLeaderboardProjects was not called")
	}
	if sts.lastProject == nil || *sts.lastProject != key {
		t.Errorf("rows project = %v, want %q", sts.lastProject, key)
	}

	// Without projects=1 (the view's previous-window call) the aggregate
	// does not run.
	sts.projectsCalled = false
	status, _, body = getStats(t, ts, periodPath("stage-leaderboard"))
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	if sts.projectsCalled {
		t.Error("StageLeaderboardProjects ran without projects=1")
	}
	status, _, body = getStats(t, ts, periodPath("stage-leaderboard")+"&projects=0")
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	if sts.projectsCalled {
		t.Error("StageLeaderboardProjects ran with projects=0")
	}

	status, _, body = getStats(t, ts, periodPath("trend"))
	if status != http.StatusOK {
		t.Fatalf("trend status %d, body %s", status, body)
	}
	var trend map[string]json.RawMessage
	if err := json.Unmarshal(body, &trend); err != nil {
		t.Fatalf("decode trend: %v", err)
	}
	if _, ok := trend["projects"]; ok {
		t.Errorf("trend body carries projects: %s", body)
	}
}

// TestStatsStageLeaderboardProjectsError: a failing projects aggregate
// fails the request rather than answering without chips.
func TestStatsStageLeaderboardProjectsError(t *testing.T) {
	t.Parallel()
	ts := newStatsTestServer(t, &statsFake{projectsErr: errors.New("boom")})
	status, _, body := getStats(t, ts, periodPath("stage-leaderboard")+"&projects=1")
	if status != http.StatusInternalServerError {
		t.Errorf("status %d, want 500 (body %s)", status, body)
	}
}

func TestStatsReviewerProjectsError(t *testing.T) {
	t.Parallel()
	ts := newStatsTestServer(t, &statsFake{reviewerProjectsErr: errors.New("boom")})
	status, _, body := getStats(t, ts, periodPath("reviewers")+"&projects=1")
	if status != http.StatusInternalServerError {
		t.Errorf("status %d, want 500 (body %s)", status, body)
	}
}

// --- TestEveryViewCarriesItsRealNumbersThrough (post-commit review F2) ---
//
// TestEveryViewAcceptsAPeriod, above, asserts only status and view name --
// it would pass even if every view's DTO conversion silently zeroed or
// transposed a field. Post-commit review proved that gap directly:
// swapping MeanCostUSD and MedianCostUSD in toStageLeaderboardDTOs left the
// entire suite green. Task 3's own store-layer aggregation already has
// hand-computed assertions against real Postgres (aggregate_test.go); what
// was never covered is the DTO layer this task adds on top of it. Each
// subtest below seeds one hand-picked, independently-chosen row per view
// -- distinct values in every field, so a swap or a dropped field cannot
// hide behind a coincidental match -- and asserts every field of the
// decoded response equals it exactly.
func TestEveryViewCarriesItsRealNumbersThrough(t *testing.T) {
	t.Parallel()
	t.Run("stage-leaderboard", func(t *testing.T) {
		sts := &statsFake{stageLeaderboard: []store.StageLeaderboardRow{
			{Command: "/flow", Stage: "SDD + TDD per task", RunCount: 5,
				MeanCostUSD: 11.25, MedianCostUSD: 9.5, P90CostUSD: 22.75, TotalCostUSD: 56.25},
		}}
		ts := newStatsTestServer(t, sts)
		status, env, body := getStats(t, ts, periodPath("stage-leaderboard"))
		if status != http.StatusOK {
			t.Fatalf("status %d, body %s", status, body)
		}
		var rows []struct {
			Command       string  `json:"command"`
			Stage         string  `json:"stage"`
			RunCount      int     `json:"runCount"`
			MeanCostUSD   float64 `json:"meanCostUsd"`
			MedianCostUSD float64 `json:"medianCostUsd"`
			P90CostUSD    float64 `json:"p90CostUsd"`
			TotalCostUSD  float64 `json:"totalCostUsd"`
		}
		mustDecodeRows(t, env, body, &rows)
		if len(rows) != 1 {
			t.Fatalf("rows = %d, want 1", len(rows))
		}
		got := rows[0]
		if got.RunCount != 5 || got.MeanCostUSD != 11.25 || got.MedianCostUSD != 9.5 || got.P90CostUSD != 22.75 ||
			got.TotalCostUSD != 56.25 {
			t.Errorf("got %+v, want RunCount=5 MeanCostUSD=11.25 MedianCostUSD=9.5 P90CostUSD=22.75 TotalCostUSD=56.25", got)
		}
	})

	t.Run("trend", func(t *testing.T) {
		week := time.Date(2026, 8, 12, 0, 0, 0, 0, time.UTC)
		sts := &statsFake{trendChanges: []store.TrendChange{
			{Week: week, Command: "/flow", ProjectKey: "agents-0a1b2c3d", CostUSD: 42.5},
			{Week: week, Command: "/flow-fast", ProjectKey: "gymie-7c1f238a", CostUSD: 0.25},
		}}
		ts := newStatsTestServer(t, sts)
		status, env, body := getStats(t, ts, periodPath("trend"))
		if status != http.StatusOK {
			t.Fatalf("status %d, body %s", status, body)
		}
		var rows []struct {
			Week       string  `json:"week"`
			Command    string  `json:"command"`
			ProjectKey string  `json:"projectKey"`
			CostUSD    float64 `json:"costUsd"`
		}
		mustDecodeRows(t, env, body, &rows)
		if len(rows) != 2 {
			t.Fatalf("rows = %d, want 2", len(rows))
		}
		if got := rows[0]; got.Week != "2026-08-12" || got.Command != "/flow" || got.ProjectKey != "agents-0a1b2c3d" || got.CostUSD != 42.5 {
			t.Errorf("rows[0] = %+v, want Week=2026-08-12 Command=/flow ProjectKey=agents-0a1b2c3d CostUSD=42.5", got)
		}
		if got := rows[1]; got.Week != "2026-08-12" || got.Command != "/flow-fast" || got.ProjectKey != "gymie-7c1f238a" || got.CostUSD != 0.25 {
			t.Errorf("rows[1] = %+v, want Week=2026-08-12 Command=/flow-fast ProjectKey=gymie-7c1f238a CostUSD=0.25", got)
		}
	})

	t.Run("weekly-costs", func(t *testing.T) {
		week := time.Date(2026, 8, 12, 0, 0, 0, 0, time.UTC)
		overall, planning, implement, review := 110.0, 10.0, 20.0, 30.0
		sts := &statsFake{weeklyCosts: []store.WeeklyCostPoint{
			{Week: week, OverallUSD: &overall, PlanningUSD: &planning, ImplementUSD: &implement, ReviewUSD: &review},
		}}
		ts := newStatsTestServer(t, sts)
		status, env, body := getStats(t, ts, periodPath("weekly-costs"))
		if status != http.StatusOK {
			t.Fatalf("status %d, body %s", status, body)
		}
		var rows []struct {
			Week              string   `json:"week"`
			OverallUSD        *float64 `json:"overallUsd"`
			PlanningUSD       *float64 `json:"planningUsd"`
			ImplementationUSD *float64 `json:"implementationUsd"`
			ReviewUSD         *float64 `json:"reviewUsd"`
			SelfReviewUSD     *float64 `json:"selfReviewUsd"`
		}
		mustDecodeRows(t, env, body, &rows)
		if len(rows) != 1 {
			t.Fatalf("rows = %d, want 1", len(rows))
		}
		got := rows[0]
		is := func(p *float64, want float64) bool { return p != nil && *p == want }
		if got.Week != "2026-08-12" || !is(got.OverallUSD, 110) || !is(got.PlanningUSD, 10) ||
			!is(got.ImplementationUSD, 20) || !is(got.ReviewUSD, 30) || got.SelfReviewUSD != nil {
			t.Errorf("got %+v, want Week=2026-08-12 Overall=110 Planning=10 Implementation=20 Review=30 SelfReview=null", got)
		}
	})

	t.Run("reviewers", func(t *testing.T) {
		sts := &statsFake{reviewers: []store.ReviewerRow{
			{Slot: "exp-failure-modes", Experimental: true, Description: "What the diff does under error, timeout and partial write",
				Dispatches: 4, Changes: 3, Critical: 1, Important: 2, Minor: 5,
				CostUSD: 0.5, PricedDispatches: 2, Withdrawn: 1},
		}}
		ts := newStatsTestServer(t, sts)
		status, env, body := getStats(t, ts, periodPath("reviewers"))
		if status != http.StatusOK {
			t.Fatalf("status %d, body %s", status, body)
		}
		var rows []struct {
			Slot         string  `json:"slot"`
			Experimental bool    `json:"experimental"`
			Description  string  `json:"description"`
			Dispatches   int     `json:"dispatches"`
			Changes      int     `json:"changes"`
			Critical     int     `json:"critical"`
			Important    int     `json:"important"`
			Minor        int     `json:"minor"`
			CostUSD      float64 `json:"costUsd"`
			Priced       int     `json:"pricedDispatches"`
			Withdrawn    int     `json:"withdrawn"`
		}
		mustDecodeRows(t, env, body, &rows)
		if len(rows) != 1 {
			t.Fatalf("rows = %d, want 1", len(rows))
		}
		got := rows[0]
		if got.Slot != "exp-failure-modes" || !got.Experimental ||
			got.Description != "What the diff does under error, timeout and partial write" ||
			got.Dispatches != 4 || got.Changes != 3 || got.Critical != 1 || got.Important != 2 || got.Minor != 5 ||
			got.CostUSD != 0.5 || got.Priced != 2 || got.Withdrawn != 1 {
			t.Errorf("got %+v, want the seeded exp-failure-modes row unchanged", got)
		}
	})

}

func mustDecodeRows(t *testing.T, env statsEnvelope, body []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(env.Rows, v); err != nil {
		t.Fatalf("decode rows: %v (body %s)", err, body)
	}
}

// --- TestEmptyPeriodReturnsEmptyNotError -------------------------------

func TestEmptyPeriodReturnsEmptyNotError(t *testing.T) {
	t.Parallel()
	// Telemetry exists (a run recorded well before and inside the queried
	// period), but this specific view's aggregation has nothing to report
	// for it -- costPerChange is left nil/empty on purpose. This must
	// succeed with an empty rows array, not an error.
	seededAt := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	sts := &statsFake{
		stageRuns: []statsRun{{
			run:        store.StageRun{ID: 1, StartedAt: seededAt, Command: "/flow", Stage: "x"},
			projectKey: "proj", changeName: "kan-1",
		}},
	}
	ts := newStatsTestServer(t, sts)
	status, env, body := getStats(t, ts, periodPath("cost-per-change"))
	if status != http.StatusOK {
		t.Fatalf("status = %d, body %s", status, body)
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(env.Rows, &rows); err != nil && string(env.Rows) != "null" {
		t.Fatalf("decode rows: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("rows = %d, want 0", len(rows))
	}
	if !env.Recorded {
		t.Errorf("Recorded = false, want true: telemetry exists before this period")
	}
}

// --- TestBoundaryConventionIsConsistentAcrossViews ---------------------

// TestBoundaryConventionIsConsistentAcrossViews exercises every one of the
// three stage-run-keyed views. A post-commit review mutation proved the
// gap this closes: changing StageLeaderboard's boundary from
// "sr.started_at < $2" to "<= $2" (internal/store/aggregate.go) left the
// *previous* version of this test green -- it only looped over
// cost-per-change, so a boundary divergence in stage-leaderboard
// went completely undetected, even though this test's own
// name claims to cover "every view".
//
// The live state board is deliberately excluded, not merely forgotten: it
// aggregates *changes* by their own updated_at (store.LiveStateBoard),
// never *stage runs* by started_at at all, so it has no started_at
// boundary for this fixture to exercise in the first place -- a genuinely
// different case, not an oversight.
//
// One stage run is seeded exactly on the boundary T, with a metrics bag and
// an owning change shaped to satisfy every remaining view's own WHERE
// clause (internal/store/aggregate.go): StageLeaderboard requires
// "cost_usd" present. CostPerChange imposes no such extra condition, so the
// same run and change satisfy both at once. The trend view buckets changes by
// their finish instant and refuses a project restriction, so it is not here.
func TestBoundaryConventionIsConsistentAcrossViews(t *testing.T) {
	t.Parallel()
	st := newIntegrationStore(t)
	projectKey := fmt.Sprintf("proj-boundary-%d", time.Now().UnixNano())
	roster := "light"
	if err := st.PutChange(context.Background(), store.Change{
		ProjectKey: projectKey, MainCheckoutPath: "/tmp/" + projectKey, Name: "kan-1",
		State: store.StateInProgress, ReviewPanelRoster: &roster,
		UpdatedAt: time.Now().UTC(), UpdatedBy: "test",
	}); err != nil {
		t.Fatalf("seed change: %v", err)
	}

	boundary := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)
	mustRunIntegrationStage(t, st, store.BeginStageInput{
		ProjectKey: projectKey, ChangeName: "kan-1", Harness: "claude-code",
		Command: "/flow", Stage: "SDD + TDD per task", StartedAt: boundary,
	}, json.RawMessage(`{"cost_usd":1.0,"models":{"claude-opus-4":{"cost_usd":1.0}}}`), boundary.Add(time.Minute))

	ts := newIntegrationTestServer(t, st)
	before := fmt.Sprintf("from=%s&to=%s",
		boundary.Add(-time.Hour).Format(time.RFC3339), boundary.Format(time.RFC3339))
	atAndAfter := fmt.Sprintf("from=%s&to=%s",
		boundary.Format(time.RFC3339), boundary.Add(time.Hour).Format(time.RFC3339))

	// The live state board is not in this loop -- see the doc comment above
	// for why it is a genuinely different case, not an omission.
	views := []string{
		"cost-per-change", "stage-leaderboard", "weekly-costs",
	}
	for _, view := range views {
		t.Run(view, func(t *testing.T) {
			status, env, body := getStats(t, ts, fmt.Sprintf("/api/v1/stats/%s?%s&project=%s", view, before, projectKey))
			if status != http.StatusOK {
				t.Fatalf("period before boundary: status %d, body %s", status, body)
			}
			var rowsBefore []json.RawMessage
			_ = json.Unmarshal(env.Rows, &rowsBefore)
			if len(rowsBefore) != 0 {
				t.Errorf("period [T-1h, T) reported %d rows for a run starting exactly at T, want 0 (half-open, start is not < T)", len(rowsBefore))
			}

			status, env, body = getStats(t, ts, fmt.Sprintf("/api/v1/stats/%s?%s&project=%s", view, atAndAfter, projectKey))
			if status != http.StatusOK {
				t.Fatalf("period at/after boundary: status %d, body %s", status, body)
			}
			var rowsAtAndAfter []json.RawMessage
			_ = json.Unmarshal(env.Rows, &rowsAtAndAfter)
			if len(rowsAtAndAfter) != 1 {
				t.Errorf("period [T, T+1h) reported %d rows for a run starting exactly at T, want 1", len(rowsAtAndAfter))
			}
		})
	}
}

// TestStatsTrendRefusesFilters pins decision trend-endpoint-refuses-filters:
// the trend rows are every project's whole-life change costs, so a model or
// a project restriction answers 400 before the store is asked.
func TestStatsTrendRefusesFilters(t *testing.T) {
	t.Parallel()
	for _, param := range []string{"&model=claude-opus-5", "&project=agents-0a1b2c3d"} {
		t.Run(param, func(t *testing.T) {
			sts := &statsFake{}
			ts := newStatsTestServer(t, sts)
			status, _, body := getStats(t, ts, periodPath("trend")+param)
			if status != http.StatusBadRequest {
				t.Fatalf("status %d, want 400, body %s", status, body)
			}
			if sts.trendCalled {
				t.Error("TrendFinishedChanges was called; the refusal must come before any store call")
			}
		})
	}
}

// --- TestProjectFilterRestrictsResults / TestNoProjectFilterAggregatesAcrossProjects ---

func TestProjectFilterRestrictsResults(t *testing.T) {
	t.Parallel()
	sts := &statsFake{}
	ts := newStatsTestServer(t, sts)
	status, env, body := getStats(t, ts, periodPath("cost-per-change")+"&project=kan-16")
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	if env.Project == nil || *env.Project != "kan-16" {
		t.Fatalf("response project = %v, want \"kan-16\"", env.Project)
	}
	if sts.lastProject == nil || *sts.lastProject != "kan-16" {
		t.Fatalf("store received project = %v, want \"kan-16\"", sts.lastProject)
	}
}

func TestNoProjectFilterAggregatesAcrossProjects(t *testing.T) {
	t.Parallel()
	sts := &statsFake{}
	ts := newStatsTestServer(t, sts)
	status, env, body := getStats(t, ts, periodPath("cost-per-change"))
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	if env.Project != nil {
		t.Fatalf("response project = %v, want nil (no filter)", env.Project)
	}
	if sts.lastProject != nil {
		t.Fatalf("store received project = %v, want nil", sts.lastProject)
	}
}

// TestStatsViewAcceptsProjectDisplayName asserts a "project" value that is
// a display name matching exactly one project resolves to that project's
// key before it reaches the store -- the stats-views requirement
// "A display name is filtered on".
func TestStatsViewAcceptsProjectDisplayName(t *testing.T) {
	t.Parallel()
	sts := &statsFake{projectKeysByDisplayName: map[string][]string{"agents": {"agents-a740d89c"}}}
	ts := newStatsTestServer(t, sts)

	status, env, body := getStats(t, ts, periodPath("cost-per-change")+"&project=agents")
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	if env.Project == nil || *env.Project != "agents-a740d89c" {
		t.Fatalf("response project = %v, want resolved key %q", env.Project, "agents-a740d89c")
	}
	if sts.lastProject == nil || *sts.lastProject != "agents-a740d89c" {
		t.Fatalf("store received project = %v, want resolved key %q", sts.lastProject, "agents-a740d89c")
	}
}

// TestStatsViewExactProjectKeyRunsNoResolutionQuery asserts a "project"
// value already carrying the derivation suffix is used unchanged, with no
// call to ProjectKeysByDisplayName at all -- the stats-views requirement
// "A full key is filtered on": "it is used as-is, with no resolution
// attempted".
func TestStatsViewExactProjectKeyRunsNoResolutionQuery(t *testing.T) {
	t.Parallel()
	sts := &statsFake{}
	ts := newStatsTestServer(t, sts)

	status, env, body := getStats(t, ts, periodPath("cost-per-change")+"&project=agents-a740d89c")
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	if env.Project == nil || *env.Project != "agents-a740d89c" {
		t.Fatalf("response project = %v, want %q unchanged", env.Project, "agents-a740d89c")
	}
	if len(sts.projectKeysByDisplayNameCalls) != 0 {
		t.Fatalf("ProjectKeysByDisplayName called with %v, want no calls for an exact key", sts.projectKeysByDisplayNameCalls)
	}
}

// TestStatsViewAmbiguousProjectDisplayNameReturns400 asserts a "project"
// value matching more than one project's display name is rejected with
// 400, naming the ambiguity and both candidate keys, rather than silently
// filtering by one of them.
func TestStatsViewAmbiguousProjectDisplayNameReturns400(t *testing.T) {
	t.Parallel()
	sts := &statsFake{projectKeysByDisplayName: map[string][]string{
		"agents": {"agents-a740d89c", "agents-7c1f238a"},
	}}
	ts := newStatsTestServer(t, sts)

	status, _, body := getStats(t, ts, periodPath("cost-per-change")+"&project=agents")
	if status != http.StatusBadRequest {
		t.Fatalf("status %d, want 400, body %s", status, body)
	}
	if !strings.Contains(string(body), "agents-a740d89c") || !strings.Contains(string(body), "agents-7c1f238a") {
		t.Fatalf("expected both candidate keys named in the body, got %q", body)
	}
}

// TestStatsViewProjectResolutionStoreFailureReturns500 asserts that a
// store failure inside ProjectKeysByDisplayName -- as opposed to a
// genuine client mistake like an ambiguous display name -- is reported as
// a logged 500 with a generic body, exactly like any other store failure
// this handler reports, rather than the 400 an ordinary parse failure
// gets. Before the fix, resolveProjectParam's propagated store error was
// indistinguishable from a parse error at this call site and was reported
// as 400 with the store's own internal text leaking into the body
// (post-commit review round 2, F5).
func TestStatsViewProjectResolutionStoreFailureReturns500(t *testing.T) {
	t.Parallel()
	sts := &statsFake{
		projectKeysByDisplayNameErr: errors.New(`store: project keys by display name "agents": connection refused`),
	}
	ts := newStatsTestServer(t, sts)

	status, _, body := getStats(t, ts, periodPath("cost-per-change")+"&project=agents")
	if status != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500, body %s", status, body)
	}
	if strings.Contains(string(body), "connection refused") {
		t.Fatalf("response body leaked internal store text: %s", body)
	}
}

// TestListModelsProjectResolutionStoreFailureReturns500 is
// TestStatsViewProjectResolutionStoreFailureReturns500's counterpart for
// GET /api/v1/models, which resolves its own "project" parameter through
// the same parsePeriodAndProject call (post-commit review round 2, F5).
func TestListModelsProjectResolutionStoreFailureReturns500(t *testing.T) {
	t.Parallel()
	sts := &statsFake{
		projectKeysByDisplayNameErr: errors.New(`store: project keys by display name "agents": connection refused`),
	}
	ts := newStatsTestServer(t, sts)

	status, body := doGetRaw(t, ts, fmt.Sprintf("/api/v1/models?from=%s&to=%s&project=agents", fromParam, toParam))
	if status != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500, body %s", status, body)
	}
	if strings.Contains(body, "connection refused") {
		t.Fatalf("response body leaked internal store text: %s", body)
	}
}

// TestStatsViewUnknownProjectPassesThroughUnchanged asserts a "project"
// value matching no project's display name at all is passed through
// unchanged, yielding no rows -- exactly as an unknown key already does --
// rather than being treated as an error.
func TestStatsViewUnknownProjectPassesThroughUnchanged(t *testing.T) {
	t.Parallel()
	sts := &statsFake{}
	ts := newStatsTestServer(t, sts)

	status, env, body := getStats(t, ts, periodPath("cost-per-change")+"&project=no-such-project")
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	if env.Project == nil || *env.Project != "no-such-project" {
		t.Fatalf("response project = %v, want %q unchanged", env.Project, "no-such-project")
	}
	if sts.lastProject == nil || *sts.lastProject != "no-such-project" {
		t.Fatalf("store received project = %v, want %q unchanged", sts.lastProject, "no-such-project")
	}
}

// --- TestPeriodBeforeAnyDataReportsNotRecorded --------------------------

func TestPeriodBeforeAnyDataReportsNotRecorded(t *testing.T) {
	t.Parallel()
	earliest := time.Date(2026, 8, 15, 0, 0, 0, 0, time.UTC)
	sts := &statsFake{
		stageRuns: []statsRun{{
			run:        store.StageRun{ID: 1, StartedAt: earliest, Command: "/flow", Stage: "x"},
			projectKey: "proj", changeName: "kan-1",
		}},
	}
	ts := newStatsTestServer(t, sts)

	t.Run("period entirely before the earliest recorded run", func(t *testing.T) {
		path := "/api/v1/stats/cost-per-change?from=2020-01-01T00:00:00Z&to=2020-02-01T00:00:00Z"
		status, env, body := getStats(t, ts, path)
		if status != http.StatusOK {
			t.Fatalf("status %d, body %s", status, body)
		}
		if env.Recorded {
			t.Errorf("Recorded = true, want false: period predates any telemetry")
		}
	})

	t.Run("period covering the earliest recorded run", func(t *testing.T) {
		path := "/api/v1/stats/cost-per-change?from=2026-08-01T00:00:00Z&to=2026-09-01T00:00:00Z"
		status, env, body := getStats(t, ts, path)
		if status != http.StatusOK {
			t.Fatalf("status %d, body %s", status, body)
		}
		if !env.Recorded {
			t.Errorf("Recorded = false, want true: period covers the earliest recorded run")
		}
	})

	t.Run("no telemetry recorded at all", func(t *testing.T) {
		empty := &statsFake{}
		ts2 := newStatsTestServer(t, empty)
		status, env, body := getStats(t, ts2, periodPath("cost-per-change"))
		if status != http.StatusOK {
			t.Fatalf("status %d, body %s", status, body)
		}
		if env.Recorded {
			t.Errorf("Recorded = true, want false: store has never recorded any stage run")
		}
	})
}

// --- TestThreeAbsenceStatesDoNotCollapse ---------------------------------
//
// Task 5's own non-negotiable rule: (a) no runs in the period, (b) runs
// recorded but none attributed, (c) attributed and measured at a real
// zero, asserted as three separate wire responses so that no two of them
// can render identically -- that collapse is the exact defect this task
// closes (tasks.md, "5 A recorded but unmeasured run is visible as such").
func TestThreeAbsenceStatesDoNotCollapse(t *testing.T) {
	t.Parallel()
	earliest := time.Date(2026, 8, 15, 0, 0, 0, 0, time.UTC)
	seeded := statsRun{
		run:        store.StageRun{ID: 1, StartedAt: earliest, Command: "/flow", Stage: "x"},
		projectKey: "proj", changeName: "kan-1",
	}

	t.Run("(a) no runs in the period at all: Recorded=false, Unmeasured=false", func(t *testing.T) {
		sts := &statsFake{stageRuns: []statsRun{seeded}}
		ts := newStatsTestServer(t, sts)
		status, env, body := getStats(t, ts, "/api/v1/stats/cost-per-change?from=2020-01-01T00:00:00Z&to=2020-02-01T00:00:00Z")
		if status != http.StatusOK {
			t.Fatalf("status %d, body %s", status, body)
		}
		if env.Recorded {
			t.Errorf("Recorded = true, want false: period predates any telemetry")
		}
		if env.Unmeasured {
			t.Errorf("Unmeasured = true, want false: a period with no runs at all is never reported as the unmeasured arm")
		}
	})

	t.Run("(b) runs recorded but none attributed: Recorded=true, Unmeasured=true", func(t *testing.T) {
		sts := &statsFake{stageRuns: []statsRun{seeded}, allRecordedRunsUnmeasured: true}
		ts := newStatsTestServer(t, sts)
		status, env, body := getStats(t, ts, periodPath("cost-per-change"))
		if status != http.StatusOK {
			t.Fatalf("status %d, body %s", status, body)
		}
		if !env.Recorded {
			t.Errorf("Recorded = false, want true: period covers the earliest recorded run")
		}
		if !env.Unmeasured {
			t.Errorf("Unmeasured = false, want true: the store reports every run in scope carries no measurement")
		}
	})

	t.Run("(c) attributed and measured as a real zero: Recorded=true, Unmeasured=false", func(t *testing.T) {
		sts := &statsFake{stageRuns: []statsRun{seeded}, allRecordedRunsUnmeasured: false}
		ts := newStatsTestServer(t, sts)
		status, env, body := getStats(t, ts, periodPath("cost-per-change"))
		if status != http.StatusOK {
			t.Fatalf("status %d, body %s", status, body)
		}
		if !env.Recorded {
			t.Errorf("Recorded = false, want true: period covers the earliest recorded run")
		}
		if env.Unmeasured {
			t.Errorf("Unmeasured = true, want false: at least one run in scope was measured, even at a real zero")
		}
	})
}

// TestUnmeasuredNeverComputedWhenPeriodPredatesTelemetry pins the guard in
// (*statsHandler).view: AllRecordedRunsUnmeasured is only called once
// Recorded is already true, so a period that predates all telemetry never
// even asks the store the unmeasured question -- asserted by never handing
// the fake a fixture that would let it answer true, and confirming the
// response still reports Unmeasured=false.
func TestUnmeasuredNeverComputedWhenPeriodPredatesTelemetry(t *testing.T) {
	t.Parallel()
	earliest := time.Date(2026, 8, 15, 0, 0, 0, 0, time.UTC)
	sts := &statsFake{
		stageRuns: []statsRun{{
			run:        store.StageRun{ID: 1, StartedAt: earliest, Command: "/flow", Stage: "x"},
			projectKey: "proj", changeName: "kan-1",
		}},
		allRecordedRunsUnmeasured: true, // would flip the assertion below if ever consulted
	}
	ts := newStatsTestServer(t, sts)
	status, env, body := getStats(t, ts, "/api/v1/stats/cost-per-change?from=2020-01-01T00:00:00Z&to=2020-02-01T00:00:00Z")
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	if env.Unmeasured {
		t.Errorf("Unmeasured = true, want false: the period predates telemetry, so the store's AllRecordedRunsUnmeasured must never have been consulted")
	}
}

// --- TestLiveStateBoardMatchesStatusOutput ------------------------------

func TestLiveStateBoardMatchesStatusOutput(t *testing.T) {
	t.Parallel()
	updatedAt := time.Date(2026, 8, 10, 9, 0, 0, 0, time.UTC)
	sts := &statsFake{
		liveStateBoard: []store.LiveStateRow{
			{ProjectKey: "agents", Name: "kan-1", State: store.StateStarted, UpdatedAt: updatedAt, UpdatedBy: "alice",
				RunCount: 3, CostUsd: 4.25, WallClockMs: 90000, Errors: 2},
			{ProjectKey: "agents", Name: "kan-2", State: store.StateInProgress, UpdatedAt: updatedAt, UpdatedBy: "bob"},
			{ProjectKey: "agents", Name: "kan-3", State: store.StateFinished, UpdatedAt: updatedAt, UpdatedBy: "carol"},
		},
	}
	ts := newStatsTestServer(t, sts)
	status, env, body := getStats(t, ts, periodPath("state-board"))
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}

	var rows []struct {
		Name        string  `json:"name"`
		State       string  `json:"state"`
		UpdatedBy   string  `json:"updatedBy"`
		NextCommand string  `json:"nextCommand"`
		RunCount    int     `json:"runCount"`
		CostUsd     float64 `json:"costUsd"`
		WallClockMs int64   `json:"wallClockMs"`
		Errors      int     `json:"errors"`
	}
	if err := json.Unmarshal(env.Rows, &rows); err != nil {
		t.Fatalf("decode rows: %v (body %s)", err, body)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
	// The run totals ride the wire beside updatedBy (design.md's
	// board-filter-in-spa).
	if got := rows[0]; got.UpdatedBy != "alice" || got.RunCount != 3 || got.CostUsd != 4.25 ||
		got.WallClockMs != 90000 || got.Errors != 2 {
		t.Errorf("kan-1 = %+v, want updatedBy alice and run totals 3 / 4.25 / 90000 / 2", got)
	}

	// This mapping is CLAUDE.md's own fixed three-state pipeline table,
	// restated here as the mechanical tie between the board and
	// /flow-status's report for the same record (spec: "the information
	// matches what /flow-status reports").
	//
	// The pipeline is ONE command, so STARTED and IN_PROGRESS both answer
	// `/flow`; only FINISHED, which is terminal, answers with nothing. The
	// earlier expectation here was the retired three-command pipeline's
	// per-state commands, and it pinned a dashboard that told its reader to
	// run commands that do not exist.
	want := map[string]string{"kan-1": "/flow", "kan-2": "/flow", "kan-3": ""}
	for _, r := range rows {
		if r.NextCommand != want[r.Name] {
			t.Errorf("%s (state %s): nextCommand = %q, want %q", r.Name, r.State, r.NextCommand, want[r.Name])
		}
	}
}

// --- TestListEndpointsAcceptFilterSortSearchPage ------------------------

func TestListEndpointsAcceptFilterSortSearchPage(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	sts := &statsFake{
		stageRuns: []statsRun{
			{run: store.StageRun{ID: 1, Command: "/flow", Stage: "a", StartedAt: base}, projectKey: "p", changeName: "kan-1"},
			{run: store.StageRun{ID: 2, Command: "/flow", Stage: "b", StartedAt: base.Add(time.Hour)}, projectKey: "p", changeName: "kan-1"},
			{run: store.StageRun{ID: 3, Command: "/flow-fast", Stage: "c", StartedAt: base.Add(2 * time.Hour)}, projectKey: "p", changeName: "kan-1"},
		},
	}
	ts := newStatsTestServer(t, sts)

	status, body := doGetRaw(t, ts, "/api/v1/stage-runs?command=/flow&q=term&sort=-started_at&limit=1&offset=0")
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}

	// filter: command was translated into a store.Filter for "command".
	foundCommandFilter := false
	for _, f := range sts.lastQuery.Filters {
		if f.Field == "command" && f.Value == "/flow" {
			foundCommandFilter = true
		}
	}
	if !foundCommandFilter {
		t.Errorf("Filters = %+v, want a command=/flow filter", sts.lastQuery.Filters)
	}
	// search: q became Query.Search.
	if sts.lastQuery.Search != "term" {
		t.Errorf("Search = %q, want %q", sts.lastQuery.Search, "term")
	}
	// sort: "-started_at" became a descending SortKey on started_at.
	if len(sts.lastQuery.Sort) != 1 || sts.lastQuery.Sort[0].Field != "started_at" || !sts.lastQuery.Sort[0].Desc {
		t.Errorf("Sort = %+v, want one descending SortKey on started_at", sts.lastQuery.Sort)
	}
	// page: limit/offset were carried through.
	if sts.lastQuery.Limit != 1 || sts.lastQuery.Offset != 0 {
		t.Errorf("Limit/Offset = %d/%d, want 1/0", sts.lastQuery.Limit, sts.lastQuery.Offset)
	}

	var resp struct {
		Total     int `json:"total"`
		StageRuns []struct {
			StageRunID int64  `json:"stageRunId"`
			Command    string `json:"command"`
		} `json:"stageRuns"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("decode: %v (body %s)", err, body)
	}
	// Two runs match command=/flow; limit=1 pages down to one, and
	// Total still reports the unpaged match count of 2.
	if resp.Total != 2 {
		t.Errorf("total = %d, want 2", resp.Total)
	}
	if len(resp.StageRuns) != 1 {
		t.Fatalf("stageRuns = %d, want 1", len(resp.StageRuns))
	}
	if resp.StageRuns[0].StageRunID != 2 {
		t.Errorf("stageRuns[0].stageRunId = %d, want 2 (started_at DESC picks the later /flow run first)", resp.StageRuns[0].StageRunID)
	}
}

// TestListStageRunsCarriesChangeNameAndProject pins the response fields
// the flow-active-change hook's query reads (KAN-537): a stage run row
// names the change it belongs to, by name and project, so a caller that
// can filter by session can also learn the change without a second
// lookup. A row with no owning change carries neither field.
func TestListStageRunsCarriesChangeNameAndProject(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	sts := &statsFake{
		stageRuns: []statsRun{
			{run: store.StageRun{ID: 1, Command: "/flow", Stage: "a", StartedAt: base}, projectKey: "p", changeName: "kan-1"},
			// An unattached plan session: no change name, its own project.
			{run: store.StageRun{ID: 2, Command: "/flow", Stage: "plan.session", StartedAt: base}, projectKey: "p"},
		},
	}
	ts := newStatsTestServer(t, sts)

	status, body := doGetRaw(t, ts, "/api/v1/stage-runs?sort=-started_at")
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}

	var resp struct {
		StageRuns []struct {
			StageRunID int64   `json:"stageRunId"`
			ChangeName *string `json:"changeName"`
			ProjectKey *string `json:"projectKey"`
		} `json:"stageRuns"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("decode: %v (body %s)", err, body)
	}
	if len(resp.StageRuns) != 2 {
		t.Fatalf("stageRuns = %d, want 2", len(resp.StageRuns))
	}
	byID := map[int64]struct {
		ChangeName *string
		ProjectKey *string
	}{}
	for _, r := range resp.StageRuns {
		byID[r.StageRunID] = struct {
			ChangeName *string
			ProjectKey *string
		}{r.ChangeName, r.ProjectKey}
	}
	if got := byID[1]; got.ChangeName == nil || *got.ChangeName != "kan-1" || got.ProjectKey == nil || *got.ProjectKey != "p" {
		t.Errorf("run 1 changeName/projectKey = %v/%v, want kan-1/p", got.ChangeName, got.ProjectKey)
	}
	if got := byID[2]; got.ChangeName != nil {
		t.Errorf("run 2 (unattached) changeName = %v, want absent", *got.ChangeName)
	}
	if got := byID[2]; got.ProjectKey == nil || *got.ProjectKey != "p" {
		t.Errorf("run 2 (unattached) projectKey = %v, want p (the plan session's own)", got.ProjectKey)
	}
}

// TestListStageRunsCarriesSessionToken pins the field
// flow-guard hook enforce-agent-baseline reads to begin a dispatch row itself
// (KAN-1115): a run begun with a session token carries it, and a run begun
// with none omits the key.
func TestListStageRunsCarriesSessionToken(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	token := "mf-t1"
	sts := &statsFake{
		stageRuns: []statsRun{
			{run: store.StageRun{ID: 1, Command: "/flow", Stage: "a", StartedAt: base, SessionToken: &token}, projectKey: "p", changeName: "kan-1"},
			{run: store.StageRun{ID: 2, Command: "/flow", Stage: "b", StartedAt: base}, projectKey: "p", changeName: "kan-1"},
		},
	}
	ts := newStatsTestServer(t, sts)

	status, body := doGetRaw(t, ts, "/api/v1/stage-runs?sort=-started_at")
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}

	var resp struct {
		StageRuns []map[string]json.RawMessage `json:"stageRuns"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("decode: %v (body %s)", err, body)
	}
	if len(resp.StageRuns) != 2 {
		t.Fatalf("stageRuns = %d, want 2", len(resp.StageRuns))
	}
	byID := map[string]map[string]json.RawMessage{}
	for _, r := range resp.StageRuns {
		byID[string(r["stageRunId"])] = r
	}
	if got := string(byID["1"]["sessionToken"]); got != `"mf-t1"` {
		t.Errorf("run 1 sessionToken = %s, want \"mf-t1\"", got)
	}
	if got, ok := byID["2"]["sessionToken"]; ok {
		t.Errorf("run 2 (no token) sessionToken = %s, want the key absent", got)
	}
}

// TestNegativeLimitAtHTTPBoundaryIsRejected is post-commit review finding
// F3: store.NoLimit is -1, an internal sentinel documented on the Query
// type as disabling paging entirely -- it was never meant to be reachable
// by a caller-supplied HTTP value. Before parseLimit existed, "limit=-1"
// resolved to that exact sentinel and produced every matching row with no
// LIMIT clause at all, defeating pagination. This is reproduced against
// GET /api/v1/stage-runs (this task's new endpoint) and GET
// /api/v1/changes (task 4's pre-existing endpoint, which had the identical
// gap -- the fix in changes.go's parseChangeQuery closes it there too).
func TestNegativeLimitAtHTTPBoundaryIsRejected(t *testing.T) {
	t.Parallel()
	t.Run("stage-runs", func(t *testing.T) {
		sts := &statsFake{stageRuns: []statsRun{
			{run: store.StageRun{ID: 1, Command: "/flow"}, projectKey: "p", changeName: "kan-1"},
		}}
		ts := newStatsTestServer(t, sts)
		status, body := doGetRaw(t, ts, "/api/v1/stage-runs?limit=-1")
		if status != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body %s", status, body)
		}
	})

	t.Run("changes", func(t *testing.T) {
		fs := newFakeStore()
		cfg := config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}
		srv, err := api.New(cfg, fs, fs, fs, fs, nil)
		if err != nil {
			t.Fatalf("api.New: %v", err)
		}
		ts := httptest.NewServer(srv.Handler())
		defer ts.Close()

		status, body := doGetRaw(t, ts, "/api/v1/changes?limit=-1")
		if status != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body %s", status, body)
		}
	})
}

func doGetRaw(t *testing.T, ts *httptest.Server, path string) (int, string) {
	t.Helper()
	resp, err := http.Get(ts.URL + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	var body []byte
	buf := make([]byte, 65536)
	for {
		n, err := resp.Body.Read(buf)
		body = append(body, buf[:n]...)
		if err != nil {
			break
		}
	}
	return resp.StatusCode, string(body)
}

// --- TestUnknownQueryFieldReturns400NamingIt ----------------------------

func TestUnknownQueryFieldReturns400NamingIt(t *testing.T) {
	t.Parallel()
	t.Run("stage-runs list: unknown filter field", func(t *testing.T) {
		sts := &statsFake{
			queryStageRunsErr: fmt.Errorf("%w: filter %q not recognised; accepted: command, stage, project", store.ErrUnknownField, "bogus"),
		}
		ts := newStatsTestServer(t, sts)
		status, body := doGetRaw(t, ts, "/api/v1/stage-runs?bogus=1")
		if status != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body %s", status, body)
		}
		if !contains(body, "bogus") {
			t.Errorf("body %q does not name the rejected field %q", body, "bogus")
		}
	})

	t.Run("stats view: unrecognised query parameter", func(t *testing.T) {
		sts := &statsFake{}
		ts := newStatsTestServer(t, sts)
		status, body := doGetRaw(t, ts, periodPath("cost-per-change")+"&bogus=1")
		if status != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body %s", status, body)
		}
		if !contains(body, "bogus") {
			t.Errorf("body %q does not name the rejected parameter %q", body, "bogus")
		}
	})

	t.Run("stats view: unrecognised view name", func(t *testing.T) {
		sts := &statsFake{}
		ts := newStatsTestServer(t, sts)
		status, body := doGetRaw(t, ts, "/api/v1/stats/nonsense?from="+fromParam+"&to="+toParam)
		if status != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body %s", status, body)
		}
		if !contains(body, "nonsense") {
			t.Errorf("body %q does not name the rejected view %q", body, "nonsense")
		}
	})
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (func() bool {
		for i := 0; i+len(substr) <= len(s); i++ {
			if s[i:i+len(substr)] == substr {
				return true
			}
		}
		return false
	})()
}

// --- period validation ---------------------------------------------------

func TestStatsViewRequiresFromAndTo(t *testing.T) {
	t.Parallel()
	sts := &statsFake{}
	ts := newStatsTestServer(t, sts)
	status, body := doGetRaw(t, ts, "/api/v1/stats/cost-per-change")
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body %s", status, body)
	}
}

// TestStatsViewRejectsToBeforeFrom is post-commit review finding F6: a
// period whose "to" precedes its "from" was verified by hand to return 400
// but had no test defending it.
func TestStatsViewRejectsToBeforeFrom(t *testing.T) {
	t.Parallel()
	sts := &statsFake{}
	ts := newStatsTestServer(t, sts)
	status, body := doGetRaw(t, ts, "/api/v1/stats/cost-per-change?from=2026-09-01T00:00:00Z&to=2026-08-01T00:00:00Z")
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body %s", status, body)
	}
	if !contains(body, "before") {
		t.Errorf("body %q does not explain that to precedes from", body)
	}
}

// --- statsWriteTimeout: a slow aggregation gets a clean 503, never a
// truncated body -----------------------------------------------------------

// slowStatsFake blocks CostPerChange until the request's context is done,
// simulating an aggregation that runs past statsWriteTimeout.
type slowStatsFake struct {
	statsFake
}

func (f *slowStatsFake) CostPerChange(ctx context.Context, _ store.Period, _, _, _ *string) ([]store.CostPerChangeRow, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// The server runs on a 50ms stats timeout (export_test.go's
// WithStatsTimeout) instead of statsWriteTimeout's 20s: what is proven is
// the TimeoutHandler's clean, daemon-headed 503, not the 20s figure.
func TestStatsViewTimesOutCleanly(t *testing.T) {
	t.Parallel()
	sts := &slowStatsFake{}
	ts := newStatsTestServer(t, sts, api.WithStatsTimeout(50*time.Millisecond))
	start := time.Now()

	resp, err := http.Get(ts.URL + periodPath("cost-per-change"))
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	elapsed := time.Since(start)

	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body %s (after %s)", resp.StatusCode, body, elapsed)
	}
	if elapsed > 25*time.Second {
		t.Errorf("took %s to time out, want well under statsWriteTimeout's slack", elapsed)
	}
	// Post-commit review finding F5: internal/client treats a response
	// with no Flow-Daemon header as "the daemon is unreachable" and
	// takes the journal fallback (server.go's withDaemonHeader, and the
	// client's own doc comment on why it insists on this header). A 503
	// from http.TimeoutHandler is written by net/http's own machinery,
	// not by this package's handler code, so it is not automatically
	// guaranteed to carry a header withDaemonHeader set before the
	// handler ever started -- this is what would silently regress a
	// clean timeout into "flowd looks dead" for the CLI.
	if got := resp.Header.Get(api.DaemonHeader); got != api.DaemonHeaderValue {
		t.Errorf("Flow-Daemon header = %q, want %q -- a 503 timeout must still look like a daemon answer, not an unreachable one", got, api.DaemonHeaderValue)
	}
}

// ==========================================================================
// Integration tests against a real PostgreSQL (the flow-postgres compose
// stack, task 1): the new arithmetic this task adds outside store's own
// already-reviewed SQL -- costPerChangeByRepo's per-repository sums, and
// the multi-repo "one row by default" claim -- is exercised here with
// hand-computed totals, per this task's own testing standard: a fake
// proves the HTTP layer forwards whatever it is told, never that the
// numbers it is told are the right ones.
// ==========================================================================

// TestMain drops the package's template database once every test has run.
func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// newIntegrationStore opens a store on a throwaway, migrated database -- a copy of
// the package's one migrated template (internal/storetest) -- and registers
// its Close and the database's drop as test cleanup. It skips cleanly when
// the stack is not reachable.
func newIntegrationStore(t *testing.T) *store.Store {
	t.Helper()
	return storetest.NewStore(t)
}

// newIntegrationTestServer wires a server whose every store dependency is
// the real, migrated *store.Store the caller already holds -- the record
// store included. It used to pass a fake for that one, which meant the
// records routes were the only routes this harness could not exercise
// against Postgres at all, for no reason beyond the order the parameters
// were added in: *store.Store satisfies api.RecordStore, and a compile-time
// assertion in internal/api already says so.
func newIntegrationTestServer(t *testing.T, st *store.Store) *httptest.Server {
	t.Helper()
	cfg := config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}
	srv, err := api.New(cfg, st, st, st, st, nil)
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

// UpdatedAt is a fixed instant, not time.Now(): every caller's own period
// window is hardcoded around 2026-08, and a live wall-clock timestamp
// eventually rolls past that window's fixed upper bound -- exactly what
// made TestMultiRepoChangeIsOneRowInEveryView's state-board assertion fail
// once the real date reached 2026-09-01, with no change to the seeded
// data or the code under test.
var integrationChangeUpdatedAt = time.Date(2026, 8, 15, 0, 0, 0, 0, time.UTC)

func mustPutIntegrationChange(t *testing.T, st *store.Store, projectKey, name string, repos []store.Repo) {
	t.Helper()
	err := st.PutChange(context.Background(), store.Change{
		ProjectKey:       projectKey,
		MainCheckoutPath: "/tmp/" + projectKey,
		Name:             name,
		State:            store.StateInProgress,
		Repos:            repos,
		UpdatedAt:        integrationChangeUpdatedAt,
		UpdatedBy:        "test",
	})
	if err != nil {
		t.Fatalf("seed change %s/%s: %v", projectKey, name, err)
	}
}

func mustRunIntegrationStage(t *testing.T, st *store.Store, in store.BeginStageInput, metrics json.RawMessage, endedAt time.Time) store.StageRun {
	t.Helper()
	ctx := context.Background()
	run, err := st.BeginStage(ctx, in)
	if err != nil {
		t.Fatalf("BeginStage: %v", err)
	}
	if metrics != nil {
		if err := st.MergeMetrics(ctx, run.ID, metrics); err != nil {
			t.Fatalf("MergeMetrics: %v", err)
		}
	}
	if err := st.EndStage(ctx, run.ID, endedAt, "completed"); err != nil {
		t.Fatalf("EndStage: %v", err)
	}
	got, err := st.GetStageRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetStageRun: %v", err)
	}
	return got
}

// TestMultiRepoChangeIsOneRowInEveryView seeds one change spanning two
// repositories, with one stage run recorded in each, and asserts that both
// the cost-per-change and state-board views report it as a single row --
// design.md: "a two-repository change is one row here, never two" --
// with hand-computed totals (RunCount=2, TotalCostUSD=2.0+3.0=5.0), not
// merely "some row came back".
func TestMultiRepoChangeIsOneRowInEveryView(t *testing.T) {
	t.Parallel()
	st := newIntegrationStore(t)
	projectKey := fmt.Sprintf("proj-multirepo-%d", time.Now().UnixNano())
	repoA, repoB := "/repos/a", "/repos/b"
	mustPutIntegrationChange(t, st, projectKey, "kan-1", []store.Repo{{RepoRoot: repoA}, {RepoRoot: repoB}})

	started := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC)
	mustRunIntegrationStage(t, st, store.BeginStageInput{
		ProjectKey: projectKey, ChangeName: "kan-1", RepoRoot: &repoA, Harness: "claude-code",
		Command: "/flow", Stage: "SDD + TDD per task", StartedAt: started,
	}, json.RawMessage(`{"cost_usd":2.0,"tokens":{"input":100}}`), started.Add(time.Minute))
	mustRunIntegrationStage(t, st, store.BeginStageInput{
		ProjectKey: projectKey, ChangeName: "kan-1", RepoRoot: &repoB, Harness: "claude-code",
		Command: "/flow", Stage: "SDD + TDD per task", StartedAt: started.Add(2 * time.Minute),
	}, json.RawMessage(`{"cost_usd":3.0,"tokens":{"input":200}}`), started.Add(3*time.Minute))

	ts := newIntegrationTestServer(t, st)
	period := "from=2026-08-01T00:00:00Z&to=2026-09-01T00:00:00Z"

	status, env, body := getStats(t, ts, fmt.Sprintf("/api/v1/stats/cost-per-change?%s&project=%s", period, projectKey))
	if status != http.StatusOK {
		t.Fatalf("cost-per-change: status %d, body %s", status, body)
	}
	var costRows []struct {
		RunCount     int      `json:"runCount"`
		TotalCostUSD *float64 `json:"totalCostUsd"`
	}
	if err := json.Unmarshal(env.Rows, &costRows); err != nil {
		t.Fatalf("decode cost-per-change rows: %v (body %s)", err, body)
	}
	if len(costRows) != 1 {
		t.Fatalf("cost-per-change rows = %d, want 1 (a two-repository change is one row)", len(costRows))
	}
	if costRows[0].RunCount != 2 {
		t.Errorf("RunCount = %d, want 2", costRows[0].RunCount)
	}
	if costRows[0].TotalCostUSD == nil || *costRows[0].TotalCostUSD != 5.0 {
		t.Errorf("TotalCostUSD = %v, want 5.0 (2.0 + 3.0)", costRows[0].TotalCostUSD)
	}

	status, env, body = getStats(t, ts, fmt.Sprintf("/api/v1/stats/state-board?%s&project=%s", period, projectKey))
	if status != http.StatusOK {
		t.Fatalf("state-board: status %d, body %s", status, body)
	}
	var boardRows []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(env.Rows, &boardRows); err != nil {
		t.Fatalf("decode state-board rows: %v (body %s)", err, body)
	}
	if len(boardRows) != 1 {
		t.Fatalf("state-board rows = %d, want 1", len(boardRows))
	}
}

// --- task 21: the model filter -------------------------------------------

// TestModelRestrictionRejectedOnStateBoard is
// the stats-views requirement "A model restriction on the live
// state board" scenario: the state board's rows are changes, not stage
// runs, so a model parameter is rejected outright rather than silently
// accepted and ignored -- the one outcome the round's own spec forbids.
// It must name the view, the same posture an unrecognised breakdown or
// query parameter already takes elsewhere in this file, and it must never
// reach the store at all: sts.aggErr would fail the request a different,
// wrong way if this rejection happened downstream instead of before any
// store call.
func TestModelRestrictionRejectedOnStateBoard(t *testing.T) {
	t.Parallel()
	sts := &statsFake{}
	ts := newStatsTestServer(t, sts)
	status, body := doGetRaw(t, ts, periodPath("state-board")+"&model=claude-opus-5")
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body %s", status, body)
	}
	if !contains(body, "state-board") {
		t.Errorf("body %q does not name the rejected view", body)
	}
	if sts.lastProject != nil || sts.lastModel != nil {
		t.Errorf("store was called (lastProject=%v, lastModel=%v) -- the rejection must happen before any store call", sts.lastProject, sts.lastModel)
	}
}

// TestModelParamAcceptedAndPassedThroughOnEveryStageRunView iterates the
// views whose rows are stage runs (every view except state-board and trend,
// covered separately above) and asserts a "model" query parameter reaches
// the store call unchanged, for each one -- not spot-checked, per this
// task's own non-negotiable requirement that the filter be honoured on
// every one of the three, iterated.
func TestModelParamAcceptedAndPassedThroughOnEveryStageRunView(t *testing.T) {
	t.Parallel()
	views := []string{
		"cost-per-change", "stage-leaderboard", "weekly-costs",
	}
	for _, view := range views {
		t.Run(view, func(t *testing.T) {
			sts := &statsFake{}
			ts := newStatsTestServer(t, sts)
			status, env, body := getStats(t, ts, periodPath(view)+"&model=claude-opus-5")
			if status != http.StatusOK {
				t.Fatalf("GET /api/v1/stats/%s?model=...: status %d, body %s", view, status, body)
			}
			if sts.lastModel == nil || *sts.lastModel != "claude-opus-5" {
				t.Errorf("store received model=%v, want \"claude-opus-5\"", sts.lastModel)
			}
			if env.Model == nil || *env.Model != "claude-opus-5" {
				t.Errorf("response model = %v, want \"claude-opus-5\" echoed back", env.Model)
			}
		})
	}
}

// TestExcludedNoModelPresentOnlyWhenAModelFilterWasApplied is this task's
// own absence-is-never-zero rule applied to its newest field: an
// unfiltered request must carry no "excludedNoModel" key at all (never a
// zero standing in for "not applicable"), and a filtered request must
// always carry the key, including when the excluded count is genuinely
// zero -- both cases asserted against the same statsFake so a regression
// toward either wrong shape (always present, or omitted-on-zero) fails
// here.
func TestExcludedNoModelPresentOnlyWhenAModelFilterWasApplied(t *testing.T) {
	t.Parallel()
	t.Run("unfiltered: absent", func(t *testing.T) {
		sts := &statsFake{countRunsWithoutModel: 7} // must not leak through unfiltered
		ts := newStatsTestServer(t, sts)
		_, body := doGetRaw(t, ts, periodPath("cost-per-change"))
		if contains(body, "excludedNoModel") {
			t.Errorf("unfiltered response body carries \"excludedNoModel\", want it entirely absent: %s", body)
		}
	})

	t.Run("filtered, non-zero: present with the real count", func(t *testing.T) {
		sts := &statsFake{countRunsWithoutModel: 3}
		ts := newStatsTestServer(t, sts)
		status, env, body := getStats(t, ts, periodPath("cost-per-change")+"&model=claude-opus-5")
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200; body %s", status, body)
		}
		if env.ExcludedNoModel == nil || *env.ExcludedNoModel != 3 {
			t.Errorf("excludedNoModel = %v, want 3", env.ExcludedNoModel)
		}
	})

	t.Run("filtered, genuinely zero: present as 0, not absent", func(t *testing.T) {
		sts := &statsFake{countRunsWithoutModel: 0}
		ts := newStatsTestServer(t, sts)
		status, env, body := getStats(t, ts, periodPath("cost-per-change")+"&model=claude-opus-5")
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200; body %s", status, body)
		}
		if !contains(string(body), `"excludedNoModel":0`) {
			t.Errorf("body does not carry an explicit excludedNoModel:0, want the genuinely-zero case distinguishable from absence: %s", body)
		}
		if env.ExcludedNoModel == nil || *env.ExcludedNoModel != 0 {
			t.Errorf("excludedNoModel = %v, want a present 0", env.ExcludedNoModel)
		}
	})
}

// --- GET /api/v1/models ---------------------------------------------------

type modelsEnvelope struct {
	From    string   `json:"from"`
	To      string   `json:"to"`
	Project *string  `json:"project"`
	Models  []string `json:"models"`
}

func getModels(t *testing.T, ts *httptest.Server, path string) (int, modelsEnvelope, []byte) {
	t.Helper()
	status, body := doGetRaw(t, ts, path)
	if status != http.StatusOK {
		return status, modelsEnvelope{}, []byte(body)
	}
	var env modelsEnvelope
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		t.Fatalf("decode response for %s: %v (body: %s)", path, err, body)
	}
	return status, env, []byte(body)
}

// TestListModelsRoute exercises GET /api/v1/models against a statsFake
// carrying a known set -- the route's own wiring, request validation and
// wire shape -- store.ListModels' own arithmetic (period, project scoping,
// sorting) is aggregate_test.go's TestListModels, against real Postgres.
func TestListModelsRoute(t *testing.T) {
	t.Parallel()
	t.Run("returns the fake's models", func(t *testing.T) {
		sts := &statsFake{models: []string{"claude-opus-5", "claude-sonnet-5"}}
		ts := newStatsTestServer(t, sts)
		status, env, body := getModels(t, ts, fmt.Sprintf("/api/v1/models?from=%s&to=%s", fromParam, toParam))
		if status != http.StatusOK {
			t.Fatalf("status = %d, want 200; body %s", status, body)
		}
		if len(env.Models) != 2 || env.Models[0] != "claude-opus-5" || env.Models[1] != "claude-sonnet-5" {
			t.Errorf("models = %v, want [claude-opus-5 claude-sonnet-5]", env.Models)
		}
	})

	t.Run("requires from and to", func(t *testing.T) {
		sts := &statsFake{}
		ts := newStatsTestServer(t, sts)
		status, body := doGetRaw(t, ts, "/api/v1/models")
		if status != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body %s", status, body)
		}
	})

	t.Run("rejects an unrecognised parameter, naming it", func(t *testing.T) {
		sts := &statsFake{}
		ts := newStatsTestServer(t, sts)
		status, body := doGetRaw(t, ts, fmt.Sprintf("/api/v1/models?from=%s&to=%s&bogus=1", fromParam, toParam))
		if status != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body %s", status, body)
		}
		if !contains(body, "bogus") {
			t.Errorf("body %q does not name the rejected parameter", body)
		}
	})

	t.Run("carries the daemon header, like every other route", func(t *testing.T) {
		sts := &statsFake{}
		ts := newStatsTestServer(t, sts)
		resp, err := http.Get(ts.URL + fmt.Sprintf("/api/v1/models?from=%s&to=%s", fromParam, toParam))
		if err != nil {
			t.Fatalf("GET: %v", err)
		}
		defer resp.Body.Close()
		if resp.Header.Get(api.DaemonHeader) != api.DaemonHeaderValue {
			t.Errorf("%s header = %q, want %q", api.DaemonHeader, resp.Header.Get(api.DaemonHeader), api.DaemonHeaderValue)
		}
	})
}

// --- task 21, step 5: "change" alone on cost-per-change -------------------

// TestCostPerChangeAcceptsChangeAlone is task 21, step 5's own scenario,
// against a real store: before this step, only breakdown=repo ever read
// "change" -- a bare "change" parameter on cost-per-change was accepted
// (it was already in statsQueryParams) and then silently ignored, which is
// exactly the shape this file's own header comment forbids everywhere
// else. Two changes are seeded in one project, each with its own stage
// run; a request naming one change by name, with no breakdown, must
// return only that change's own row.
func TestCostPerChangeAcceptsChangeAlone(t *testing.T) {
	t.Parallel()
	st := newIntegrationStore(t)
	projectKey := fmt.Sprintf("proj-change-alone-%d", time.Now().UnixNano())
	mustPutIntegrationChange(t, st, projectKey, "kan-1", nil)
	mustPutIntegrationChange(t, st, projectKey, "kan-2", nil)
	ts := newIntegrationTestServer(t, st)

	started := time.Date(2026, 8, 10, 0, 0, 0, 0, time.UTC)
	mustRunIntegrationStage(t, st, store.BeginStageInput{
		ProjectKey: projectKey, ChangeName: "kan-1", Harness: "claude-code",
		SessionID: sptr("s-kan-1"), Command: "/flow", Stage: "SDD + TDD per task",
		StartedAt: started,
	}, json.RawMessage(`{"cost_usd":1.5}`), started.Add(time.Minute))
	mustRunIntegrationStage(t, st, store.BeginStageInput{
		ProjectKey: projectKey, ChangeName: "kan-2", Harness: "claude-code",
		SessionID: sptr("s-kan-2"), Command: "/flow", Stage: "SDD + TDD per task",
		StartedAt: started,
	}, json.RawMessage(`{"cost_usd":9}`), started.Add(time.Minute))

	period := "from=2026-08-01T00:00:00Z&to=2026-09-01T00:00:00Z"
	path := fmt.Sprintf("/api/v1/stats/cost-per-change?%s&project=%s&change=kan-1", period, projectKey)
	status, env, body := getStats(t, ts, path)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", status, body)
	}

	var rows []struct {
		ChangeName   string   `json:"changeName"`
		TotalCostUSD *float64 `json:"totalCostUsd"`
	}
	if err := json.Unmarshal(env.Rows, &rows); err != nil {
		t.Fatalf("decode rows: %v (body %s)", err, body)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1 (only kan-1)", len(rows))
	}
	if rows[0].ChangeName != "kan-1" {
		t.Errorf("changeName = %q, want kan-1", rows[0].ChangeName)
	}
	if rows[0].TotalCostUSD == nil || *rows[0].TotalCostUSD != 1.5 {
		t.Errorf("totalCostUsd = %v, want 1.5 (kan-1's own row, not kan-2's)", rows[0].TotalCostUSD)
	}
}

// sptr is *string's own ptr helper for this file, distinct from the
// store package's own generic ptr[T] (internal/store/changes_test.go),
// which this package cannot reach.
func sptr(v string) *string { return &v }

// TestStatsSelfReviewView asserts the self-review view's wire shape: one row
// per finding, and a fixed row's commitUrl built from the server's commit
// base -- empty for filed and declined rows, and for every row when the
// server has no base.
func TestStatsSelfReviewView(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 8, 10, 9, 0, 0, 0, time.UTC)
	three := 3
	sts := &statsFake{selfReview: []store.SelfReviewFindingRow{
		{ProjectKey: "agents-a740d89c", SelfReviewFinding: records.SelfReviewFinding{
			Change: "kan-1", Angle: "flow-fix", Note: "guard misses a case", Disposition: "fixed",
			Ref: "abc1234", BlastRadius: &three, RecordedAt: at}},
		{ProjectKey: "agents-a740d89c", SelfReviewFinding: records.SelfReviewFinding{
			Change: "kan-1", Angle: "flow-cost", Note: "needs a redesign", Disposition: "filed",
			Ref: "KAN-9", RecordedAt: at}},
		{ProjectKey: "agents-a740d89c", SelfReviewFinding: records.SelfReviewFinding{
			Change: "kan-2", Angle: "flow-speed", Note: "not worth it", Disposition: "declined",
			RecordedAt: at}},
	}}

	serve := func(opts ...api.Option) *httptest.Server {
		cfg := config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}
		srv, err := api.New(cfg, newFakeStore(), newFakeStore(), sts, newFakeStore(), nil, opts...)
		if err != nil {
			t.Fatalf("api.New: %v", err)
		}
		ts := httptest.NewServer(srv.Handler())
		t.Cleanup(ts.Close)
		return ts
	}
	type row struct {
		RecordedAt  string `json:"recordedAt"`
		Project     string `json:"project"`
		Change      string `json:"change"`
		Angle       string `json:"angle"`
		Note        string `json:"note"`
		Disposition string `json:"disposition"`
		Ref         string `json:"ref"`
		BlastRadius *int   `json:"blastRadius"`
		CommitURL   string `json:"commitUrl"`
	}
	fetch := func(ts *httptest.Server) []row {
		status, env, body := getStats(t, ts, periodPath("self-review"))
		if status != http.StatusOK {
			t.Fatalf("status %d, body %s", status, body)
		}
		var rows []row
		if err := json.Unmarshal(env.Rows, &rows); err != nil {
			t.Fatalf("decode rows: %v (body %s)", err, body)
		}
		if len(rows) != 3 {
			t.Fatalf("rows = %+v, want 3", rows)
		}
		return rows
	}

	rows := fetch(serve(api.WithCommitBase("https://github.com/o/r/commit")))
	want := row{RecordedAt: "2026-08-10T09:00:00Z", Project: "agents-a740d89c", Change: "kan-1",
		Angle: "flow-fix", Note: "guard misses a case", Disposition: "fixed", Ref: "abc1234",
		BlastRadius: &three, CommitURL: "https://github.com/o/r/commit/abc1234"}
	if got := rows[0]; got.RecordedAt != want.RecordedAt || got.Project != want.Project ||
		got.Change != want.Change || got.Angle != want.Angle || got.Note != want.Note ||
		got.Disposition != want.Disposition || got.Ref != want.Ref || got.CommitURL != want.CommitURL ||
		got.BlastRadius == nil || *got.BlastRadius != 3 {
		t.Errorf("fixed row = %+v, want %+v", got, want)
	}
	if rows[1].CommitURL != "" || rows[2].CommitURL != "" {
		t.Errorf("filed/declined rows carry a commitUrl: %+v", rows[1:])
	}
	if rows[1].Ref != "KAN-9" {
		t.Errorf("filed row ref = %q, want KAN-9", rows[1].Ref)
	}

	for _, r := range fetch(serve()) {
		if r.CommitURL != "" {
			t.Errorf("no commit base, yet row %+v carries a commitUrl", r)
		}
	}

	// The project filter reaches the store.
	status, _, body := getStats(t, serve(), periodPath("self-review")+"&project=agents-a740d89c")
	if status != http.StatusOK {
		t.Fatalf("project-filtered: status %d, body %s", status, body)
	}
	if sts.lastProject == nil || *sts.lastProject != "agents-a740d89c" {
		t.Errorf("store saw project %v, want agents-a740d89c", sts.lastProject)
	}
}

// TestStatsWeeklyCostsCarriesVisualVerify pins visualVerifyUsd and otherUsd
// on the weekly-costs row (visual-verify-category, other-category).
func TestStatsWeeklyCostsCarriesVisualVerify(t *testing.T) {
	t.Parallel()
	vv, other := 2.0, 1.0
	sts := &statsFake{weeklyCosts: []store.WeeklyCostPoint{
		{Week: time.Date(2026, 8, 12, 0, 0, 0, 0, time.UTC), VisualVerifyUSD: &vv, OtherUSD: &other},
	}}
	ts := newStatsTestServer(t, sts)
	status, env, body := getStats(t, ts, periodPath("weekly-costs"))
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	var rows []struct {
		VisualVerifyUSD *float64 `json:"visualVerifyUsd"`
		OtherUSD        *float64 `json:"otherUsd"`
	}
	mustDecodeRows(t, env, body, &rows)
	if len(rows) != 1 || rows[0].VisualVerifyUSD == nil || *rows[0].VisualVerifyUSD != 2 ||
		rows[0].OtherUSD == nil || *rows[0].OtherUSD != 1 {
		t.Fatalf("rows = %s, want one row with visualVerifyUsd 2 and otherUsd 1", env.Rows)
	}
}

// TestStatsWeeklyModelEffortCosts pins the weekly-model-effort-costs view
// (model-effort-view): long rows from WeeklyModelEffortCosts, with the
// model query parameter ignored.
func TestStatsWeeklyModelEffortCosts(t *testing.T) {
	t.Parallel()
	week := time.Date(2026, 8, 12, 0, 0, 0, 0, time.UTC)
	sts := &statsFake{weeklyModelEffortCosts: []store.WeeklyModelEffortPoint{
		{Week: week, Model: "claude-opus-5-5", Effort: "low", CostUSD: 3},
		{Week: week, Model: "claude-opus-5-5", Effort: "session", CostUSD: 6},
	}}
	ts := newStatsTestServer(t, sts)
	status, env, body := getStats(t, ts, periodPath("weekly-model-effort-costs")+"&project=p&model=m")
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	var rows []struct {
		Week    string  `json:"week"`
		Model   string  `json:"model"`
		Effort  string  `json:"effort"`
		CostUSD float64 `json:"costUsd"`
	}
	mustDecodeRows(t, env, body, &rows)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2: %s", len(rows), env.Rows)
	}
	if got := rows[0]; got.Week != "2026-08-12" || got.Model != "claude-opus-5-5" || got.Effort != "low" || got.CostUSD != 3 {
		t.Errorf("rows[0] = %+v, want 2026-08-12 claude-opus-5-5 low 3", got)
	}
	if got := rows[1]; got.Effort != "session" || got.CostUSD != 6 {
		t.Errorf("rows[1] = %+v, want session 6", got)
	}
}

// TestStatsWeeklyModelEffortCostsHonoursProject pins
// model-effort-project-param: the resolved project reaches the store, and
// nil when the request names none.
func TestStatsWeeklyModelEffortCostsHonoursProject(t *testing.T) {
	t.Parallel()
	const key = "agents-a740d89c"
	sts := &statsFake{}
	ts := newStatsTestServer(t, sts)
	status, _, body := getStats(t, ts, periodPath("weekly-model-effort-costs")+"&project="+key)
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	if sts.lastProject == nil || *sts.lastProject != key {
		t.Errorf("project = %v, want %q", sts.lastProject, key)
	}
	status, _, body = getStats(t, ts, periodPath("weekly-model-effort-costs"))
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	if sts.lastProject != nil {
		t.Errorf("project = %q, want nil", *sts.lastProject)
	}
}

// TestStatsWeeklyCostsAnswersProjects pins weekly-costs-answers-projects:
// with projects=1 the weekly-costs response carries StageLeaderboardProjects'
// list in its order; without it, no projects key.
func TestStatsWeeklyCostsAnswersProjects(t *testing.T) {
	t.Parallel()
	sts := &statsFake{stageLeaderboardProjects: []store.ProjectSpend{
		{ProjectKey: "proj-a", TotalCostUSD: 12.5},
		{ProjectKey: "proj-b", TotalCostUSD: 3},
	}}
	ts := newStatsTestServer(t, sts)
	status, _, body := getStats(t, ts, periodPath("weekly-costs")+"&projects=1")
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	var got struct {
		Projects []map[string]any `json:"projects"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode: %v (body %s)", err, body)
	}
	if len(got.Projects) != 2 || got.Projects[0]["projectKey"] != "proj-a" || got.Projects[0]["totalCostUsd"] != 12.5 ||
		got.Projects[1]["projectKey"] != "proj-b" || got.Projects[1]["totalCostUsd"] != 3.0 {
		t.Errorf("projects = %v, want [proj-a 12.5, proj-b 3]", got.Projects)
	}
	status, _, body = getStats(t, ts, periodPath("weekly-costs"))
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, ok := raw["projects"]; ok {
		t.Errorf("weekly-costs without projects=1 carries projects: %s", body)
	}
}

// TestStatsReviewDynamics pins the review-dynamics view's wire shape: one
// object carrying the series with day-dated buckets, both heatmaps and
// summaries; the project passes
// through, and a model restriction is refused as the state board's is.
func TestStatsReviewDynamics(t *testing.T) {
	t.Parallel()
	week := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)
	impl := 1.5
	sts := &statsFake{reviewDynamics: store.ReviewDynamics{
		Bucket:       "week",
		Series:       []store.DynamicsPoint{{Bucket: week, Metric: "findings-per-change", Series: "minor", Value: 0.5, Basis: 2}},
		Heat:         []store.HeatCell{{Slot: "primary", Model: "opus", Effort: "low", Dispatches: 2, Critical: 1}},
		PreviousHeat: []store.HeatCell{},
		HeatVersion:  []store.HeatCell{{Slot: "primary", Model: "claude-opus-5-5", Effort: "low", Dispatches: 2, Critical: 1}},
		Summary:      store.DynamicsSummary{FindingsPerChange: 0.5, ImplFindingsPerTask: &impl, Changes: 2},
	}}
	ts := newStatsTestServer(t, sts)

	status, env, body := getStats(t, ts, periodPath("review-dynamics")+"&project=p")
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	if sts.lastProject == nil || *sts.lastProject != "p" {
		t.Errorf("project passed = %v, want p", sts.lastProject)
	}
	var rows map[string]json.RawMessage
	if err := json.Unmarshal(env.Rows, &rows); err != nil {
		t.Fatalf("rows is not one object: %v (body %s)", err, body)
	}
	for _, k := range []string{"bucket", "series", "heat", "previousHeat", "heatVersion", "previousHeatVersion", "summary", "previousSummary"} {
		if _, ok := rows[k]; !ok {
			t.Errorf("rows lacks %q: %s", k, env.Rows)
		}
	}
	for k, want := range map[string]string{
		"bucket":              `"week"`,
		"series":              `[{"bucket":"2026-08-03","metric":"findings-per-change","series":"minor","value":0.5,"basis":2}]`,
		"heat":                `[{"slot":"primary","model":"opus","effort":"low","dispatches":2,"critical":1,"important":0,"minor":0}]`,
		"previousHeat":        `[]`,
		"heatVersion":         `[{"slot":"primary","model":"claude-opus-5-5","effort":"low","dispatches":2,"critical":1,"important":0,"minor":0}]`,
		"previousHeatVersion": `[]`,
		"summary":             `{"findingsPerChange":0.5,"criticalImportantPerChange":0,"meanFixRounds":0,"implFindingsPerTask":1.5,"vvFirstPassShare":null,"changes":2}`,
	} {
		if got := string(rows[k]); got != want {
			t.Errorf("rows.%s = %s, want %s", k, got, want)
		}
	}

	status, raw := doGetRaw(t, ts, periodPath("review-dynamics")+"&model=opus")
	if status != http.StatusBadRequest || !strings.Contains(string(raw), "model restriction") {
		t.Errorf("model restriction = %d %s, want 400 naming the model restriction", status, raw)
	}
}

// TestListStageRunsServesRequest pins the stage-run DTO's request field
// (KAN-1061): a run tagged with a /flow-interactive request serves it as
// "request", and a run of no request omits the key.
func TestListStageRunsServesRequest(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC)
	three := 3
	sts := &statsFake{
		stageRuns: []statsRun{
			{run: store.StageRun{ID: 1, Command: "/flow-interactive", Stage: "flow.sdd-tdd", StartedAt: base, RequestN: &three}, projectKey: "p", changeName: "kan-1"},
			{run: store.StageRun{ID: 2, Command: "/flow-interactive", Stage: "flow.self-review", StartedAt: base}, projectKey: "p", changeName: "kan-1"},
		},
	}
	ts := newStatsTestServer(t, sts)

	status, body := doGetRaw(t, ts, "/api/v1/stage-runs?sort=-started_at")
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	var resp struct {
		StageRuns []map[string]any `json:"stageRuns"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("decode: %v (body %s)", err, body)
	}
	byID := map[float64]map[string]any{}
	for _, r := range resp.StageRuns {
		byID[r["stageRunId"].(float64)] = r
	}
	if got := byID[1]["request"]; got != float64(3) {
		t.Errorf("run 1 request = %v, want 3", got)
	}
	if _, ok := byID[2]["request"]; ok {
		t.Errorf("run 2 carries request %v, want the key omitted", byID[2]["request"])
	}
}

// TestStateBoardServesRequestsAsTasks pins the board row's interactive
// fields (KAN-1061): a row with requests serves its command and its tasks
// from them -- an ended request done with its outcome, a landed one's
// commit cut to seven characters, a brainstorm reason when set, in progress
// and pending for the others -- and a row without requests keeps reading
// its tasks.md.
func TestStateBoardServesRequestsAsTasks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "spectre", "changes", "kan-2")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tasks.md"), []byte("- [x] 1. Planned\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	updatedAt := time.Date(2026, 8, 10, 9, 0, 0, 0, time.UTC)
	interactive, flow := "/flow-interactive", "/flow"
	sts := &statsFake{
		liveStateBoard: []store.LiveStateRow{
			{ProjectKey: "agents", Name: "kan-1", State: store.StateStarted, UpdatedAt: updatedAt, Command: &interactive,
				Requests: []records.Request{
					{N: 1, Title: "Landed", Outcome: "landed", CommitSHA: "0123456789abcdef", State: "landed"},
					{N: 2, Title: "Answered", Outcome: "answered", State: "answered", BrainstormReason: "two readings"},
					{N: 3, Title: "Current", State: "in progress"},
					{N: 4, Title: "Queued", State: "queued"},
					{N: 5, Title: "Dropped", Outcome: "dropped", State: "dropped", Reason: "superseded"},
				}},
			{ProjectKey: "agents", Name: "kan-2", State: store.StateInProgress, UpdatedAt: updatedAt, Command: &flow, RepoRoots: []string{root}},
		},
	}
	ts := newStatsTestServer(t, sts)
	status, env, body := getStats(t, ts, periodPath("state-board"))
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	var rows []struct {
		Name    string           `json:"name"`
		Command string           `json:"command"`
		Tasks   []map[string]any `json:"tasks"`
	}
	if err := json.Unmarshal(env.Rows, &rows); err != nil {
		t.Fatalf("decode rows: %v (body %s)", err, body)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	if rows[0].Command != "/flow-interactive" {
		t.Errorf("kan-1 command = %q, want /flow-interactive", rows[0].Command)
	}
	want := []map[string]any{
		{"n": float64(1), "title": "Landed", "state": "done", "outcome": "landed", "commit": "0123456"},
		{"n": float64(2), "title": "Answered", "state": "done", "outcome": "answered", "reason": "two readings"},
		{"n": float64(3), "title": "Current", "state": "in progress"},
		{"n": float64(4), "title": "Queued", "state": "pending"},
		{"n": float64(5), "title": "Dropped", "state": "done", "outcome": "dropped", "dropReason": "superseded"},
	}
	if fmt.Sprint(rows[0].Tasks) != fmt.Sprint(want) {
		t.Errorf("kan-1 tasks = %v, want %v", rows[0].Tasks, want)
	}
	if rows[1].Command != "/flow" || len(rows[1].Tasks) != 1 || rows[1].Tasks[0]["title"] != "Planned" {
		t.Errorf("kan-2 = %+v, want /flow and its tasks.md's one task", rows[1])
	}
}

// TestSelfReviewPageEndpoint: the page route passes limit and offset to the store, defaults to 25
// rows, carries the total and the status counts, and refuses a limit past the cap.
func TestSelfReviewPageEndpoint(t *testing.T) {
	t.Parallel()
	fake := &statsFake{}
	ts := newStatsTestServer(t, fake)
	base := "/api/v1/stats/self-review-findings?from=2026-01-01T00:00:00Z&to=2026-02-01T00:00:00Z"
	code, body := doGetRaw(t, ts, base+"&show=to-review&status=approved&limit=10&offset=20")
	if code != 200 || fake.pageAsked != "to-review/approved/10/20" || !strings.Contains(body, `"total":7`) || !strings.Contains(body, `"toReview":3`) {
		t.Errorf("status %d, asked %q, body %s", code, fake.pageAsked, body)
	}
	doGetRaw(t, ts, base+"&show=fixed")
	if fake.pageAsked != "fixed//25/0" {
		t.Errorf("default page asked %q, want fixed//25/0", fake.pageAsked)
	}
	for _, bad := range []string{"&limit=101", "&limit=0", "&offset=-1", "&limit=x", "&bogus=1"} {
		if code, _ := doGetRaw(t, ts, base+"&show=fixed"+bad); code != 400 {
			t.Errorf("%s: status %d, want 400", bad, code)
		}
	}
}

// TestSelfReviewPageCarriesEnrichedFields: an enriched finding's kind, impact, evidence, root cause,
// proposal, files and recurrence reach the page's rows.
func TestSelfReviewPageCarriesEnrichedFields(t *testing.T) {
	t.Parallel()
	row := store.SelfReviewFindingRow{ProjectKey: "p"}
	row.SelfReviewFinding = records.SelfReviewFinding{ID: 1, Note: "title", Disposition: "suggested", Kind: "cut", Impact: "+2 rounds",
		Evidence: "a.go:3", RootCause: "why", Proposal: "delete (S)", Files: []string{"a.go"}, Recurrence: 2}
	ts := newStatsTestServer(t, &statsFake{selfReview: []store.SelfReviewFindingRow{row}})
	_, body := doGetRaw(t, ts, "/api/v1/stats/self-review-findings?from=2026-01-01T00:00:00Z&to=2026-02-01T00:00:00Z&show=to-review&status=to-review")
	for _, want := range []string{`"kind":"cut"`, `"impact":"+2 rounds"`, `"evidence":"a.go:3"`, `"rootCause":"why"`, `"proposal":"delete (S)"`, `"files":["a.go"]`, `"recurrence":2`} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %s: %s", want, body)
		}
	}
}

// TestStatsDailyCostsKeysADayByItsStartInstant: a day's row carries the
// instant its 24 hours start, not a UTC date, so the client's midnight decides the day.
func TestStatsDailyCostsKeysADayByItsStartInstant(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 8, 11, 21, 0, 0, 0, time.UTC) // 2026-08-12 00:00 at UTC+3
	overall := 4.0
	sts := &statsFake{dailyCosts: []store.WeeklyCostPoint{{Week: day, OverallUSD: &overall}}}
	ts := newStatsTestServer(t, sts)
	status, env, body := getStats(t, ts, periodPath("daily-costs"))
	if status != http.StatusOK {
		t.Fatalf("status %d, body %s", status, body)
	}
	var rows []struct {
		Week       string   `json:"week"`
		OverallUSD *float64 `json:"overallUsd"`
	}
	mustDecodeRows(t, env, body, &rows)
	if len(rows) != 1 || rows[0].Week != "2026-08-11T21:00:00Z" || rows[0].OverallUSD == nil || *rows[0].OverallUSD != 4 {
		t.Errorf("rows = %+v, want one row keyed 2026-08-11T21:00:00Z with overall 4", rows)
	}
}

// TestStatsReviewKind pins the kind query parameter: reviewers and
// review-dynamics pass "initial" or "rerun" to the store, absent means both,
// any other value is a 400, and no other view accepts it.
func TestStatsReviewKind(t *testing.T) {
	t.Parallel()
	for _, view := range []string{"reviewers", "review-dynamics"} {
		for _, kind := range []string{"initial", "rerun"} {
			sts := &statsFake{}
			ts := newStatsTestServer(t, sts)
			if status, _, body := getStats(t, ts, periodPath(view)+"&kind="+kind); status != http.StatusOK || sts.lastKind != kind {
				t.Errorf("%s kind=%s: status %d, store kind %q, body %s", view, kind, status, sts.lastKind, body)
			}
		}
		sts := &statsFake{lastKind: "unset"}
		ts := newStatsTestServer(t, sts)
		if status, _, body := getStats(t, ts, periodPath(view)); status != http.StatusOK || sts.lastKind != "" {
			t.Errorf("%s no kind: status %d, store kind %q, body %s", view, status, sts.lastKind, body)
		}
		if status, raw := doGetRaw(t, ts, periodPath(view)+"&kind=other"); status != http.StatusBadRequest || !strings.Contains(string(raw), "kind") {
			t.Errorf("%s kind=other = %d %s, want 400 naming kind", view, status, raw)
		}
	}
	ts := newStatsTestServer(t, &statsFake{})
	if status, raw := doGetRaw(t, ts, periodPath("weekly-costs")+"&kind=initial"); status != http.StatusBadRequest || !strings.Contains(string(raw), "kind") {
		t.Errorf("weekly-costs kind=initial = %d %s, want 400 naming kind", status, raw)
	}
}
