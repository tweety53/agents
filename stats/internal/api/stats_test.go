package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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
)

// fakeStore's StatsStore surface only keeps it satisfying api.StatsStore at
// call sites that never exercise a stats route; stats tests use statsFake.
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

// statsFake is a StatsStore with its own in-memory QueryStageRuns (filtering
// and sorting on started_at, which fakeStore's does not), built for these tests.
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

	allRecordedRunsUnmeasured    bool
	allRecordedRunsUnmeasuredErr error

	stageRuns         []statsRun
	queryStageRunsErr error
	lastQuery         store.Query
	lastProject       *string
	lastModel         *string
	// periods records the period each aggregate view was asked for, by view.
	periods map[string]store.Period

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
func (f *statsFake) recordPeriod(view string, per store.Period) {
	if f.periods == nil {
		f.periods = map[string]store.Period{}
	}
	f.periods[view] = per
}

func (f *statsFake) CostPerChange(_ context.Context, per store.Period, p, m, c *string) ([]store.CostPerChangeRow, error) {
	f.recordPeriod("cost-per-change", per)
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
func (f *statsFake) StageLeaderboard(_ context.Context, per store.Period, p, m *string) ([]store.StageLeaderboardRow, error) {
	f.recordPeriod("stage-leaderboard", per)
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
func (f *statsFake) WeeklyCosts(_ context.Context, per store.Period, p, m *string) ([]store.WeeklyCostPoint, error) {
	f.recordPeriod("weekly-costs", per)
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
		// The real store reads these two through its changes join; the fake mirrors them from its wrapper.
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

func newStatsTestServer(t *testing.T, sts api.StatsStore, opts ...api.Option) *inprocServer {
	t.Helper()
	cfg := config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}
	srv, err := api.New(cfg, newFakeStore(), newFakeStore(), sts, newFakeStore(), nil, opts...)
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	ts := newInprocServer(t, srv.Handler())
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

func getStats(t *testing.T, ts *inprocServer, path string) (int, statsEnvelope, []byte) {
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

// getStatsOK is getStats that fails the test on any non-200 status.
func getStatsOK(t *testing.T, ts *inprocServer, path string) (statsEnvelope, []byte) {
	t.Helper()
	status, env, body := getStats(t, ts, path)
	if status != http.StatusOK {
		t.Fatalf("GET %s: status %d, body %s", path, status, body)
	}
	return env, body
}

const (
	fromParam = "2026-08-01T00:00:00Z"
	toParam   = "2026-09-01T00:00:00Z"
)

func periodPath(view string) string {
	return fmt.Sprintf("/api/v1/stats/%s?from=%s&to=%s", view, fromParam, toParam)
}

// TestStatsReviewersProjects: reviewers?projects=1 carries each project's
// reviewer dispatch count; without it the aggregate does not run.
func TestStatsReviewersProjects(t *testing.T) {
	t.Parallel()
	sts := &statsFake{reviewerProjects: []store.ProjectDispatches{{ProjectKey: "p", Dispatches: 4}}}
	ts := newStatsTestServer(t, sts)

	_, body := getStatsOK(t, ts, periodPath("reviewers")+"&project=p&projects=1")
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
		_, body = getStatsOK(t, ts, periodPath("reviewers")+q)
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
	env, body := getStatsOK(t, ts, periodPath("stage-leaderboard"))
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

	_, body := getStatsOK(t, ts, periodPath("stage-leaderboard")+"&project="+key+"&projects=1")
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
	getStatsOK(t, ts, periodPath("stage-leaderboard"))
	if sts.projectsCalled {
		t.Error("StageLeaderboardProjects ran without projects=1")
	}
	getStatsOK(t, ts, periodPath("stage-leaderboard")+"&projects=0")
	if sts.projectsCalled {
		t.Error("StageLeaderboardProjects ran with projects=0")
	}

	_, body = getStatsOK(t, ts, periodPath("trend"))
	var trend map[string]json.RawMessage
	if err := json.Unmarshal(body, &trend); err != nil {
		t.Fatalf("decode trend: %v", err)
	}
	if _, ok := trend["projects"]; ok {
		t.Errorf("trend body carries projects: %s", body)
	}
}

// TestEveryViewCarriesItsRealNumbersThrough seeds one row per view with
// distinct values in every field, so a swapped or dropped field in a view's
// DTO conversion cannot hide, and asserts the decoded response equals it.
func TestEveryViewCarriesItsRealNumbersThrough(t *testing.T) {
	t.Parallel()
	t.Run("stage-leaderboard", func(t *testing.T) {
		sts := &statsFake{stageLeaderboard: []store.StageLeaderboardRow{
			{Command: "/flow", Stage: "SDD + TDD per task", RunCount: 5,
				MeanCostUSD: 11.25, MedianCostUSD: 9.5, P90CostUSD: 22.75, TotalCostUSD: 56.25},
		}}
		ts := newStatsTestServer(t, sts)
		env, body := getStatsOK(t, ts, periodPath("stage-leaderboard"))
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
		env, body := getStatsOK(t, ts, periodPath("trend"))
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
		env, body := getStatsOK(t, ts, periodPath("weekly-costs"))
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
		env, body := getStatsOK(t, ts, periodPath("reviewers"))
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
	env, _ := getStatsOK(t, ts, periodPath("cost-per-change"))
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

// --- TestPeriodReachesEveryStageRunView ---------------------------------

// TestPeriodReachesEveryStageRunView asserts each stage-run-keyed view is
// asked for exactly the request's [from, to) instants, so the half-open
// boundary the store applies (internal/store/aggregate.go, covered by the
// store integration tests) sees the same period from every view.
func TestPeriodReachesEveryStageRunView(t *testing.T) {
	t.Parallel()
	from := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	for _, view := range []string{"cost-per-change", "stage-leaderboard", "weekly-costs"} {
		t.Run(view, func(t *testing.T) {
			sts := &statsFake{}
			ts := newStatsTestServer(t, sts)
			path := fmt.Sprintf("/api/v1/stats/%s?from=%s&to=%s", view, from.Format(time.RFC3339), to.Format(time.RFC3339))
			if status, _, body := getStats(t, ts, path); status != http.StatusOK {
				t.Fatalf("status %d, body %s", status, body)
			}
			got := sts.periods[view]
			if !got.From.Equal(from) || !got.To.Equal(to) {
				t.Errorf("store period = [%s, %s), want [%s, %s)", got.From, got.To, from, to)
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

// TestThreeAbsenceStatesDoNotCollapse: no runs in the period, runs recorded
// but none measured, and a real measured zero are three distinct wire answers.
// The predating case also pins that the store is never asked the unmeasured
// question when nothing is recorded (it would answer true here).
func TestThreeAbsenceStatesDoNotCollapse(t *testing.T) {
	t.Parallel()
	seeded := statsRun{
		run:        store.StageRun{ID: 1, StartedAt: time.Date(2026, 8, 15, 0, 0, 0, 0, time.UTC), Command: "/flow", Stage: "x"},
		projectKey: "proj", changeName: "kan-1",
	}
	cases := []struct {
		name                         string
		runs                         []statsRun
		storeUnmeasured              bool
		path                         string
		wantRecorded, wantUnmeasured bool
	}{
		{"period predates telemetry", []statsRun{seeded}, true, "/api/v1/stats/cost-per-change?from=2020-01-01T00:00:00Z&to=2020-02-01T00:00:00Z", false, false},
		{"nothing recorded at all", nil, false, periodPath("cost-per-change"), false, false},
		{"recorded but none measured", []statsRun{seeded}, true, periodPath("cost-per-change"), true, true},
		{"measured at a real zero", []statsRun{seeded}, false, periodPath("cost-per-change"), true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ts := newStatsTestServer(t, &statsFake{stageRuns: c.runs, allRecordedRunsUnmeasured: c.storeUnmeasured})
			env, _ := getStatsOK(t, ts, c.path)
			if env.Recorded != c.wantRecorded || env.Unmeasured != c.wantUnmeasured {
				t.Errorf("Recorded/Unmeasured = %v/%v, want %v/%v", env.Recorded, env.Unmeasured, c.wantRecorded, c.wantUnmeasured)
			}
		})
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
	env, body := getStatsOK(t, ts, periodPath("state-board"))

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

func doGetRaw(t *testing.T, ts *inprocServer, path string) (int, string) {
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
	// internal/client reads a response without the Flow-Daemon header as an
	// unreachable daemon and journals; the TimeoutHandler's own 503 must carry it.
	if got := resp.Header.Get(api.DaemonHeader); got != api.DaemonHeaderValue {
		t.Errorf("Flow-Daemon header = %q, want %q -- a 503 timeout must still look like a daemon answer, not an unreachable one", got, api.DaemonHeaderValue)
	}
}

// A model parameter reaches the store unchanged on each stage-run view and is echoed back.
func TestModelParamAcceptedAndPassedThroughOnEveryStageRunView(t *testing.T) {
	t.Parallel()
	views := []string{
		"cost-per-change", "stage-leaderboard", "weekly-costs",
	}
	for _, view := range views {
		t.Run(view, func(t *testing.T) {
			sts := &statsFake{}
			ts := newStatsTestServer(t, sts)
			env, _ := getStatsOK(t, ts, periodPath(view)+"&model=claude-opus-5")
			if sts.lastModel == nil || *sts.lastModel != "claude-opus-5" {
				t.Errorf("store received model=%v, want \"claude-opus-5\"", sts.lastModel)
			}
			if env.Model == nil || *env.Model != "claude-opus-5" {
				t.Errorf("response model = %v, want \"claude-opus-5\" echoed back", env.Model)
			}
		})
	}
}

// excludedNoModel is absent on an unfiltered request and present (even at 0,
// never omitted-on-zero) on a filtered one.
func TestExcludedNoModelPresentOnlyWhenAModelFilterWasApplied(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, query string
		count       int
		want        string // the exact key:value in the body; "" means the key is absent
	}{
		{"unfiltered", "", 7, ""},
		{"filtered, non-zero", "&model=claude-opus-5", 3, `"excludedNoModel":3`},
		{"filtered, genuinely zero", "&model=claude-opus-5", 0, `"excludedNoModel":0`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := newStatsTestServer(t, &statsFake{countRunsWithoutModel: tc.count})
			_, body := getStatsOK(t, ts, periodPath("cost-per-change")+tc.query)
			if got := strings.Contains(string(body), "excludedNoModel"); got != (tc.want != "") || tc.want != "" && !strings.Contains(string(body), tc.want) {
				t.Errorf("body = %s, want %q (empty: key absent)", body, tc.want)
			}
		})
	}
}

// --- GET /api/v1/models ---------------------------------------------------

type modelsEnvelope struct {
	From    string   `json:"from"`
	To      string   `json:"to"`
	Project *string  `json:"project"`
	Models  []string `json:"models"`
}

func getModels(t *testing.T, ts *inprocServer, path string) (int, modelsEnvelope, []byte) {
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

// TestCostPerChangeAcceptsChangeAlone asserts a bare "change" parameter on
// cost-per-change (no breakdown) is read, not silently ignored: with two
// changes in one project, naming one returns only that change's row.
func TestCostPerChangeAcceptsChangeAlone(t *testing.T) {
	t.Parallel()
	one, nine := 1.5, 9.0
	sts := &statsFake{costPerChange: []store.CostPerChangeRow{
		{ProjectKey: "proj", ChangeName: "kan-1", TotalCostUSD: &one},
		{ProjectKey: "proj", ChangeName: "kan-2", TotalCostUSD: &nine},
	}}
	ts := newStatsTestServer(t, sts)

	env, body := getStatsOK(t, ts, periodPath("cost-per-change")+"&project=proj&change=kan-1")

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

	serve := func(opts ...api.Option) *inprocServer { return newStatsTestServer(t, sts, opts...) }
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
	fetch := func(ts *inprocServer) []row {
		env, body := getStatsOK(t, ts, periodPath("self-review"))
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
	getStatsOK(t, serve(), periodPath("self-review")+"&project=agents-a740d89c")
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
	env, body := getStatsOK(t, ts, periodPath("weekly-costs"))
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
	env, body := getStatsOK(t, ts, periodPath("weekly-model-effort-costs")+"&project=p&model=m")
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
	_, body := getStatsOK(t, ts, periodPath("weekly-costs")+"&projects=1")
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
	_, body = getStatsOK(t, ts, periodPath("weekly-costs"))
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

	env, body := getStatsOK(t, ts, periodPath("review-dynamics")+"&project=p")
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

// A board row with requests serves its command and tasks from them (ended
// request done with its outcome, landed commit cut to seven characters,
// brainstorm reason, in progress, pending); a row without keeps reading tasks.md.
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
	env, body := getStatsOK(t, ts, periodPath("state-board"))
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
	env, body := getStatsOK(t, ts, periodPath("daily-costs"))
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

// TestStateBoardCarriesActivity pins the board's activity fields: a stored
// session activity and the live instants reach the DTO, and "change"
// reaches the store.
func TestStateBoardCarriesActivity(t *testing.T) {
	t.Parallel()
	stage := "flow.sdd-tdd"
	state, detail := "question", "Proceed?"
	started := time.Date(2026, 8, 10, 8, 0, 0, 0, time.UTC)
	since := time.Date(2026, 8, 10, 8, 30, 0, 0, time.UTC)
	sts := &statsFake{liveStateBoard: []store.LiveStateRow{{
		ProjectKey: "agents", Name: "kan-1", State: store.StateInProgress,
		UpdatedAt: time.Date(2026, 8, 10, 9, 0, 0, 0, time.UTC), CurrentStage: &stage,
		CurrentStageStartedAt: &started, Activity: &state, ActivityDetail: &detail, ActivitySince: &since,
	}}}
	ts := newStatsTestServer(t, sts)

	env, _ := getStatsOK(t, ts, periodPath("state-board")+"&change=kan-1")
	var rows []struct {
		CurrentStage   *string `json:"currentStage"`
		Activity       *string `json:"activity"`
		ActivityDetail *string `json:"activityDetail"`
		DoneTasks      *int    `json:"doneTasks"`
		StartedAt      *string `json:"currentStageStartedAt"`
		Since          *string `json:"activitySince"`
	}
	if err := json.Unmarshal(env.Rows, &rows); err != nil {
		t.Fatalf("decode rows: %v", err)
	}
	if len(rows) != 1 || rows[0].CurrentStage == nil || *rows[0].CurrentStage != stage ||
		rows[0].Activity == nil || *rows[0].Activity != "question" ||
		rows[0].ActivityDetail == nil || *rows[0].ActivityDetail != "Proceed?" || rows[0].DoneTasks != nil {
		t.Errorf("board rows = %s, want currentStage, activity question, detail Proceed?, no doneTasks", env.Rows)
	}
	if rows[0].StartedAt == nil || *rows[0].StartedAt != "2026-08-10T08:00:00Z" ||
		rows[0].Since == nil || *rows[0].Since != "2026-08-10T08:30:00Z" {
		t.Errorf("board rows = %s, want currentStageStartedAt 08:00 and activitySince 08:30", env.Rows)
	}
	if sts.lastChange == nil || *sts.lastChange != "kan-1" {
		t.Errorf("store got change %v, want kan-1", sts.lastChange)
	}
}

func TestProjectParamResolution(t *testing.T) {
	t.Parallel()
	one := func() *statsFake {
		return &statsFake{projectKeysByDisplayName: map[string][]string{"agents": {"agents-a740d89c"}}}
	}
	cases := []struct {
		name      string
		path      string
		fake      func() *statsFake
		status    int
		project   string // the project the response echoes and the store receives; "" means none
		bodyHas   []string
		noLookups bool
	}{
		{name: "no filter", path: periodPath("cost-per-change"), fake: func() *statsFake { return &statsFake{} }, status: 200},
		{name: "display name resolves to its key", path: periodPath("cost-per-change") + "&project=agents", fake: one, status: 200, project: "agents-a740d89c"},
		{name: "full key is used as-is with no lookup", path: periodPath("cost-per-change") + "&project=agents-a740d89c", fake: one,
			status: 200, project: "agents-a740d89c", noLookups: true},
		{name: "unknown name passes through", path: periodPath("cost-per-change") + "&project=no-such", fake: one, status: 200, project: "no-such"},
		{name: "ambiguous name is 400 naming both keys", path: periodPath("cost-per-change") + "&project=agents", status: 400,
			fake: func() *statsFake {
				return &statsFake{projectKeysByDisplayName: map[string][]string{"agents": {"agents-a740d89c", "agents-7c1f238a"}}}
			}, bodyHas: []string{"agents-a740d89c", "agents-7c1f238a"}},
		{name: "lookup failure is a generic 500", path: periodPath("cost-per-change") + "&project=agents", status: 500,
			fake: func() *statsFake { return &statsFake{projectKeysByDisplayNameErr: errors.New("connection refused")} }},
		{name: "models route lookup failure is a generic 500", path: "/api/v1/models?from=" + fromParam + "&to=" + toParam + "&project=agents", status: 500,
			fake: func() *statsFake { return &statsFake{projectKeysByDisplayNameErr: errors.New("connection refused")} }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sts := c.fake()
			ts := newStatsTestServer(t, sts)
			status, body := doGetRaw(t, ts, c.path)
			if status != c.status {
				t.Fatalf("status %d, want %d, body %s", status, c.status, body)
			}
			for _, s := range c.bodyHas {
				if !strings.Contains(body, s) {
					t.Errorf("body %q lacks %q", body, s)
				}
			}
			if c.status == 500 && strings.Contains(body, "connection refused") {
				t.Errorf("body leaked internal store text: %s", body)
			}
			if c.status != 200 {
				return
			}
			var env statsEnvelope
			if err := json.Unmarshal([]byte(body), &env); err != nil {
				t.Fatalf("decode: %v", err)
			}
			for what, got := range map[string]*string{"response": env.Project, "store": sts.lastProject} {
				if (got == nil) != (c.project == "") || (got != nil && *got != c.project) {
					t.Errorf("%s project = %v, want %q", what, got, c.project)
				}
			}
			if c.noLookups && len(sts.projectKeysByDisplayNameCalls) != 0 {
				t.Errorf("ProjectKeysByDisplayName called with %v", sts.projectKeysByDisplayNameCalls)
			}
		})
	}
}

func TestProjectsAggregateFailureIs500(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	for view, fake := range map[string]*statsFake{
		"stage-leaderboard": {projectsErr: boom},
		"reviewers":         {reviewerProjectsErr: boom},
	} {
		t.Run(view, func(t *testing.T) {
			ts := newStatsTestServer(t, fake)
			if status, body := doGetRaw(t, ts, periodPath(view)+"&projects=1"); status != http.StatusInternalServerError {
				t.Errorf("status %d, want 500 (body %s)", status, body)
			}
		})
	}
}

// TestBadRequestsAre400 pins every request-validation refusal: each answers
// 400, naming the offending input where it has one.
func TestBadRequestsAre400(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, path, fakeErr, names string }{
		{name: "unknown stage-runs filter field", path: "/api/v1/stage-runs?bogus=1", fakeErr: "bogus", names: "bogus"},
		{name: "unrecognised stats parameter", path: periodPath("cost-per-change") + "&bogus=1", names: "bogus"},
		{name: "unrecognised view", path: "/api/v1/stats/nonsense?from=" + fromParam + "&to=" + toParam, names: "nonsense"},
		{name: "stats period missing", path: "/api/v1/stats/cost-per-change"},
		{name: "to before from", path: "/api/v1/stats/cost-per-change?from=2026-09-01T00:00:00Z&to=2026-08-01T00:00:00Z", names: "before"},
		{name: "model on the state board", path: periodPath("state-board") + "&model=claude-opus-5", names: "state-board"},
		{name: "models period missing", path: "/api/v1/models"},
		{name: "models unrecognised parameter", path: "/api/v1/models?from=" + fromParam + "&to=" + toParam + "&bogus=1", names: "bogus"},
		{name: "negative stage-runs limit", path: "/api/v1/stage-runs?limit=-1"},
		{name: "negative changes limit", path: "/api/v1/changes?limit=-1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sts := &statsFake{}
			if c.fakeErr != "" {
				sts.queryStageRunsErr = fmt.Errorf("%w: filter %q not recognised", store.ErrUnknownField, c.fakeErr)
			}
			ts := newStatsTestServer(t, sts)
			status, body := doGetRaw(t, ts, c.path)
			if status != http.StatusBadRequest {
				t.Fatalf("status %d, want 400; body %s", status, body)
			}
			if c.names != "" && !strings.Contains(body, c.names) {
				t.Errorf("body %q does not name %q", body, c.names)
			}
			if c.name == "model on the state board" && (sts.lastProject != nil || sts.lastModel != nil) {
				t.Error("the store was called before the refusal")
			}
		})
	}
}

// TestListStageRunsDTOFields pins the optional stage-run fields: the change
// name and project (an unattached plan session carries no change), the
// session token and the interactive request each ride only when set.
func TestListStageRunsDTOFields(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	token, three := "mf-t1", 3
	ts := newStatsTestServer(t, &statsFake{stageRuns: []statsRun{
		{run: store.StageRun{ID: 1, Command: "/flow", Stage: "a", StartedAt: base, SessionToken: &token, RequestN: &three}, projectKey: "p", changeName: "kan-1"},
		{run: store.StageRun{ID: 2, Command: "/flow", Stage: "plan.session", StartedAt: base}, projectKey: "p"},
	}})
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
	if len(byID) != 2 {
		t.Fatalf("stageRuns = %d, want 2", len(byID))
	}
	want := map[float64]map[string]any{
		1: {"changeName": "kan-1", "projectKey": "p", "sessionToken": "mf-t1", "request": float64(3)},
		2: {"projectKey": "p"},
	}
	for id, fields := range want {
		for _, k := range []string{"changeName", "projectKey", "sessionToken", "request"} {
			if got, ok := byID[id][k]; got != fields[k] || ok != (fields[k] != nil) {
				t.Errorf("run %v %s = %v (present %v), want %v", id, k, got, ok, fields[k])
			}
		}
	}
}
