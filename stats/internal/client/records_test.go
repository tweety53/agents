package client_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/client"
	"github.com/tweety53/agents/stats/internal/records"
)

// minimalDispatch is the smallest dispatch a caller records: what ran, on
// what model, and when it started.
func minimalDispatch() records.Dispatch {
	return records.Dispatch{
		Role:      "implementer",
		Model:     "opus",
		StartedAt: time.Date(2026, 8, 22, 9, 0, 0, 0, time.UTC),
	}
}

// minimalFinding is the smallest finding a panel slot records.
func minimalFinding() records.Finding {
	return records.Finding{
		Ref:      "F1",
		Round:    0,
		Slot:     "principles",
		Severity: "major",
		Note:     "the handler swallows the decode error",
		Status:   "open",
	}
}

// TestRecordDispatchReturnsTheRecordedRow pins that a 201 is read as
// success and that the row the daemon allocated -- its id and its seq,
// neither of which the caller could know -- comes back to the caller
// rather than being discarded with the response body.
func TestRecordDispatchReturnsTheRecordedRow(t *testing.T) {
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/records/proj/kan-1/dispatches" {
			t.Errorf("request = %s %s, want POST /api/v1/records/proj/kan-1/dispatches", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":7,"seq":3,"role":"implementer","model":"opus","startedAt":"2026-08-22T09:00:00Z"}`))
	}))
	defer srv.Close()

	c := client.New(srv.URL, srv.Client())
	got, err := c.RecordDispatch(context.Background(), "proj", "kan-1", minimalDispatch())
	if err != nil {
		t.Fatalf("RecordDispatch: %v", err)
	}
	if got.ID != 7 || got.Seq != 3 {
		t.Errorf("recorded dispatch = %+v, want id 7 and seq 3 as the daemon allocated them", got)
	}
}

// TestRecordFindingAcceptsBothCreatedAndUpdated pins that the daemon's two
// success codes are both success to this client, and that the client says
// which one it was. An upsert answers 201 when it inserted and 200 when it
// replaced, and a client that recognised only one of them would send every
// fix round's restated finding to the journal for a write that had already
// landed.
//
// The created result is why the split exists at all: `flow record
// finding` prints "recorded: F<n>" on an insert and "updated: F<n>" on a
// replace, so a panel run can tell a new finding from a restated one. A
// client that dropped the flag would make the store's own created result,
// the handler's two status codes and the tests for both dead weight.
func TestRecordFindingAcceptsBothCreatedAndUpdated(t *testing.T) {
	for _, tc := range []struct {
		status      int
		wantCreated bool
	}{
		{http.StatusCreated, true},
		{http.StatusOK, false},
	} {
		srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(`{"ref":"F1","round":1,"slot":"principles","severity":"major","note":"n","status":"open"}`))
		}))

		c := client.New(srv.URL, srv.Client())
		got, created, err := c.RecordFinding(context.Background(), "proj", "kan-1", minimalFinding())
		if err != nil {
			t.Errorf("RecordFinding against a %d: %v", tc.status, err)
		}
		if got.Round != 1 {
			t.Errorf("RecordFinding against a %d returned %+v, want the daemon's own stored row", tc.status, got)
		}
		if created != tc.wantCreated {
			t.Errorf("RecordFinding against a %d reported created = %t, want %t", tc.status, created, tc.wantCreated)
		}
		srv.Close()
	}
}

// TestSetFindingStatusDistinguishesAnUnknownRefFromAnUnreachableStore is
// the mapping the never-block guarantee rests on: a 404 means the daemon
// answered and the ref is wrong, which no replay can fix, while anything
// that is not the daemon answering is ErrUnavailable and belongs in the
// journal.
func TestSetFindingStatusDistinguishesAnUnknownRefFromAnUnreachableStore(t *testing.T) {
	ok := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.Path != "/api/v1/records/proj/kan-1/findings/F1" {
			t.Errorf("request = %s %s, want PATCH /api/v1/records/proj/kan-1/findings/F1", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer ok.Close()
	if err := client.New(ok.URL, ok.Client()).SetFindingStatus(context.Background(), "proj", "kan-1", "F1", "fixed", ""); err != nil {
		t.Fatalf("SetFindingStatus against a 204: %v", err)
	}

	missing := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"store: finding not found: F9 in proj/kan-1"}`))
	}))
	defer missing.Close()
	err := client.New(missing.URL, missing.Client()).SetFindingStatus(context.Background(), "proj", "kan-1", "F9", "fixed", "")
	if !errors.Is(err, client.ErrNotFound) {
		t.Errorf("SetFindingStatus for an unknown ref = %v, want ErrNotFound", err)
	}

	rejected := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"status is required"}`))
	}))
	defer rejected.Close()
	err = client.New(rejected.URL, rejected.Client()).SetFindingStatus(context.Background(), "proj", "kan-1", "F1", "", "")
	if !errors.Is(err, client.ErrRecordRejected) {
		t.Errorf("SetFindingStatus refused by the daemon = %v, want ErrRecordRejected -- a caller mistake, never a journalled write", err)
	}
}

// TestGetRunRecordReadsTheWholeRecord pins that the record comes back
// decoded, and that a change the daemon has never heard of is ErrNotFound
// rather than an empty record -- the distinction a render reports as "no
// rows of this kind" versus "no such change".
func TestGetRunRecordReadsTheWholeRecord(t *testing.T) {
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/records/proj/kan-1" {
			t.Errorf("request = %s %s, want GET /api/v1/records/proj/kan-1", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"change":"kan-1","dispatches":[{"id":1,"seq":1,"role":"implementer","model":"opus","startedAt":"2026-08-22T09:00:00Z"}],"findings":[{"ref":"F1","round":0,"slot":"principles","severity":"major","note":"n","status":"open"}]}`))
	}))
	defer srv.Close()

	got, err := client.New(srv.URL, srv.Client()).GetRunRecord(context.Background(), "proj", "kan-1")
	if err != nil {
		t.Fatalf("GetRunRecord: %v", err)
	}
	if got.Change != "kan-1" || len(got.Dispatches) != 1 || len(got.Findings) != 1 {
		t.Errorf("record = %+v, want one dispatch and one finding for kan-1", got)
	}

	missing := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"store: change not found: proj/kan-9"}`))
	}))
	defer missing.Close()
	if _, err := client.New(missing.URL, missing.Client()).GetRunRecord(context.Background(), "proj", "kan-9"); !errors.Is(err, client.ErrNotFound) {
		t.Errorf("GetRunRecord for an unknown change = %v, want ErrNotFound", err)
	}
}

// TestRecordCallsFallBackWhenNothingTrustworthyAnswers pins the whole
// never-block guarantee for the record verb, on every one of its four
// calls at once: a refused connection and a look-alike 200 from something
// that is not the daemon must both be ErrUnavailable, which is the error
// the CLI journals on. A route that classified either of them as anything
// else would either block the pipeline or silently drop the record.
func TestRecordCallsFallBackWhenNothingTrustworthyAnswers(t *testing.T) {
	lookAlike := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":1,"seq":1,"change":"kan-1"}`))
	}))
	defer lookAlike.Close()

	calls := map[string]func(*client.Client) error{
		"RecordDispatch": func(c *client.Client) error {
			_, err := c.RecordDispatch(context.Background(), "proj", "kan-1", minimalDispatch())
			return err
		},
		"RecordFinding": func(c *client.Client) error {
			_, _, err := c.RecordFinding(context.Background(), "proj", "kan-1", minimalFinding())
			return err
		},
		"SetFindingStatus": func(c *client.Client) error {
			return c.SetFindingStatus(context.Background(), "proj", "kan-1", "F1", "fixed", "")
		},
		"GetRunRecord": func(c *client.Client) error {
			_, err := c.GetRunRecord(context.Background(), "proj", "kan-1")
			return err
		},
		"GetRenderedRecord": func(c *client.Client) error {
			_, err := c.GetRenderedRecord(context.Background(), "proj", "kan-1", "ledger")
			return err
		},
	}

	for name, call := range calls {
		t.Run(name+" on a dead port", func(t *testing.T) {
			err := call(client.New(deadPortURL(t), &http.Client{Timeout: time.Second}))
			if !errors.Is(err, client.ErrUnavailable) {
				t.Errorf("err = %v, want ErrUnavailable", err)
			}
		})
		t.Run(name+" against a response with no daemon header", func(t *testing.T) {
			if err := call(client.New(lookAlike.URL, lookAlike.Client())); !errors.Is(err, client.ErrUnavailable) {
				t.Errorf("err = %v, want ErrUnavailable (a look-alike answer must fall back)", err)
			}
		})
	}
}

// TestEndDispatchReadsTheClosedRowAndDistinguishesAnUnknownKey pins both
// halves of the closing call's contract.
//
// A 200 is success and the row comes back closed, so a caller can report
// which dispatch it just ended. A 404 is ErrNotFound and NOT ErrUnavailable
// -- the daemon answered -- which is the distinction the CLI's own handling
// rests on: this one 404 is journalled rather than reported, because the
// begin it closes may still be sitting in the same journal ahead of it, and
// a client that read the answer as a transport failure would be indistinguishable
// from a store that was never reached.
func TestEndDispatchReadsTheClosedRowAndDistinguishesAnUnknownKey(t *testing.T) {
	end := records.DispatchEnd{
		SessionToken: "mf-client-end",
		Key:          "task-6-implementer",
		CommitSHA:    "abc1234",
		Outcome:      "completed",
		EndedAt:      time.Date(2026, 8, 22, 9, 30, 0, 0, time.UTC),
	}

	t.Run("closed", func(t *testing.T) {
		srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/api/v1/records/proj/kan-1/dispatches/end" {
				t.Errorf("request = %s %s, want POST /api/v1/records/proj/kan-1/dispatches/end", r.Method, r.URL.Path)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":7,"seq":3,"role":"implementer","model":"opus","key":"task-6-implementer","commitSha":"abc1234","outcome":"completed","startedAt":"2026-08-22T09:00:00Z","endedAt":"2026-08-22T09:30:00Z"}`))
		}))
		defer srv.Close()

		got, err := client.New(srv.URL, srv.Client()).EndDispatch(context.Background(), "proj", "kan-1", end)
		if err != nil {
			t.Fatalf("EndDispatch: %v", err)
		}
		if got.Seq != 3 || got.EndedAt == nil {
			t.Errorf("closed dispatch = %+v, want seq 3 and a non-nil endedAt", got)
		}
	})

	t.Run("unknown key", func(t *testing.T) {
		srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no dispatch under that key"}`))
		}))
		defer srv.Close()

		_, err := client.New(srv.URL, srv.Client()).EndDispatch(context.Background(), "proj", "kan-1", end)
		if !errors.Is(err, client.ErrNotFound) {
			t.Fatalf("EndDispatch against a 404 = %v, want ErrNotFound", err)
		}
		if errors.Is(err, client.ErrUnavailable) {
			t.Error("a 404 was classified as an unreachable store -- the daemon answered, and the CLI's journalling decision depends on telling the two apart")
		}
	})
}

// TestClientRecordDecisionRoundTrip drives RecordDecision and ListDecisions
// against one server that actually stores what it is posted -- a genuine
// round trip, not a client reading back a canned response -- so a mismatch
// between what the client sends and what it later expects to read fails
// here rather than only in the daemon's own route test.
func TestClientRecordDecisionRoundTrip(t *testing.T) {
	var stored []records.Decision
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/records/proj/kan-1/decisions":
			var in records.Decision
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Fatalf("decode POST decisions body: %v", err)
			}
			in.ID = int64(len(stored) + 1)
			in.RecordedAt = time.Date(2026, 9, 9, 12, 0, 0, 0, time.UTC)
			stored = append([]records.Decision{in}, stored...)
			w.WriteHeader(http.StatusCreated)
			body, _ := json.Marshal(in)
			_, _ = w.Write(body)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/records/proj/kan-1/decisions":
			w.WriteHeader(http.StatusOK)
			body, _ := json.Marshal(stored)
			_, _ = w.Write(body)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	c := client.New(srv.URL, srv.Client())
	in := records.Decision{SessionToken: "mf-decide-1", Decision: json.RawMessage(`{"class":"regular"}`)}
	recorded, created, err := c.RecordDecision(context.Background(), "proj", "kan-1", in)
	if err != nil {
		t.Fatalf("RecordDecision: %v", err)
	}
	if !created {
		t.Errorf("RecordDecision created = false, want true for a brand-new session token")
	}
	if recorded.SessionToken != "mf-decide-1" || string(recorded.Decision) != `{"class":"regular"}` {
		t.Fatalf("RecordDecision returned %+v, want the daemon's own stored row", recorded)
	}

	got, err := c.ListDecisions(context.Background(), "proj", "kan-1")
	if err != nil {
		t.Fatalf("ListDecisions: %v", err)
	}
	if len(got) != 1 || got[0].SessionToken != "mf-decide-1" {
		t.Fatalf("ListDecisions = %+v, want the one decision just recorded", got)
	}
}

// TestGetRenderedRecordReadsTheEnvelope pins the rendered-record read:
// the request hits the render route for the named kind, a 200 envelope is
// decoded as the daemon sent it -- body, or missing with an empty body --
// and a 404 stays ErrNotFound, the skew signal runRecordRender stops on.
func TestGetRenderedRecordReadsTheEnvelope(t *testing.T) {
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/records/proj/kan-1/render/ledger" {
			t.Errorf("request = %s %s, want GET /api/v1/records/proj/kan-1/render/ledger", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"missing":false,"body":"# SDD ledger\n"}`))
	}))
	defer srv.Close()

	got, err := client.New(srv.URL, srv.Client()).GetRenderedRecord(context.Background(), "proj", "kan-1", "ledger")
	if err != nil {
		t.Fatalf("GetRenderedRecord: %v", err)
	}
	if got.Missing || got.Body != "# SDD ledger\n" {
		t.Errorf("envelope = %+v, want the daemon's body and not missing", got)
	}

	missing := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"missing":true,"body":""}`))
	}))
	defer missing.Close()
	got, err = client.New(missing.URL, missing.Client()).GetRenderedRecord(context.Background(), "proj", "kan-1", "ledger")
	if err != nil {
		t.Fatalf("GetRenderedRecord (missing): %v", err)
	}
	if !got.Missing || got.Body != "" {
		t.Errorf("envelope = %+v, want missing with an empty body", got)
	}

	skew := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"404 page not found"}`))
	}))
	defer skew.Close()
	if _, err := client.New(skew.URL, skew.Client()).GetRenderedRecord(context.Background(), "proj", "kan-1", "ledger"); !errors.Is(err, client.ErrNotFound) {
		t.Errorf("GetRenderedRecord against a route-less daemon = %v, want ErrNotFound", err)
	}
}

// minimalSubstitution is the smallest substitution a conductor records.
func minimalSubstitution() records.Substitution {
	return records.Substitution{
		Guard:        "gather-dispatch-context",
		Shape:        "cross-repo",
		Substitution: "composed the dispatch bundle by hand",
		RecordedAt:   time.Date(2026, 9, 13, 10, 0, 0, 0, time.UTC),
	}
}

// TestClientPostChangeSummary pins the summary write's client shape: POST
// to the change's summary URL carrying the summary verbatim, decoding the
// recorded row, and reporting created from the 201/200 split the route
// makes between an insert and a last-write-wins replacement.
func TestClientPostChangeSummary(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/records/proj/kan-1/summary":
			var in records.ChangeSummary
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Fatalf("decode POST summary body: %v", err)
			}
			bodies = append(bodies, in.Summary)
			in.ID = int64(len(bodies))
			in.RecordedAt = time.Date(2026, 9, 19, 12, 0, 0, 0, time.UTC)
			status := http.StatusCreated
			if len(bodies) > 1 {
				status = http.StatusOK
			}
			w.WriteHeader(status)
			body, _ := json.Marshal(in)
			_, _ = w.Write(body)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	c := client.New(srv.URL, srv.Client())
	first, created, err := c.PostChangeSummary(context.Background(), "proj", "kan-1", "first run's summary")
	if err != nil {
		t.Fatalf("PostChangeSummary: %v", err)
	}
	if !created {
		t.Errorf("first PostChangeSummary created = false, want true")
	}
	if first.ID != 1 {
		t.Errorf("first PostChangeSummary ID = %d, want 1", first.ID)
	}

	second, created, err := c.PostChangeSummary(context.Background(), "proj", "kan-1", "fix run's summary")
	if err != nil {
		t.Fatalf("second PostChangeSummary: %v", err)
	}
	if created {
		t.Errorf("second PostChangeSummary created = true, want false (replaced)")
	}
	if second.Summary != "fix run's summary" {
		t.Errorf("second PostChangeSummary summary = %q, want the replaced row's text", second.Summary)
	}
	if len(bodies) != 2 || bodies[1] != "fix run's summary" {
		t.Errorf("wire bodies = %q, want both writes carried their own summary verbatim", bodies)
	}
}
