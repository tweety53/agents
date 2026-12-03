package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

func (f *fakeStore) ConfidenceTags(context.Context) ([]records.ConfidenceTag, error) {
	return []records.ConfidenceTag{{Tag: "missing-fixture", Count: len(f.confidence)}}, nil
}

// ConfidenceSummary answers f.confidence whole -- the plan-only filter is the store's, tested there --
// with the to-review rows queued and the rest decided; a fixed week carries the average when one exists.
func (f *fakeStore) ConfidenceSummary(context.Context) (store.ConfidenceSummary, error) {
	s := store.ConfidenceSummary{Queue: []records.ConfidenceEstimate{}, DecidedRows: []records.ConfidenceEstimate{}}
	sum := 0
	for _, e := range f.confidence {
		s.Scored++
		sum += e.Score
		if e.ReviewStatus == "to-review" {
			s.ToReview++
			s.Queue = append(s.Queue, e)
		} else {
			s.Decided++
			s.DecidedRows = append(s.DecidedRows, e)
		}
	}
	week := store.ConfidenceWeek{Week: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC), Plans: s.Scored}
	if s.Scored > 0 {
		avg := sum / s.Scored
		s.Average, week.Average = &avg, &avg
	}
	s.Weeks = []store.ConfidenceWeek{week}
	return s, nil
}

func (f *fakeStore) ReviewConfidenceEstimate(_ context.Context, projectKey string, id int64, status, reason string) error {
	for i, e := range f.confidence {
		if e.Project == projectKey && e.ID == id {
			f.confidence[i].ReviewStatus, f.confidence[i].Reason = status, reason
			return nil
		}
	}
	return store.ErrConfidenceEstimateNotFound
}

// TestConfidenceRoutes: no route serves one change's estimates; the tags
// route lists the tags; the summary route answers the tiles, the weeks and
// both lists, with a null average and empty lists when no plan was scored;
// PATCH review moves the row from the queue to the decided list with its
// reason (204) and answers 404 for an unknown id.
func TestConfidenceRoutes(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	ts := newTestServer(t, fs)
	fs.confidence = []records.ConfidenceEstimate{{ID: 1, Project: "proj", Change: "kan-1", Stage: "plan", Score: 80, Gaps: []string{"g"}, Tags: []string{"missing-fixture"}, Disposition: "later", ReviewStatus: "to-review"}}

	// The run page shows no confidence: no route serves one change's estimates.
	if code, body := doGet(t, ts, "/api/v1/confidence/proj/kan-1"); code != http.StatusNotFound || strings.Contains(body, `"score"`) {
		t.Errorf("GET change estimates = %d %q, want 404", code, body)
	}

	if code, body := doGet(t, ts, "/api/v1/confidence-tags"); code != http.StatusOK || body != `[{"tag":"missing-fixture","count":1}]`+"\n" {
		t.Errorf("GET tags = %d %q", code, body)
	}

	read := func() string {
		t.Helper()
		code, body := doGet(t, ts, "/api/v1/stats/confidence-summary")
		if code != http.StatusOK {
			t.Fatalf("GET summary = %d %q", code, body)
		}
		return body
	}
	fs.confidence = nil
	if body, want := read(), `{"scored":0,"average":null,"toReview":0,"low":0,"decidedTotal":0,"weeks":[{"week":"2026-11-30","plans":0,"average":null}],"queue":[],"decided":[]}`+"\n"; body != want {
		t.Errorf("GET summary with no plan = %s, want %s", body, want)
	}
	fs.confidence = []records.ConfidenceEstimate{{ID: 1, Project: "proj", Change: "kan-1", Stage: "plan", Score: 80, Gaps: []string{"g"}, Tags: []string{"missing-fixture"}, Disposition: "later", ReviewStatus: "to-review"}}
	type summaryDTO struct {
		Scored, ToReview, DecidedTotal int
		Average                        *int
		Weeks                          []struct {
			Week    string
			Plans   int
			Average *int
		}
		Queue, Decided []records.ConfidenceEstimate
	}
	decode := func() summaryDTO {
		t.Helper()
		var s summaryDTO
		if err := json.Unmarshal([]byte(read()), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := decode(); s.Scored != 1 || s.Average == nil || *s.Average != 80 || s.ToReview != 1 || len(s.Queue) != 1 || s.Queue[0].Score != 80 || len(s.Decided) != 0 ||
		len(s.Weeks) != 1 || s.Weeks[0].Week != "2026-11-30" || s.Weeks[0].Plans != 1 || s.Weeks[0].Average == nil || *s.Weeks[0].Average != 80 {
		t.Errorf("summary = %+v, want the one plan queued, its week and its average", s)
	}

	review := ts.URL + "/api/v1/confidence/proj/estimates/"
	if code, raw := patchJSON(t, review+"1/review", map[string]any{"status": "approved", "reason": "worth closing"}); code != http.StatusNoContent {
		t.Fatalf("PATCH review = %d (%s), want 204", code, raw)
	}
	if s := decode(); s.ToReview != 0 || len(s.Queue) != 0 || s.DecidedTotal != 1 || len(s.Decided) != 1 || s.Decided[0].ReviewStatus != "approved" || s.Decided[0].Reason != "worth closing" {
		t.Errorf("summary after approving = %+v, want the row decided with its reason", s)
	}
	if code, _ := patchJSON(t, review+"9/review", map[string]any{"status": "approved"}); code != http.StatusNotFound {
		t.Errorf("PATCH review of an unknown id = %d, want 404", code)
	}
	if code, _ := patchJSON(t, review+"x/review", map[string]any{"status": "approved"}); code != http.StatusBadRequest {
		t.Errorf("PATCH review of a non-numeric id = %d, want 400", code)
	}
}
