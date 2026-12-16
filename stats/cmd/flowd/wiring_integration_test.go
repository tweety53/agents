//go:build integration

package main

import (
	"context"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/store"
	"github.com/tweety53/agents/stats/internal/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// TestDaemonWiringOnTheRealStore drives the daemon's store-facing seam
// (harvest window source) against a real Postgres.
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
