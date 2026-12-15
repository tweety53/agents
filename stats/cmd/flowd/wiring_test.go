package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/harvest"
	"github.com/tweety53/agents/stats/internal/pidfile"
	"github.com/tweety53/agents/stats/internal/store"
)

// The four TestAcquireStartup* tests below cover KAN-170 task 3 the same
// way TestNewTranscriptWatcherWiresBinderAndPricer covers task 7 of
// KAN-172: through the extracted constructor rather than through run()
// itself. run() opens a database, replays a journal and starts three
// background loops, so a test that drove it could not answer the one
// question this change is about -- what the daemon does *before* any of
// that. acquireStartup is exactly the prelude, so asserting on it asserts
// on the ordering.
//
// Each of them gives cfg a DSN that store.Open cannot even parse
// (pgxpool.ParseConfig rejects it before opening a socket). That is not
// decoration: it is what makes "a refused start touches no database"
// (the single-instance requirement) structurally true here
// rather than merely asserted in a comment. Any store call added to the
// prelude fails these tests immediately, with no database reachable and
// none required to run them.
const unparsableDSN = "kan-170: acquireStartup must never open a store"

// startupConfig returns a Config bound to a free loopback port, with the
// pidfile redirected into the test's own temporary directory. Port 0 lets
// the kernel choose the port at bind time, so concurrent tests never race
// for a fixed one; pidfile.Path is derived from that same 0, which is why
// TMPDIR has to move as well -- otherwise every test in this file would
// share /tmp/flowd-0.pid with every other run on the machine.
func startupConfig(t *testing.T) config.Config {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())
	return config.Config{Host: config.DefaultHost, Port: 0, DSN: unparsableDSN}
}

// discardLogger is what these tests hand acquireStartup: pidfile.Check
// logs every stale file it passes over through it, and none of these
// tests asserts on that log.
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestAcquireStartupOpensListenerAndPidfile(t *testing.T) {
	cfg := startupConfig(t)

	lock, ln, err := acquireStartup(cfg, discardLogger(), nil)
	if err != nil {
		t.Fatalf("acquireStartup: %v", err)
	}
	defer func() {
		_ = ln.Close()
		_ = lock.Release(discardLogger())
	}()

	if _, ok := ln.Addr().(*net.TCPAddr); !ok {
		t.Errorf("listener address is %T, want *net.TCPAddr", ln.Addr())
	}
	data, err := os.ReadFile(pidfile.Path(cfg.Port))
	if err != nil {
		t.Fatalf("read pidfile: %v", err)
	}
	wantPid := strconv.Itoa(os.Getpid())
	if got := strings.SplitN(string(data), "\n", 2)[0]; got != wantPid {
		t.Errorf("pidfile records pid %q, want this process's %q", got, wantPid)
	}
}

func TestAcquireStartupRefusesWhenAnotherDaemonHoldsThePidfile(t *testing.T) {
	cfg := startupConfig(t)

	// The holder this test writes is the test process itself: its pid is
	// alive by construction, and the injected probe reports it running the
	// very executable os.Executable names, so pidfile's
	// liveness-then-identity check finds a live holder without spawning ps.
	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve this process's executable: %v", err)
	}
	held := fmt.Sprintf("%d\n%s\n", os.Getpid(), executable)
	if err := os.WriteFile(pidfile.Path(cfg.Port), []byte(held), 0o600); err != nil {
		t.Fatalf("write the holding pidfile: %v", err)
	}

	lock, ln, err := acquireStartup(cfg, discardLogger(), func(int) (string, error) {
		return filepath.Base(executable), nil
	})

	if !errors.Is(err, pidfile.ErrAlreadyRunning) {
		t.Fatalf("acquireStartup error is %v, want one wrapping pidfile.ErrAlreadyRunning", err)
	}
	if lock != nil || ln != nil {
		t.Errorf("acquireStartup returned lock=%v listener=%v on a refusal, want both nil", lock, ln)
	}
	// The holder's file must survive untouched: overwriting it would
	// leave the running daemon's shutdown removing a file that no longer
	// describes it.
	got, err := os.ReadFile(pidfile.Path(cfg.Port))
	if err != nil {
		t.Fatalf("read the holding pidfile back: %v", err)
	}
	if string(got) != held {
		t.Errorf("the holder's pidfile now reads %q, want it unchanged at %q", got, held)
	}
}

// TestAcquireStartupWritesNoPidfileWhenListenFails pins the *ordering* of
// the prelude, not merely its cleanup. The write comes after the bind, so
// a daemon that loses the bind has written nothing and has nothing to
// release. Moving the write back ahead of the bind fails this test: the
// listen-failure path releases nothing -- it has no lock to release -- so
// a pidfile written before the bind is simply left behind.
//
// The distinction matters because the ordering, not the cleanup, is what
// protects the daemon that won the port: a bind-loser that wrote the file
// would hold a pid-matched lock, and its own Release would then delete the
// winner's pidfile and silently disarm every later start's refusal.
func TestAcquireStartupWritesNoPidfileWhenListenFails(t *testing.T) {
	cfg := startupConfig(t)

	// Occupy a port, then ask acquireStartup for that same one. The bind
	// is the middle step of the prelude, so this exercises the path where
	// the pidfile check has passed and the listener then fails.
	occupied, err := net.Listen("tcp", net.JoinHostPort(config.DefaultHost, "0"))
	if err != nil {
		t.Fatalf("occupy a port: %v", err)
	}
	defer func() { _ = occupied.Close() }()
	cfg.Port = occupied.Addr().(*net.TCPAddr).Port

	lock, ln, err := acquireStartup(cfg, discardLogger(), nil)

	if err == nil {
		t.Fatalf("acquireStartup succeeded on an occupied port; want a bind failure")
	}
	if lock != nil || ln != nil {
		t.Errorf("acquireStartup returned lock=%v listener=%v on a failed bind, want both nil", lock, ln)
	}
	if _, err := os.Stat(pidfile.Path(cfg.Port)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("pidfile %s exists after a failed bind (stat error %v); the write must come after the bind, so a bind-loser writes nothing at all",
			pidfile.Path(cfg.Port), err)
	}
}

func TestAcquireStartupRefusesNonLoopbackHostBeforeListening(t *testing.T) {
	cfg := startupConfig(t)
	cfg.Host = "10.0.0.1"

	lock, ln, err := acquireStartup(cfg, discardLogger(), nil)

	// The assertion is on the *identity* of the error, not merely that
	// one occurred: binding 10.0.0.1 would fail on most hosts anyway, so
	// only ErrNonLoopbackHost distinguishes "refused by the loopback rule"
	// from "the kernel happened to reject the address".
	if !errors.Is(err, config.ErrNonLoopbackHost) {
		t.Fatalf("acquireStartup error is %v, want one wrapping config.ErrNonLoopbackHost", err)
	}
	if lock != nil || ln != nil {
		t.Errorf("acquireStartup returned lock=%v listener=%v for a non-loopback host, want both nil", lock, ln)
	}
	if _, err := os.Stat(pidfile.Path(cfg.Port)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("pidfile %s was written before the loopback check refused the config (stat error %v)",
			pidfile.Path(cfg.Port), err)
	}
}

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

type restamperFake struct {
	since time.Time
	n     int
	err   error
}

func (f *restamperFake) RestampStampedEnds(_ context.Context, since time.Time, _ func(string) (time.Time, bool)) (int, error) {
	f.since = since
	return f.n, f.err
}

// TestRestampRecentEndsLooksBackOneWindow pins the startup restamp's lookback
// and that a store error is logged, never fatal.
func TestRestampRecentEndsLooksBackOneWindow(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	for name, f := range map[string]*restamperFake{
		"moved": {n: 1},
		"error": {err: errors.New("db down")},
	} {
		if got := restampRecentEnds(context.Background(), f, now, nil, discardLogger()); got != f.n {
			t.Errorf("%s: restampRecentEnds = %d, want %d", name, got, f.n)
		}
		if want := now.Add(-startupRestampWindow); !f.since.Equal(want) {
			t.Errorf("%s: since = %v, want %v", name, f.since, want)
		}
	}
}

type windowStoreFake struct {
	runs     []store.StageRun
	finished map[int64]time.Time
	err      error
}

func (f windowStoreFake) QueryStageRuns(context.Context, store.Query) ([]store.StageRun, int, error) {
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
