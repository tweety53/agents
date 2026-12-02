package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

func (f *fakeStore) ConfidenceTags(context.Context) ([]records.ConfidenceTag, error) {
	return []records.ConfidenceTag{{Tag: "missing-fixture", Count: len(f.confidence)}}, nil
}

func (f *fakeStore) ConfidenceEstimatesPage(_ context.Context, status string, limit, offset int) (store.ConfidencePage, error) {
	if status != "to-review" && status != "approved" && status != "declined" {
		return store.ConfidencePage{}, fmt.Errorf("%w: status", store.ErrConfidenceEstimateInvalid)
	}
	p := store.ConfidencePage{}
	out := []records.ConfidenceEstimate{}
	for _, e := range f.confidence {
		switch e.ReviewStatus {
		case "to-review":
			p.ToReview++
		case "approved":
			p.Approved++
		case "declined":
			p.Declined++
		}
		if e.ReviewStatus == status {
			out = append(out, e)
		}
	}
	p.Total, p.Rows = len(out), out[min(offset, len(out)):min(offset+limit, len(out))]
	return p, nil
}

func (f *fakeStore) ConfidenceEstimatesForChange(_ context.Context, projectKey, change string) ([]records.ConfidenceEstimate, error) {
	out := []records.ConfidenceEstimate{}
	for _, e := range f.confidence {
		if e.Project == projectKey && e.Change == change {
			out = append(out, e)
		}
	}
	return out, nil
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

// TestConfidenceRoutes: the tags route lists the tags; the page route answers the rows of one review status
// with the total, the paging echo and every status's count, and refuses a
// bad limit or a missing status (400); PATCH review moves the row to another
// status with its reason (204) and answers 404 for an unknown id.
func TestConfidenceRoutes(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	ts := newTestServer(t, fs)
	fs.confidence = []records.ConfidenceEstimate{{ID: 1, Project: "proj", Change: "kan-1", Stage: "implement", Task: "2+3", Score: 80, Gaps: []string{"g"}, Tags: []string{"missing-fixture"}, ReviewStatus: "to-review"}}

	if code, body := doGet(t, ts, "/api/v1/confidence/proj/kan-1"); code != http.StatusOK || !strings.Contains(body, `"score":80`) {
		t.Errorf("GET change estimates = %d %q, want the recorded row", code, body)
	}
	if code, body := doGet(t, ts, "/api/v1/confidence/proj/other"); code != http.StatusOK || body != "[]\n" {
		t.Errorf("GET another change's estimates = %d %q, want []", code, body)
	}

	if code, body := doGet(t, ts, "/api/v1/confidence-tags"); code != http.StatusOK || body != `[{"tag":"missing-fixture","count":1}]`+"\n" {
		t.Errorf("GET tags = %d %q", code, body)
	}

	type pageDTO struct {
		Total, ToReview, Approved, Declined, Limit, Offset int
		Rows                                               []records.ConfidenceEstimate
	}
	read := func(status string) pageDTO {
		t.Helper()
		code, body := doGet(t, ts, "/api/v1/stats/confidence-estimates?status="+status+"&limit=5")
		var page pageDTO
		if err := json.Unmarshal([]byte(body), &page); code != http.StatusOK || err != nil {
			t.Fatalf("GET page %s = %d %q (%v)", status, code, body, err)
		}
		return page
	}
	if page := read("to-review"); page.Total != 1 || page.ToReview != 1 || page.Approved != 0 || page.Limit != 5 || page.Offset != 0 || len(page.Rows) != 1 || page.Rows[0].Score != 80 {
		t.Errorf("page = %+v, want the one row, total 1, limit 5 and the status counts", page)
	}
	if code, body := doGet(t, ts, "/api/v1/stats/confidence-estimates?status=approved"); code != http.StatusOK || !containsRowsEmpty(body) {
		t.Errorf("GET page for a status with no row = %d %q, want an empty rows array", code, body)
	}
	if code, _ := doGet(t, ts, "/api/v1/stats/confidence-estimates?status=to-review&limit=0"); code != http.StatusBadRequest {
		t.Errorf("GET page limit=0 = %d, want 400", code)
	}
	if code, _ := doGet(t, ts, "/api/v1/stats/confidence-estimates"); code != http.StatusBadRequest {
		t.Errorf("GET page with no status = %d, want 400", code)
	}

	review := ts.URL + "/api/v1/confidence/proj/estimates/"
	if code, raw := patchJSON(t, review+"1/review", map[string]any{"status": "approved", "reason": "worth closing"}); code != http.StatusNoContent {
		t.Fatalf("PATCH review = %d (%s), want 204", code, raw)
	}
	if page := read("approved"); page.Total != 1 || page.ToReview != 0 || page.Approved != 1 || len(page.Rows) != 1 || page.Rows[0].ReviewStatus != "approved" || page.Rows[0].Reason != "worth closing" {
		t.Errorf("approved page = %+v, want the row with its reason", page)
	}
	if code, _ := patchJSON(t, review+"9/review", map[string]any{"status": "approved"}); code != http.StatusNotFound {
		t.Errorf("PATCH review of an unknown id = %d, want 404", code)
	}
	if code, _ := patchJSON(t, review+"x/review", map[string]any{"status": "approved"}); code != http.StatusBadRequest {
		t.Errorf("PATCH review of a non-numeric id = %d, want 400", code)
	}
}

func containsRowsEmpty(body string) bool {
	var p struct{ Rows []json.RawMessage }
	return json.Unmarshal([]byte(body), &p) == nil && p.Rows != nil && len(p.Rows) == 0
}
