package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/records"
)

// TestRecordDispatchKeepsOneRowPerRequest pins that one key begun for two
// /flow-interactive requests -- each request's first review is
// panel-1-primary -- keeps a row per request: request 2's begin, after
// request 1's row closed or while it is still open, neither reopens nor
// rewrites request 1's row, and an end naming a request closes its own row.
func TestRecordDispatchKeepsOneRowPerRequest(t *testing.T) {
	t.Parallel()
	for _, closeFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("closed=%v", closeFirst), func(t *testing.T) {
			t.Parallel()
			st, _ := newRecordStore(t)
			ctx := context.Background()
			projectKey := fmt.Sprintf("proj-reqkey-%v-%d", closeFirst, time.Now().UnixNano())
			seedChange(t, st, projectKey, "kan-1")
			one, two := 1, 2
			d := baseDispatch("reviewer", "opus")
			d.SessionToken, d.Key, d.Slot, d.Effort, d.Request, d.AgentID = "tok", "panel-1-primary", "primary", "high", &one, "a1111111111111111"
			first, err := st.RecordDispatch(ctx, projectKey, "kan-1", d)
			if err != nil {
				t.Fatalf("RecordDispatch request 1: %v", err)
			}
			if closeFirst {
				if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
					SessionToken: "tok", Key: d.Key, Outcome: "completed", EndedAt: d.StartedAt.Add(10 * time.Minute),
				}); err != nil {
					t.Fatalf("EndDispatch request 1: %v", err)
				}
			}
			d.Model, d.Effort, d.Request, d.AgentID = "sonnet", "low", &two, "a2222222222222222"
			d.StartedAt = d.StartedAt.Add(time.Hour)
			second, err := st.RecordDispatch(ctx, projectKey, "kan-1", d)
			if err != nil {
				t.Fatalf("RecordDispatch request 2: %v", err)
			}
			if second.ID == first.ID {
				t.Fatalf("request 2's begin reused request 1's row %d", first.ID)
			}
			if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
				SessionToken: "tok", Key: d.Key, Request: &two, Outcome: "completed", EndedAt: d.StartedAt.Add(10 * time.Minute),
			}); err != nil {
				t.Fatalf("EndDispatch request 2: %v", err)
			}
			rec, err := st.RunRecord(ctx, projectKey, "kan-1")
			if err != nil {
				t.Fatalf("RunRecord: %v", err)
			}
			if len(rec.Dispatches) != 2 {
				t.Fatalf("RunRecord has %d dispatches, want 2", len(rec.Dispatches))
			}
			for _, r := range rec.Dispatches {
				want := map[int]string{1: "opus/high/a1111111111111111", 2: "sonnet/low/a2222222222222222"}[*r.Request]
				if got := r.Model + "/" + r.Effort + "/" + r.AgentID; got != want {
					t.Errorf("request %d row = %s, want %s", *r.Request, got, want)
				}
				if *r.Request == 2 && r.EndedAt == nil {
					t.Errorf("request 2's row is still open after its end")
				}
				if *r.Request == 1 && (r.EndedAt != nil) != closeFirst {
					t.Errorf("request 1's row ended = %v, want %v", r.EndedAt != nil, closeFirst)
				}
			}
		})
	}
}

// TestDispatchKeyRequestEdges pins the per-request key's edges: a launch
// stamps only the key's latest empty row, never an older request's; an end
// naming a request still finds a row begun with no request; and a later
// begin naming no request opens its own row instead of reopening another
// request's closed one.
func TestDispatchKeyRequestEdges(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-reqedge-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	one, two := 1, 2
	d := baseDispatch("reviewer", "opus")
	d.SessionToken, d.Key, d.Request = "tok", "panel-1-primary", &one
	first, err := st.RecordDispatch(ctx, projectKey, "kan-1", d)
	if err != nil {
		t.Fatal(err)
	}
	d.Request, d.StartedAt = &two, d.StartedAt.Add(time.Hour)
	second, err := st.RecordDispatch(ctx, projectKey, "kan-1", d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.StampDispatchAgent(ctx, "tok", d.Key, "a2222222222222222"); err != nil {
		t.Fatal(err)
	}
	rows := func() map[int64]records.Dispatch {
		t.Helper()
		rec, err := st.RunRecord(ctx, projectKey, "kan-1")
		if err != nil {
			t.Fatal(err)
		}
		m := map[int64]records.Dispatch{}
		for _, r := range rec.Dispatches {
			m[r.ID] = r
		}
		return m
	}
	if m := rows(); m[first.ID].AgentID != "" || m[second.ID].AgentID != "a2222222222222222" {
		t.Errorf("stamp: request 1 agent %q, request 2 agent %q; want only request 2 stamped", m[first.ID].AgentID, m[second.ID].AgentID)
	}

	n := baseDispatch("reviewer", "opus")
	n.SessionToken, n.Key = "tok", "panel-9-primary"
	bare, err := st.RecordDispatch(ctx, projectKey, "kan-1", n)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: "tok", Key: n.Key, Request: &two, Outcome: "completed", EndedAt: n.StartedAt.Add(time.Minute),
	}); err != nil {
		t.Fatalf("end naming a request on a request-less row: %v", err)
	}
	if rows()[bare.ID].EndedAt == nil {
		t.Errorf("end naming request 2 left the request-less row open")
	}

	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: "tok", Key: d.Key, Request: &two, Outcome: "completed", EndedAt: d.StartedAt.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	later := baseDispatch("reviewer", "opus")
	later.SessionToken, later.Key, later.StartedAt = "tok", d.Key, d.StartedAt.Add(time.Hour)
	third, err := st.RecordDispatch(ctx, projectKey, "kan-1", later)
	if err != nil {
		t.Fatal(err)
	}
	if third.ID == second.ID || third.Request != nil {
		t.Errorf("a later request-less begin took row %d (request %v), want a new request-less row", third.ID, third.Request)
	}
	if rows()[second.ID].EndedAt == nil {
		t.Errorf("request 2's closed row was reopened")
	}
}

// TestRequestlessBeginLeavesAClosedRequestRow: a key's row of a request
// that has ended stays closed when a later begin naming no request comes
// under the same key; that begin opens a request-less row of its own.
func TestRequestlessBeginLeavesAClosedRequestRow(t *testing.T) {
	t.Parallel()
	st, _ := newRecordStore(t)
	ctx := context.Background()
	projectKey := fmt.Sprintf("proj-reqless-%d", time.Now().UnixNano())
	seedChange(t, st, projectKey, "kan-1")
	three := 3
	d := baseDispatch("reviewer", "opus")
	d.SessionToken, d.Key, d.Request = "tok", "panel-1-primary", &three
	first, err := st.RecordDispatch(ctx, projectKey, "kan-1", d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.EndDispatch(ctx, projectKey, "kan-1", records.DispatchEnd{
		SessionToken: "tok", Key: d.Key, Request: &three, Outcome: "completed", EndedAt: d.StartedAt.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	later := baseDispatch("reviewer", "sonnet")
	later.SessionToken, later.Key, later.StartedAt = "tok", d.Key, d.StartedAt.Add(time.Hour)
	got, err := st.RecordDispatch(ctx, projectKey, "kan-1", later)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID == first.ID || got.Request != nil {
		t.Errorf("later request-less begin took row %d (request %v), want its own request-less row beside %d", got.ID, got.Request, first.ID)
	}
	rec, err := st.RunRecord(ctx, projectKey, "kan-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rec.Dispatches {
		if r.ID == first.ID && (r.EndedAt == nil || r.Model != "opus") {
			t.Errorf("request 3's row was reopened or rewritten: %+v", r)
		}
	}
}
