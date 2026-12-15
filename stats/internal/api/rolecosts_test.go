package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/api"
	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/store"
)

type fakeRoleDispatches []store.RoleDispatch

func (f fakeRoleDispatches) RoleDispatches(context.Context, store.Period, *string) ([]store.RoleDispatch, error) {
	return f, nil
}

func (f fakeRoleDispatches) ProjectKeysByDisplayName(_ context.Context, name string) ([]string, error) {
	return []string{name}, nil
}

func TestRoleOf(t *testing.T) {
	for _, c := range []struct{ stored, key, want string }{
		{"implementer", "task-3-implementer", "implementer"},
		{"implementer", "task-3-implementer-fix-1", "implementer"},
		{"implementer", "operator-2", "operator-asked"},
		{"reviewer", "task-3-reviewer", "panel-reviewer"},
		{"reviewer", "task-3-reviewer-fix-1", "panel-rerun"},
		{"reviewer", "plan-review-1", "decider"},
		{"reviewer", "panel-0-primary+principles", "panel-reviewer"},
		{"reviewer", "panel-1-primary", "panel-rerun"},
		{"reviewer", "panel-2-primary", "panel-rerun"},
		{"merger", "panel-1-merger", "panel-merger"},
		{"panel-fix", "panel-fix-1", "panel-fix"},
		{"implementer", "full-suite-fix-1", "panel-fix"},
		{"implementer", "minors-runner-fixer", "minor-fix"},
		{"planner", "plan-1", "planner"},
		{"planner", "design-1", "plan-designer"},
		{"planner", "designer-1", "designer"},
		{"explorer", "explore-4", "explorer"},
		{"planner", "pipeline-fix-3-plan", "loop-plan"},
		{"implementer", "pipeline-fix-3-fix-g2", "loop-fix"},
		{"reviewer", "pipeline-fix-3-review-1", "loop-review-1"},
		{"reviewer", "pipeline-fix-3-review-2", "loop-review-r"},
		{"reviewer", "self-review-kan-1035-analyse-pass", "self-review-pass"},
		{"planner", "self-review-kan-1035-analyse-plan", "loop-plan"},
		{"implementer", "self-review-kan-1035-analyse-fix-g1", "loop-fix"},
		{"reviewer", "self-review-kan-1035-analyse-review-3", "loop-review-r"},
		{"reviewer", "something-odd", "other"},
		{"conductor", "", "other"},
		{"headless", "pair-judge", "pair-judge"},
		{"headless", "decider", "decider"},
	} {
		if got := api.RoleOf(c.stored, c.key); got != c.want {
			t.Errorf("RoleOf(%q, %q) = %q, want %q", c.stored, c.key, got, c.want)
		}
	}
}

// roleCostsGet serves the role-costs route over src (with the model policy
// table) and returns the status and body for query.
func roleCostsGet(t *testing.T, src api.RoleCostsStore, since time.Time, query string) (int, []byte) {
	t.Helper()
	table, err := os.ReadFile("../../../skills/flow-contracts/model-policy.md")
	if err != nil {
		t.Fatal(err)
	}
	fs := newFakeStore()
	srv, err := api.New(config.Config{Host: "127.0.0.1", DSN: "unused"}, fs, fs, fs, fs, nil, api.WithPolicy(&fakePolicy{}, table), api.WithRoleCosts(src, since))
	if err != nil {
		t.Fatal(err)
	}
	ts := newInprocServer(t, srv.Handler())
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/api/v1/stats/role-costs?" + query)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body
}

const augustQuery = "from=2026-08-01T00:00:00Z&to=2026-09-01T00:00:00Z"

func TestRoleCostsRoute(t *testing.T) {
	at := time.Date(2026, 8, 12, 9, 0, 0, 0, time.UTC) // a Wednesday
	end := func(d time.Duration) *time.Time { e := at.Add(d); return &e }
	usd := func(v float64) *float64 { return &v }
	rows := fakeRoleDispatches{
		{Role: "implementer", Key: "task-1-implementer", Model: "opus", Effort: "low", StartedAt: at, EndedAt: end(10 * time.Minute), CostUSD: usd(2), Outcome: "completed"},
		{Role: "implementer", Key: "task-2-implementer", Model: "sonnet", Effort: "low", StartedAt: at, EndedAt: end(30 * time.Minute), CostUSD: usd(1), Outcome: "failed"},
		{Role: "implementer", Key: "task-3-implementer", Model: "opus", Effort: "low", StartedAt: at.Add(7 * 24 * time.Hour)},
		{Role: "explorer", Key: "explore-1", Model: "sonnet", Effort: "low", StartedAt: at, EndedAt: end(time.Minute), CostUSD: usd(0.1), Outcome: "completed"},
		{Role: "reviewer", Key: "panel-0-primary", Model: "opus", Effort: "medium", StartedAt: at, EndedAt: end(5 * time.Minute), CostUSD: usd(0.5), Outcome: "completed"},
	}
	status, body := roleCostsGet(t, rows, time.Time{}, augustQuery)
	if status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	var got struct {
		Roles []struct {
			Role, Group                          string
			Dispatches, Priced, Failed           int
			CostUSD, AgentSeconds, MedianSeconds float64
			Pairs                                []struct {
				Pair       string
				CostUSD    float64
				Dispatches int
			}
		}
		Weeks []struct {
			Week  string
			Roles map[string]float64
		}
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Roles) != 3 || got.Roles[0].Role != "explorer" || got.Roles[1].Role != "implementer" || got.Roles[2].Role != "panel-reviewer" {
		t.Fatalf("roles = %+v, want explorer (Planning), implementer, panel-reviewer: stage order before cost", got.Roles)
	}
	im := got.Roles[1]
	if im.Group != "Implementation" || im.Dispatches != 3 || im.Priced != 2 || im.Failed != 1 || im.CostUSD != 3 || im.AgentSeconds != 2400 || im.MedianSeconds != 1200 {
		t.Errorf("implementer = %+v", im)
	}
	if len(im.Pairs) != 2 || im.Pairs[0].Pair != "opus · low" || im.Pairs[0].CostUSD != 2 || im.Pairs[0].Dispatches != 2 {
		t.Errorf("implementer pairs = %+v, want opus · low first ($2, 2 dispatches)", im.Pairs)
	}
	if len(got.Weeks) != 1 || got.Weeks[0].Week != "2026-08-12" || got.Weeks[0].Roles["implementer"] != 3 || got.Weeks[0].Roles["panel-reviewer"] != 0.5 || got.Weeks[0].Roles["explorer"] != 0.1 {
		t.Errorf("weeks = %+v", got.Weeks)
	}
}

// A row whose prompt named its role (-policy-role) is counted under it, not
// under the role its key derives: a no-progress escalation keyed as the
// panel-fix round it repeats is the fixer's spend.
func TestRoleCostsCountsARowUnderItsPolicyRole(t *testing.T) {
	at := time.Date(2026, 8, 12, 9, 0, 0, 0, time.UTC)
	ended, usd := at.Add(time.Minute), 4.0
	rows := fakeRoleDispatches{
		{Role: "panel-fix", Key: "panel-fix-3", Model: "opus", Effort: "high", StartedAt: at, EndedAt: &ended, CostUSD: &usd, Outcome: "completed", PolicyRole: "fixer"},
	}
	_, body := roleCostsGet(t, rows, time.Time{}, augustQuery)
	var got struct {
		Roles []struct {
			Role, Group string
			CostUSD     float64
		}
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Roles) != 1 || got.Roles[0].Role != "fixer" || got.Roles[0].Group != "Implementation" || got.Roles[0].CostUSD != 4 {
		t.Fatalf("roles = %+v, want the row under fixer (Implementation)", got.Roles)
	}
}

// periodRecorder is a store that keeps the period it was last asked for.
type periodRecorder struct {
	fakeRoleDispatches
	got store.Period
}

func (r *periodRecorder) RoleDispatches(_ context.Context, p store.Period, _ *string) ([]store.RoleDispatch, error) {
	r.got = p
	return nil, nil
}

// A request reaching back past the cutoff asks the store from the cutoff, and
// one wholly before it asks for an empty period.
func TestRoleCostsIgnoresDispatchesBeforeItsCutoff(t *testing.T) {
	since := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		query            string
		wantFrom, wantTo time.Time
	}{
		{"from=2026-08-01T00:00:00Z&to=2026-12-01T00:00:00Z", since, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)},
		{augustQuery, since, since},
		{"from=2026-11-21T00:00:00Z&to=2026-12-01T00:00:00Z", time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)},
	} {
		rec := &periodRecorder{}
		roleCostsGet(t, rec, since, c.query)
		if !rec.got.From.Equal(c.wantFrom) || !rec.got.To.Equal(c.wantTo) {
			t.Errorf("%s: store asked %v..%v, want %v..%v", c.query, rec.got.From, rec.got.To, c.wantFrom, c.wantTo)
		}
	}
}

type fakeQuotaSnapshots struct {
	snaps []store.QuotaSnapshot
}

func (f *fakeQuotaSnapshots) QuotaSnapshots(_ context.Context, from, to time.Time) ([]store.QuotaSnapshot, error) {
	out := []store.QuotaSnapshot{}
	for _, s := range f.snaps {
		if !s.TakenAt.Before(from) && s.TakenAt.Before(to) {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeQuotaSnapshots) LatestQuotaSnapshot(context.Context) (store.QuotaSnapshot, bool, error) {
	if len(f.snaps) == 0 {
		return store.QuotaSnapshot{}, false, nil
	}
	return f.snaps[len(f.snaps)-1], true, nil
}

func (f *fakeQuotaSnapshots) PutQuotaSnapshot(_ context.Context, at time.Time, pct float64) error {
	f.snaps = append(f.snaps, store.QuotaSnapshot{TakenAt: at, Pct: pct})
	return nil
}

// TestQuotaSnapshotsRoutes pins /api/v1/quota-snapshots: PUT stamps the
// server's now, GET reads a half-open window of instants, GET latest answers
// 204 when empty, and a bad % or window earns 400 before the store.
func TestQuotaSnapshotsRoutes(t *testing.T) {
	t.Parallel()
	f := &fakeQuotaSnapshots{}
	cfg := config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}
	fs := newFakeStore()
	srv, err := api.New(cfg, fs, fs, fs, fs, nil, api.WithQuotaSnapshots(f))
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	ts := newInprocServer(t, srv.Handler())
	t.Cleanup(ts.Close)
	do := func(method, path, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+path, bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		return resp.StatusCode, buf.String()
	}

	if status, body := do("GET", "/api/v1/quota-snapshots/latest", ""); status != http.StatusNoContent {
		t.Errorf("GET latest on empty = %d %s, want 204", status, body)
	}
	before := time.Now()
	if status, body := do("PUT", "/api/v1/quota-snapshots", `{"pct": 47.5}`); status != http.StatusNoContent {
		t.Fatalf("PUT status %d, body %s", status, body)
	}
	if len(f.snaps) != 1 || f.snaps[0].Pct != 47.5 || f.snaps[0].TakenAt.Before(before) || time.Since(f.snaps[0].TakenAt) > time.Minute {
		t.Fatalf("stored %+v, want 47.5 stamped now", f.snaps)
	}
	f.snaps[0].TakenAt = time.Date(2026, 6, 10, 9, 0, 0, 0, time.UTC)
	if status, body := do("GET", "/api/v1/quota-snapshots/latest", ""); status != http.StatusOK || body != `{"takenAt":"2026-06-10T09:00:00Z","pct":47.5}`+"\n" {
		t.Errorf("GET latest = %d %s", status, body)
	}
	if status, body := do("GET", "/api/v1/quota-snapshots?from=2026-06-10T00:00:00Z&to=2026-06-11T00:00:00Z", ""); status != http.StatusOK ||
		body != `[{"takenAt":"2026-06-10T09:00:00Z","pct":47.5}]`+"\n" {
		t.Errorf("GET = %d %s", status, body)
	}
	for _, c := range []struct{ method, path, body string }{
		{"PUT", "/api/v1/quota-snapshots", `{"pct": 100.5}`},
		{"PUT", "/api/v1/quota-snapshots", `{"pct": -1}`},
		{"PUT", "/api/v1/quota-snapshots", `{}`},
		{"GET", "/api/v1/quota-snapshots?from=2026-06-10T00:00:00Z", ""},
		{"GET", "/api/v1/quota-snapshots?from=2026-06-10&to=2026-06-11", ""},
		{"GET", "/api/v1/quota-snapshots?from=2026-06-11T00:00:00Z&to=2026-06-10T00:00:00Z", ""},
		{"GET", "/api/v1/quota-snapshots?from=2025-01-01T00:00:00Z&to=2026-06-12T00:00:00Z", ""},
	} {
		if status, body := do(c.method, c.path, c.body); status != http.StatusBadRequest {
			t.Errorf("%s %s %s = %d %s, want 400", c.method, c.path, c.body, status, body)
		}
	}
}
