//go:build integration

package main

import (
	"context"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
	"github.com/tweety53/agents/stats/internal/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// TestDaemonWiringOnTheRealStore drives the daemon's two store-facing seams
// (startup restamp, harvest window source) against a real Postgres.
func TestDaemonWiringOnTheRealStore(t *testing.T) {
	st := storetest.NewStore(t)
	ctx := context.Background()
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	const proj = "proj-wiring"
	if err := st.PutChange(ctx, store.Change{
		ProjectKey: proj, MainCheckoutPath: "/tmp/" + proj,
		Name: "kan-1", State: store.StateStarted, UpdatedAt: now, UpdatedBy: "test",
	}); err != nil {
		t.Fatalf("PutChange: %v", err)
	}

	t.Run("startup restamps only recent stamped ends", func(t *testing.T) {
		agentEnds := map[string]time.Time{}
		for agent, age := range map[string]time.Duration{"recent": time.Hour, "old": 8 * 24 * time.Hour} {
			start := now.Add(-age - 30*time.Minute)
			row, err := st.RecordDispatch(ctx, proj, "kan-1", records.Dispatch{
				Key: "panel-0-" + agent, Role: "reviewer", Model: "opus", AgentID: agent, StartedAt: start,
			})
			if err != nil {
				t.Fatalf("RecordDispatch(%s): %v", agent, err)
			}
			if _, err := st.RetimeDispatch(ctx, proj, "kan-1", records.DispatchRetime{ID: row.ID, StartedAt: start, EndedAt: now.Add(-age + 123456*time.Microsecond), Reason: "fixture"}); err != nil {
				t.Fatalf("RetimeDispatch(%s): %v", agent, err)
			}
			agentEnds[agent] = start.Add(10 * time.Minute)
		}
		lookup := func(id string) (time.Time, bool) { at, ok := agentEnds[id]; return at, ok }
		if n := restampRecentEnds(ctx, st, now, lookup, discardLogger()); n != 1 {
			t.Errorf("restampRecentEnds moved %d rows, want 1", n)
		}
		if n, err := st.RestampStampedEnds(ctx, time.Time{}, lookup); err != nil || n != 1 {
			t.Errorf("whole-table restamp after startup = %d, %v; want 1 (the old row left alone)", n, err)
		}
	})

	t.Run("window source marks abandoned runs", func(t *testing.T) {
		start := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC)
		if err := st.PutChange(ctx, store.Change{
			ProjectKey: proj, MainCheckoutPath: "/tmp/" + proj,
			Name: "kan-2", State: store.StateInProgress, UpdatedAt: start, UpdatedBy: "test",
		}); err != nil {
			t.Fatalf("PutChange: %v", err)
		}
		session := "session-wiring"
		begin := func(stage string, at time.Time) int64 {
			t.Helper()
			run, err := st.BeginStage(ctx, store.BeginStageInput{
				ProjectKey: proj, ChangeName: "kan-2", Harness: "claude-code",
				SessionID: &session, Command: "/flow", Stage: stage, StartedAt: at,
			})
			if err != nil {
				t.Fatalf("BeginStage %s: %v", stage, err)
			}
			return run.ID
		}
		swept := begin("flow.implement", start)
		ended := begin("flow.verify", start.Add(time.Hour))
		if err := st.EndStage(ctx, ended, start.Add(time.Hour+time.Minute), "ok"); err != nil {
			t.Fatalf("EndStage: %v", err)
		}
		if _, err := st.SweepAbandoned(ctx, start.Add(2*time.Hour)); err != nil {
			t.Fatalf("SweepAbandoned: %v", err)
		}
		windows, err := storeWindowSource{st}.WindowsForSession(ctx, session)
		if err != nil {
			t.Fatalf("WindowsForSession: %v", err)
		}
		got := map[int64]bool{}
		for _, w := range windows {
			got[w.StageRunID] = w.Abandoned
		}
		if want := map[int64]bool{swept: true, ended: false}; !reflect.DeepEqual(got, want) {
			t.Errorf("Abandoned by run = %v, want %v", got, want)
		}
	})
}
