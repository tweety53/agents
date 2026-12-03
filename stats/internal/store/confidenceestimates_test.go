package store_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

// newProjectStore returns a freshly-migrated store and a raw pool, plus a
// project row alone: PutChange bootstraps a project only as a side effect of
// a change, and these tests want no change.
func newProjectStore(t *testing.T) (*store.Store, *pgxpool.Pool, string) {
	t.Helper()

	st, pool := newRecordStore(t)
	projectKey := fmt.Sprintf("proj-p-%d", time.Now().UnixNano())
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO projects (project_key, main_checkout_path) VALUES ($1, $2)
		 ON CONFLICT (project_key) DO NOTHING`,
		projectKey, t.TempDir(),
	); err != nil {
		t.Fatalf("seed project %s: %v", projectKey, err)
	}
	return st, pool, projectKey
}

// seedImplement writes an implement row the way implementers once filed it:
// the store refuses new ones, but rows already recorded stay readable.
func seedImplement(t *testing.T, pool *pgxpool.Pool, projectKey string, e records.ConfidenceEstimate) {
	t.Helper()
	if e.Gaps == nil {
		e.Gaps = []string{}
	}
	if e.Tags == nil {
		e.Tags = []string{}
	}
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO confidence_estimates (project_key, change, stage, task, score, gaps, tags) VALUES ($1, $2, 'implement', $3, $4, $5, $6)`,
		projectKey, e.Change, e.Task, e.Score, e.Gaps, e.Tags,
	); err != nil {
		t.Fatalf("seed implement row %+v: %v", e, err)
	}
}

// countFor counts one change's rows, whatever their review status.
func countFor(t *testing.T, pool *pgxpool.Pool, projectKey, change string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM confidence_estimates WHERE project_key = $1 AND change = $2`, projectKey, change).Scan(&n); err != nil {
		t.Fatalf("count %s/%s: %v", projectKey, change, err)
	}
	return n
}

// summary reads the Confidence page; each test has a database of its own, so every count is the test's.
func summary(t *testing.T, st *store.Store) store.ConfidenceSummary {
	t.Helper()
	got, err := st.ConfidenceSummary(context.Background())
	if err != nil {
		t.Fatalf("ConfidenceSummary: %v", err)
	}
	return got
}

func scores(rows []records.ConfidenceEstimate) []int {
	out := []int{}
	for _, r := range rows {
		out = append(out, r.Score)
	}
	return out
}

// TestConfidenceEstimatesRoundTrip records two plan rows and reads them back
// in the decision queue, lowest score first, every field intact and both
// to-review whatever the caller sent; the tag list counts each tag.
func TestConfidenceEstimatesRoundTrip(t *testing.T) {
	t.Parallel()
	st, _, projectKey := newProjectStore(t)
	ctx := context.Background()
	shared, only := "rt-shared", "rt-only"

	plan := records.ConfidenceEstimate{Change: "kan-1", Stage: "plan", Score: 78, Disposition: "later",
		Gaps: []string{"F9 — closes with: plan — no task checks the flag", "F10 — closes with: operator — column order"}, Tags: []string{shared}}
	raised := records.ConfidenceEstimate{Change: "kan-1", Stage: "plan", Score: 85, Disposition: "raised", ReviewStatus: "approved", Reason: "sent by the caller",
		Gaps: []string{"the fixture the test needs does not exist"}, Tags: []string{shared, only}}
	for _, e := range []records.ConfidenceEstimate{plan, raised} {
		got, err := st.RecordConfidenceEstimate(ctx, projectKey, e)
		if err != nil {
			t.Fatalf("RecordConfidenceEstimate(%+v): %v", e, err)
		}
		if got.ID == 0 || got.RecordedAt.IsZero() || got.Project != projectKey || got.ReviewStatus != "to-review" || got.Reason != "" {
			t.Errorf("recorded row lacks id, time or project, or is not to-review with no reason: %+v", got)
		}
	}

	s := summary(t, st)
	if s.Scored != 2 || s.ToReview != 2 || s.Decided != 0 || len(s.Queue) != 2 || len(s.DecidedRows) != 0 {
		t.Fatalf("summary = %+v, want 2 scored, both to review", s)
	}
	if g := s.Queue[0]; g.Project != projectKey || g.Stage != "plan" || g.Task != "" || g.Score != 78 || g.Disposition != "later" || g.ReviewStatus != "to-review" ||
		!slices.Equal(g.Gaps, plan.Gaps) || !slices.Equal(g.Tags, plan.Tags) {
		t.Errorf("first in the queue = %+v, want the 78%% later row", g)
	}
	if g := s.Queue[1]; g.Score != 85 || g.Disposition != "raised" || g.Reason != "" || !slices.Equal(g.Gaps, raised.Gaps) || !slices.Equal(g.Tags, raised.Tags) {
		t.Errorf("second in the queue = %+v, want the 85%% raised row, to-review", g)
	}

	tags, err := st.ConfidenceTags(ctx)
	if err != nil {
		t.Fatalf("ConfidenceTags: %v", err)
	}
	counts := map[string]int{}
	for _, tg := range tags {
		counts[tg.Tag] = tg.Count
	}
	if counts[shared] != 2 || counts[only] != 1 {
		t.Errorf("tag counts = %v, want %s 2 and %s 1", counts, shared, only)
	}
}

// TestReviewConfidenceEstimate: a review moves the row from the queue to the
// decided list and keeps its reason; moving it back clears the reason; an
// unknown status is invalid and another project's id is not found.
func TestReviewConfidenceEstimate(t *testing.T) {
	t.Parallel()
	st, _, projectKey := newProjectStore(t)
	ctx := context.Background()
	row, err := st.RecordConfidenceEstimate(ctx, projectKey, records.ConfidenceEstimate{Change: "kan-1", Stage: "plan", Score: 80, Disposition: "later", Gaps: []string{"g"}, Tags: []string{"rv"}})
	if err != nil {
		t.Fatal(err)
	}

	if err := st.ReviewConfidenceEstimate(ctx, projectKey, row.ID, "declined", "not a real gap"); err != nil {
		t.Fatalf("decline: %v", err)
	}
	s := summary(t, st)
	if s.ToReview != 0 || len(s.Queue) != 0 || s.Decided != 1 || len(s.DecidedRows) != 1 || s.DecidedRows[0].ReviewStatus != "declined" || s.DecidedRows[0].Reason != "not a real gap" {
		t.Errorf("after a decline = %+v, want the row decided with its reason and the queue empty", s)
	}

	if err := st.ReviewConfidenceEstimate(ctx, projectKey, row.ID, "to-review", ""); err != nil {
		t.Fatalf("move back: %v", err)
	}
	if s := summary(t, st); s.ToReview != 1 || len(s.Queue) != 1 || s.Queue[0].Reason != "" || s.Decided != 0 {
		t.Errorf("after moving back = %+v, want the row queued with no reason", s)
	}

	if err := st.ReviewConfidenceEstimate(ctx, projectKey, row.ID, "fixed", ""); !errors.Is(err, store.ErrConfidenceEstimateInvalid) {
		t.Errorf("unknown status: err = %v, want ErrConfidenceEstimateInvalid", err)
	}
	if err := st.ReviewConfidenceEstimate(ctx, "no-such-project", row.ID, "approved", ""); !errors.Is(err, store.ErrConfidenceEstimateNotFound) {
		t.Errorf("another project's id: err = %v, want ErrConfidenceEstimateNotFound", err)
	}
}

// TestConfidenceEstimateRefusals: every shape the boundary refuses is
// ErrConfidenceEstimateInvalid and writes nothing.
func TestConfidenceEstimateRefusals(t *testing.T) {
	t.Parallel()
	st, pool, projectKey := newProjectStore(t)
	ok := records.ConfidenceEstimate{Change: "kan-1", Stage: "plan", Score: 80, Disposition: "later", Gaps: []string{"g"}, Tags: []string{"refusal"}}
	for name, mutate := range map[string]func(*records.ConfidenceEstimate){
		"no change":                func(e *records.ConfidenceEstimate) { e.Change = "" },
		"score 101":                func(e *records.ConfidenceEstimate) { e.Score = 101 },
		"100 with a gap":           func(e *records.ConfidenceEstimate) { e.Score = 100 },
		"score 0":                  func(e *records.ConfidenceEstimate) { e.Score = 0 },
		"a tag and no gap":         func(e *records.ConfidenceEstimate) { e.Gaps = nil },
		"blank gap":                func(e *records.ConfidenceEstimate) { e.Gaps = []string{" "} },
		"a gap and no tag":         func(e *records.ConfidenceEstimate) { e.Tags = nil },
		"tag not kebab":            func(e *records.ConfidenceEstimate) { e.Tags = []string{"Missing Fixture"} },
		"unknown stage":            func(e *records.ConfidenceEstimate) { e.Stage = "review" },
		"an implementer's":         func(e *records.ConfidenceEstimate) { e.Stage, e.Task, e.Disposition = "implement", "1", "" },
		"plan without disposition": func(e *records.ConfidenceEstimate) { e.Disposition = "" },
		"plan with a task":         func(e *records.ConfidenceEstimate) { e.Task = "1" },
		"plan with bad verdict":    func(e *records.ConfidenceEstimate) { e.Disposition = "fixed" },
	} {
		e := ok
		mutate(&e)
		if _, err := st.RecordConfidenceEstimate(context.Background(), projectKey, e); !errors.Is(err, store.ErrConfidenceEstimateInvalid) {
			t.Errorf("%s: err = %v, want ErrConfidenceEstimateInvalid", name, err)
		}
	}
	if n := countFor(t, pool, projectKey, "kan-1"); n != 0 {
		t.Errorf("after refusals: %d rows, want none", n)
	}
}

// TestConfidenceUnreviewablePlansAreScoredButNotQueued: a 100% estimate and
// one below 100% whose every gap the gap judge dropped are stored and count
// as scored -- the gapless 60% as low too -- and neither reaches the queue.
func TestConfidenceUnreviewablePlansAreScoredButNotQueued(t *testing.T) {
	t.Parallel()
	st, pool, projectKey := newProjectStore(t)
	ctx := context.Background()
	for _, e := range []records.ConfidenceEstimate{
		{Change: "kan-100", Stage: "plan", Score: 100, Disposition: "raised"},
		{Change: "kan-judged", Stage: "plan", Score: 60, Disposition: "later"},
	} {
		if _, err := st.RecordConfidenceEstimate(ctx, projectKey, e); err != nil {
			t.Fatalf("RecordConfidenceEstimate(%+v): %v", e, err)
		}
	}
	if n := countFor(t, pool, projectKey, "kan-100") + countFor(t, pool, projectKey, "kan-judged"); n != 2 {
		t.Fatalf("%d rows stored, want 2", n)
	}
	s := summary(t, st)
	if s.Scored != 2 || s.Average == nil || *s.Average != 80 || s.Low != 1 || s.ToReview != 0 || len(s.Queue) != 0 {
		t.Errorf("summary = %+v, want 2 scored averaging 80, 1 low, nothing to review", s)
	}
}

// TestConfidenceSummaryIsPlanOnly: an older implement estimate -- to review
// with a gap and a low score, or decided -- reaches no count, list or week of
// the Confidence page; the plan rows beside it all do.
func TestConfidenceSummaryIsPlanOnly(t *testing.T) {
	t.Parallel()
	st, pool, projectKey := newProjectStore(t)
	ctx := context.Background()
	seedImplement(t, pool, projectKey, records.ConfidenceEstimate{Change: "kan-9", Task: "1", Score: 40, Gaps: []string{"g"}, Tags: []string{"t"}})
	seedImplement(t, pool, projectKey, records.ConfidenceEstimate{Change: "kan-9", Task: "2", Score: 50, Gaps: []string{"g"}, Tags: []string{"t"}})
	if _, err := pool.Exec(ctx, `UPDATE confidence_estimates SET review_status = 'approved' WHERE task = '2'`); err != nil {
		t.Fatal(err)
	}
	var approve int64
	for _, score := range []int{90, 60, 80} {
		row, err := st.RecordConfidenceEstimate(ctx, projectKey, records.ConfidenceEstimate{Change: "kan-9", Stage: "plan", Score: score, Disposition: "later", Gaps: []string{"g"}, Tags: []string{"t"}})
		if err != nil {
			t.Fatal(err)
		}
		if score == 80 {
			approve = row.ID
		}
	}
	if err := st.ReviewConfidenceEstimate(ctx, projectKey, approve, "approved", ""); err != nil {
		t.Fatal(err)
	}

	s := summary(t, st)
	if s.Scored != 3 || s.Average == nil || *s.Average != 77 || s.ToReview != 2 || s.Low != 1 || s.Decided != 1 {
		t.Errorf("tiles = scored %d, average %v, to review %d, low %d, decided %d; want 3, 77, 2, 1, 1", s.Scored, s.Average, s.ToReview, s.Low, s.Decided)
	}
	if got := scores(s.Queue); !slices.Equal(got, []int{60, 90}) {
		t.Errorf("queue scores %v, want the plans 60 then 90 only", got)
	}
	if got := scores(s.DecidedRows); !slices.Equal(got, []int{80}) {
		t.Errorf("decided scores %v, want the approved plan 80 only", got)
	}
	if len(s.Weeks) != store.ConfidenceWeeks {
		t.Fatalf("%d weeks, want %d", len(s.Weeks), store.ConfidenceWeeks)
	}
	if w := s.Weeks[len(s.Weeks)-1]; w.Plans != 3 || w.Average == nil || *w.Average != 77 {
		t.Errorf("this week = %+v, want the 3 plans averaging 77", w)
	}
	if w := s.Weeks[0]; w.Plans != 0 || w.Average != nil || w.Week.Weekday() != time.Monday {
		t.Errorf("first week = %+v, want an empty Monday-start week", w)
	}
}
