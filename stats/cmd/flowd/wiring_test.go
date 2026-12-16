package main

import (
	"context"
	"errors"
	"reflect"
	"runtime/debug"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/harvest"
	"github.com/tweety53/agents/stats/internal/store"
)

// TestDaemonWiresTheRealStore replaces TestNewTranscriptWatcherWiresBinderAndPricer
// (deleted in KAN-173 task 2, which removed the Has* accessors it asserted
// on). It closes the gap task 2's compile-time guarantee cannot cover:
// harvest.NewWatcher now panics if deps is nil, but nothing stops
// newTranscriptWatcher from passing a non-nil, wrong deps -- and
// harvest.NoDeps{} is the wrong value that most resembles a right one, since
// a daemon wired with it compiles, runs, harvests every transcript, and
// prices nothing, binds nothing and charges no dispatch, silently and green.
//
// Observed: temporarily editing newTranscriptWatcher to
// `return harvest.NewWatcher(root, st, attributor, harvest.NoDeps{}, logger)`
// made this test fail with:
//
//	wiring_test.go:209: the daemon wired harvest.NoDeps: nothing is priced, no session token is bound, no dispatch is charged
//
// Reverting that edit (back to passing st as deps) made it pass. Both runs
// used `go test ./cmd/flowd/ -race -count=1 -run TestDaemonWiresTheRealStore -v`.
func TestDaemonWiresTheRealStore(t *testing.T) {
	var st *store.Store // never dereferenced: newTranscriptWatcher only stores it behind Deps and HarvestSink.
	w := newTranscriptWatcher(t.TempDir(), st, harvest.NewAttributor(nil), nil)

	f := reflect.ValueOf(w).Elem().FieldByName("deps")
	if !f.IsValid() {
		t.Fatal("harvest.Watcher has no deps field: this test no longer checks anything")
	}
	if f.IsNil() {
		t.Fatal("the daemon's watcher has a nil deps")
	}
	if f.Elem().Type() == reflect.TypeOf(harvest.NoDeps{}) {
		t.Error("the daemon wired harvest.NoDeps: nothing is priced, no session token is bound, no dispatch is charged")
	}
}

// TestCommitBaseFromRemote maps an origin remote to the base a fixed
// self-review finding's commit link is built on: both GitHub remote forms
// map to the https commit base, anything else -- another host, no remote
// to "", which renders the ref as plain text.
func TestCommitBaseFromRemote(t *testing.T) {
	cases := map[string]string{
		"git@github.com:o/r.git":        "https://github.com/o/r/commit",
		"https://github.com/o/r.git":    "https://github.com/o/r/commit",
		"https://github.com/o/r":        "https://github.com/o/r/commit",
		"ssh://git@github.com/o/r.git":  "https://github.com/o/r/commit",
		"https://github.com/o/r/":       "https://github.com/o/r/commit",
		"git@gitlab.com:o/r.git":        "",
		"https://bitbucket.org/o/r.git": "",
		"":                              "",
	}
	for remote, want := range cases {
		if got := commitBaseFromRemote(remote); got != want {
			t.Errorf("commitBaseFromRemote(%q) = %q, want %q", remote, got, want)
		}
	}
}

// TestIsDevWorkspaceDBOnlyForTheFlowDatabase pins KAN-913: a workspace
// daemon's own flow_<id> database never ingests the shared runs files,
// while the dev workspace's flow database still does.
func TestIsDevWorkspaceDBOnlyForTheFlowDatabase(t *testing.T) {
	cases := map[string]bool{
		config.DefaultDSN: true,
		"postgres://flow:flow@localhost:5433/flow_kan_9_x?sslmode=disable":   false,
		"postgres://flow:flow@localhost:5433/flow_ui_uitest?sslmode=disable": false,
		"postgres://flow:flow@localhost:5433/flowd?sslmode=disable":          false,
		"host=localhost port=5433 dbname=flow user=flow":                     false,
	}
	for dsn, want := range cases {
		if got := isDevWorkspaceDB(dsn); got != want {
			t.Errorf("isDevWorkspaceDB(%q) = %v, want %v", dsn, got, want)
		}
	}
}

// TestSeedsWorkspaceProjectOnlyIntoAWorkspaceDatabase pins KAN-914: a
// workspace daemon's own flow_<id> database seeds its project row at
// startup, while the dev workspace's flow database and a UI-test
// flow_<id>_uitest database never do.
func TestSeedsWorkspaceProjectOnlyIntoAWorkspaceDatabase(t *testing.T) {
	cases := map[string]bool{
		config.DefaultDSN: false,
		"postgres://flow:flow@localhost:5433/flow_kan_9_x?sslmode=disable":   true,
		"postgres://flow:flow@localhost:5433/flow_ui_uitest?sslmode=disable": false,
		"postgres://flow:flow@localhost:5433/flowd?sslmode=disable":          false,
		"host=localhost port=5433 dbname=flow_kan_9_x user=flow":             false,
	}
	for dsn, want := range cases {
		if got := seedsWorkspaceProject(dsn); got != want {
			t.Errorf("seedsWorkspaceProject(%q) = %v, want %v", dsn, got, want)
		}
	}
}

func TestFormatBuild(t *testing.T) {
	for _, c := range []struct {
		name     string
		settings []debug.BuildSetting
		want     string
	}{
		{"clean", []debug.BuildSetting{{Key: "vcs.revision", Value: "02a3d012e12a9b66dc9296d1fbafb249d98ac98e"}, {Key: "vcs.time", Value: "2026-10-18T20:46:11Z"}, {Key: "vcs.modified", Value: "false"}}, "build 02a3d012e12a (2026-10-18T20:46:11Z)"},
		{"modified", []debug.BuildSetting{{Key: "vcs.revision", Value: "02a3d012e12a9b66dc9296d1fbafb249d98ac98e"}, {Key: "vcs.time", Value: "2026-10-18T20:46:11Z"}, {Key: "vcs.modified", Value: "true"}}, "build 02a3d012e12a (2026-10-18T20:46:11Z, modified)"},
		{"no stamp", []debug.BuildSetting{{Key: "-compiler", Value: "gc"}}, ""},
	} {
		if got := formatBuild(c.settings); got != c.want {
			t.Errorf("%s: formatBuild = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestSweepEnabled pins the switch the UI-test stack turns the sweeper off
// with, and that stats/Makefile's ui-test-up sets it: the fixture's open runs
// are dated in the past and would otherwise be closed as abandoned.
func TestSweepEnabled(t *testing.T) {
	if !sweepEnabled(func(string) string { return "" }) {
		t.Error("sweepEnabled with FLOW_SWEEP_OFF unset = false, want true")
	}
	if sweepEnabled(func(k string) string { return map[string]string{"FLOW_SWEEP_OFF": "1"}[k] }) {
		t.Error("sweepEnabled with FLOW_SWEEP_OFF=1 = true, want false")
	}
}

type windowStoreFake struct {
	runs     []store.StageRun
	finished map[int64]time.Time
	err      error
}

func (f windowStoreFake) QueryStageRuns(context.Context, store.StageRunFilter) ([]store.StageRun, int, error) {
	return f.runs, len(f.runs), f.err
}

func (f windowStoreFake) FinishedAtByChange(context.Context, []int64) (map[int64]time.Time, error) {
	return f.finished, f.err
}

// TestStoreWindowSourceMarksAbandonedRuns pins the window source's half of
// the back-fill's abandoned-run skip: a run the sweep closed carries
// Abandoned, one ended by its own mark does not, and a finished change
// carries its finish instant.
func TestStoreWindowSourceMarksAbandonedRuns(t *testing.T) {
	abandoned, ok := "abandoned", "ok"
	finishedAt := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	src := storeWindowSource{windowStoreFake{
		runs: []store.StageRun{
			{ID: 1, ChangeID: 7, Outcome: &abandoned},
			{ID: 2, Outcome: &ok},
			{ID: 3},
		},
		finished: map[int64]time.Time{7: finishedAt},
	}}

	windows, err := src.WindowsForSession(context.Background(), "s")
	if err != nil {
		t.Fatalf("WindowsForSession: %v", err)
	}
	got := map[int64]bool{}
	for _, w := range windows {
		got[w.StageRunID] = w.Abandoned
	}
	if want := map[int64]bool{1: true, 2: false, 3: false}; !reflect.DeepEqual(got, want) {
		t.Errorf("Abandoned by run = %v, want %v", got, want)
	}
	if w := windows[0]; w.ChangeFinishedAt == nil || !w.ChangeFinishedAt.Equal(finishedAt) {
		t.Errorf("ChangeFinishedAt = %v, want %v", w.ChangeFinishedAt, finishedAt)
	}

	if _, err := (storeWindowSource{windowStoreFake{err: errors.New("db down")}}).WindowsForSession(context.Background(), "s"); err == nil {
		t.Error("WindowsForSession swallowed a store error")
	}
}
