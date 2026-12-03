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

// pageOf reads the status's whole list and keeps the rows of one project:
// the table is read across projects, so a test looks only at its own.
func pageOf(t *testing.T, st *store.Store, status, projectKey string) []records.ConfidenceEstimate {
	t.Helper()
	var out []records.ConfidenceEstimate
	for offset := 0; ; offset += 100 {
		p, err := st.ConfidenceEstimatesPage(context.Background(), status, 100, offset)
		if err != nil {
			t.Fatalf("ConfidenceEstimatesPage(%s): %v", status, err)
		}
		for _, r := range p.Rows {
			if r.Project == projectKey {
				out = append(out, r)
			}
		}
		if len(p.Rows) < 100 {
			return out
		}
	}
}

// TestConfidenceEstimatesRoundTrip records two plan rows and reads them
// back, newest first, every field intact and both to-review whatever the
// caller sent; the tag list counts each tag. Tags are unique to this test:
// the table is read across projects.
func TestConfidenceEstimatesRoundTrip(t *testing.T) {
	t.Parallel()
	st, _, projectKey := newProjectStore(t)
	ctx := context.Background()
	shared, only := "rt-"+projectKey, "rt-only-"+projectKey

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

	rows := pageOf(t, st, "to-review", projectKey)
	if len(rows) != 2 {
		t.Fatalf("to-review: %d rows, want 2: %+v", len(rows), rows)
	}
	if g := rows[0]; g.Stage != "plan" || g.Task != "" || g.Score != 85 || g.Disposition != "raised" || g.ReviewStatus != "to-review" || g.Reason != "" ||
		!slices.Equal(g.Gaps, raised.Gaps) || !slices.Equal(g.Tags, raised.Tags) {
		t.Errorf("newest row = %+v, want the raised row, to-review", g)
	}
	if g := rows[1]; g.Stage != "plan" || g.Task != "" || g.Disposition != "later" || !slices.Equal(g.Gaps, plan.Gaps) {
		t.Errorf("second row = %+v, want the later row", g)
	}
	if p, err := st.ConfidenceEstimatesPage(ctx, "to-review", 1, 0); err != nil || len(p.Rows) != 1 || p.Total < 2 || p.ToReview != p.Total {
		t.Errorf("limit 1: %+v err %v, want one row, a total of 2 or more and the to-review count equal to it", p, err)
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

// TestReviewConfidenceEstimate: a review moves the row between the status
// lists and keeps its reason; moving it back clears the reason; an unknown
// status is invalid and another project's id is not found.
func TestReviewConfidenceEstimate(t *testing.T) {
	t.Parallel()
	st, _, projectKey := newProjectStore(t)
	ctx := context.Background()
	row, err := st.RecordConfidenceEstimate(ctx, projectKey, records.ConfidenceEstimate{Change: "kan-1", Stage: "plan", Score: 80, Disposition: "later", Gaps: []string{"g"}, Tags: []string{"rv-" + projectKey}})
	if err != nil {
		t.Fatal(err)
	}
	before, err := st.ConfidenceEstimatesPage(ctx, "declined", 1, 0)
	if err != nil {
		t.Fatal(err)
	}

	if err := st.ReviewConfidenceEstimate(ctx, projectKey, row.ID, "declined", "not a real gap"); err != nil {
		t.Fatalf("decline: %v", err)
	}
	if rows := pageOf(t, st, "to-review", projectKey); len(rows) != 0 {
		t.Errorf("to-review after a decline = %+v, want none", rows)
	}
	if rows := pageOf(t, st, "declined", projectKey); len(rows) != 1 || rows[0].ReviewStatus != "declined" || rows[0].Reason != "not a real gap" {
		t.Errorf("declined = %+v, want the row with its reason", rows)
	}
	// Other tests record in parallel, never decline: the declined count moved by this row at least.
	if after, err := st.ConfidenceEstimatesPage(ctx, "to-review", 1, 0); err != nil || after.Declined < before.Declined+1 {
		t.Errorf("declined count %d (err %v), want at least %d", after.Declined, err, before.Declined+1)
	}

	if err := st.ReviewConfidenceEstimate(ctx, projectKey, row.ID, "to-review", ""); err != nil {
		t.Fatalf("move back: %v", err)
	}
	if rows := pageOf(t, st, "to-review", projectKey); len(rows) != 1 || rows[0].Reason != "" {
		t.Errorf("to-review after moving back = %+v, want the row with no reason", rows)
	}

	if err := st.ReviewConfidenceEstimate(ctx, projectKey, row.ID, "fixed", ""); !errors.Is(err, store.ErrConfidenceEstimateInvalid) {
		t.Errorf("unknown status: err = %v, want ErrConfidenceEstimateInvalid", err)
	}
	if err := st.ReviewConfidenceEstimate(ctx, "no-such-project", row.ID, "approved", ""); !errors.Is(err, store.ErrConfidenceEstimateNotFound) {
		t.Errorf("another project's id: err = %v, want ErrConfidenceEstimateNotFound", err)
	}
	if _, err := st.ConfidenceEstimatesPage(ctx, "", 10, 0); !errors.Is(err, store.ErrConfidenceEstimateInvalid) {
		t.Errorf("page with no status: err = %v, want ErrConfidenceEstimateInvalid", err)
	}
}

// TestConfidenceEstimateRefusals: every shape the boundary refuses is
// ErrConfidenceEstimateInvalid and writes nothing.
func TestConfidenceEstimateRefusals(t *testing.T) {
	t.Parallel()
	st, _, projectKey := newProjectStore(t)
	ok := records.ConfidenceEstimate{Change: "kan-1", Stage: "plan", Score: 80, Disposition: "later", Gaps: []string{"g"}, Tags: []string{"refusal-" + projectKey}}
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
	if rows := pageOf(t, st, "to-review", projectKey); len(rows) != 0 {
		t.Errorf("after refusals: %+v, want no row", rows)
	}
}

// TestConfidenceHundredIsKeptOutsideTheReviewList: a 100% estimate with no gap and no tag is stored, and no
// review list or count holds it.
func TestConfidenceHundredIsKeptOutsideTheReviewList(t *testing.T) {
	t.Parallel()
	st, pool, projectKey := newProjectStore(t)
	ctx := context.Background()
	before, err := st.ConfidenceEstimatesPage(ctx, "to-review", 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordConfidenceEstimate(ctx, projectKey, records.ConfidenceEstimate{Change: "kan-100", Stage: "plan", Score: 100, Disposition: "raised"}); err != nil {
		t.Fatalf("a 100%% estimate with no gap and no tag: %v", err)
	}
	if n := countFor(t, pool, projectKey, "kan-100"); n != 1 {
		t.Fatalf("kan-100 holds %d rows, want 1", n)
	}
	after, err := st.ConfidenceEstimatesPage(ctx, "to-review", 100, 0)
	if err != nil || after.ToReview != before.ToReview || after.Total != before.Total {
		t.Errorf("the review list changed: before %+v after %+v (%v)", before.ToReview, after.ToReview, err)
	}
}

// TestConfidenceGaplessEstimateIsKeptOutsideTheReviewList: an estimate below 100% whose every gap the gap judge
// dropped — no gap and no tag — is stored with its score, and no review list or count holds it, nor an older
// gapless implement row.
func TestConfidenceGaplessEstimateIsKeptOutsideTheReviewList(t *testing.T) {
	t.Parallel()
	st, pool, projectKey := newProjectStore(t)
	ctx := context.Background()
	before, err := st.ConfidenceEstimatesPage(ctx, "to-review", 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordConfidenceEstimate(ctx, projectKey, records.ConfidenceEstimate{Change: "kan-judged", Stage: "plan", Score: 60, Disposition: "later"}); err != nil {
		t.Fatalf("a gapless plan estimate: %v", err)
	}
	seedImplement(t, pool, projectKey, records.ConfidenceEstimate{Change: "kan-judged", Task: "2", Score: 70})
	if n := countFor(t, pool, projectKey, "kan-judged"); n != 2 {
		t.Fatalf("kan-judged holds %d rows, want 2", n)
	}
	after, err := st.ConfidenceEstimatesPage(ctx, "to-review", 100, 0)
	if err != nil || after.ToReview != before.ToReview || after.Total != before.Total {
		t.Errorf("the review list changed: before %+v after %+v (%v)", before.ToReview, after.ToReview, err)
	}
}

// TestConfidenceToReviewHoldsOnlyLowImplementEstimates: an older implement estimate reaches To review, list and
// count, only below 90%; a plan estimate below 100% still reaches it.
func TestConfidenceToReviewHoldsOnlyLowImplementEstimates(t *testing.T) {
	t.Parallel()
	st, pool, projectKey := newProjectStore(t)
	ctx := context.Background()
	seedImplement(t, pool, projectKey, records.ConfidenceEstimate{Change: "kan-90", Task: "1", Score: 92, Gaps: []string{"g"}, Tags: []string{"t"}})
	seedImplement(t, pool, projectKey, records.ConfidenceEstimate{Change: "kan-90", Task: "2", Score: 89, Gaps: []string{"g"}, Tags: []string{"t"}})
	if _, err := st.RecordConfidenceEstimate(ctx, projectKey, records.ConfidenceEstimate{Change: "kan-90", Stage: "plan", Score: 95, Disposition: "later", Gaps: []string{"g"}, Tags: []string{"t"}}); err != nil {
		t.Fatal(err)
	}
	var got []int
	for _, r := range pageOf(t, st, "to-review", projectKey) {
		got = append(got, r.Score)
	}
	if !slices.Equal(got, []int{95, 89}) {
		t.Errorf("to-review scores %v, want the plan 95 and the implement 89 only", got)
	}
}
