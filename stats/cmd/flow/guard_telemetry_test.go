package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

func TestOutcomeForUsesTheGuardsOwnCannotAnswerCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		code int
		want string
	}{
		{"check-references", 0, "clear"},
		{"check-references", 1, "fired"},
		{"check-references", 2, "cannot-answer"},
	} {
		if got := outcomeFor(tc.name, tc.code); got != tc.want {
			t.Errorf("outcomeFor(%q, %d) = %q, want %q", tc.name, tc.code, got, tc.want)
		}
	}
}

func guardCheckout(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil { // the .git entry is all the checkout test stats
		t.Fatal(err)
	}
	return dir
}

// stateEnv is a getenv over m plus FLOW_STATE_DIR, a fresh state root, and
// the guard-runs file under it.
func stateEnv(t *testing.T, m map[string]string) (func(string) string, string) {
	t.Helper()
	root := t.TempDir()
	return func(k string) string {
		if k == "FLOW_STATE_DIR" {
			return root
		}
		return m[k]
	}, filepath.Join(root, "guard-runs.jsonl")
}

// runLines is path's JSON lines, raw.
func runLines(t *testing.T, path string) [][]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Split(bytes.TrimSuffix(b, []byte("\n")), []byte("\n"))
}

// lastRun decodes path's last line.
func lastRun(t *testing.T, path string) guardRun {
	t.Helper()
	ls := runLines(t, path)
	if len(ls) == 0 {
		t.Fatalf("%s holds no run", path)
	}
	var r guardRun
	if err := json.Unmarshal(ls[len(ls)-1], &r); err != nil {
		t.Fatalf("decode %s: %v", ls[len(ls)-1], err)
	}
	return r
}

func TestRecordRunAppendsTheRun(t *testing.T) {
	t.Parallel()
	dir := guardCheckout(t)
	getenv, path := stateEnv(t, nil)
	recordRun(getenv, dir, "check-references", 1, nil, nil, "kan-1", 1500*time.Millisecond)
	recordRun(getenv, dir, "check-references", 0, nil, nil, "", time.Millisecond)
	if n := len(runLines(t, path)); n != 2 {
		t.Fatalf("%d lines, want one per run", n)
	}
	var got guardRun
	if err := json.Unmarshal(runLines(t, path)[0], &got); err != nil {
		t.Fatal(err)
	}
	if got.Guard != "check-references" || got.ExitCode != 1 || got.Outcome != "fired" || got.DurationMS != 1500 || got.Change != "kan-1" || got.Worktree != dir || got.RecordedAt.IsZero() {
		t.Errorf("line = %+v", got)
	}
}

func TestRecordRunHonoursTheOptOut(t *testing.T) {
	t.Parallel()
	getenv, path := stateEnv(t, map[string]string{"FLOW_GUARD_TELEMETRY": "off"})
	recordRun(getenv, guardCheckout(t), "check-references", 0, nil, nil, "", time.Millisecond)
	if ls := runLines(t, path); ls != nil {
		t.Fatalf("FLOW_GUARD_TELEMETRY=off still appended %q", ls)
	}
}

// TestRecordRunNeverFailsTheGuard: a state root that cannot be written to
// loses the line, never the guard's answer.
func TestRecordRunNeverFailsTheGuard(t *testing.T) {
	t.Parallel()
	const name = "check-references"
	getenv := func(k string) string {
		if k == "FLOW_STATE_DIR" {
			return filepath.Join(t.TempDir(), "missing", "root")
		}
		return ""
	}
	recordRun(getenv, guardCheckout(t), name, 3, []string{"r"}, nil, "", time.Millisecond)
}

// TestRunAndRecordSpawnsNothingOnExit: recording a run starts no git and
// makes no HTTP request, and the guard's exit code and stdout pass through
// unchanged. Not parallel: it swaps a registry entry and PATH.
func TestRunAndRecordSpawnsNothingOnExit(t *testing.T) {
	dir := guardCheckout(t)
	bin := t.TempDir()
	spawned := filepath.Join(t.TempDir(), "spawned")
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho git >> '"+spawned+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	var hits atomic.Int32
	origTransport := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		hits.Add(1)
		return nil, errors.New("no network in this test")
	})
	defer func() { http.DefaultTransport = origTransport }()
	const addr = "http://127.0.0.1:1"
	const name = "check-references"
	orig := registry[name]
	registry[name] = func(_ []string, _ core.Env, stdout, _ io.Writer) int {
		fmt.Fprintln(stdout, "VIOLATION: x")
		return 1
	}
	defer func() { registry[name] = orig }()
	getenv, path := stateEnv(t, map[string]string{"FLOW_RECORDS_ADDR": addr, "FLOW_ADDR": addr})
	var stdout bytes.Buffer
	code := runAndRecord([]string{name}, &stdout, io.Discard, getenv, func() string { return dir })
	if _, err := os.Stat(spawned); err == nil {
		t.Error("recording the run spawned git")
	}
	if hits.Load() != 0 {
		t.Errorf("recording the run made %d HTTP requests", hits.Load())
	}
	if code != 1 || stdout.String() != "VIOLATION: x\n" {
		t.Errorf("exit %d stdout %q, want the guard's own", code, stdout.String())
	}
	if got := lastRun(t, path); got.Guard != name || got.Worktree != dir || got.Outcome != "fired" {
		t.Errorf("line = %+v", got)
	}
}

// roundTripFunc is an http.RoundTripper over a func.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDispatchedOnlyNamesRegisteredGuards(t *testing.T) {
	t.Parallel()
	if _, ok := dispatched(nil); ok {
		t.Error("no args dispatched")
	}
	if _, ok := dispatched([]string{"hook", "dispatch-tracker"}); ok {
		t.Error("a hook run dispatched")
	}
	if _, ok := dispatched([]string{"no-such-guard"}); ok {
		t.Error("an unknown guard dispatched")
	}
	if name, ok := dispatched([]string{"plan-check", "x"}); !ok || name != "plan-check" {
		t.Errorf("dispatched = %q, %v", name, ok)
	}
}

// TestRunAndRecordRecordsTheReasons pins clear-run-drops-reasons: a fired run
// records its distinct reason ids in first-seen order, a clear run none.
// Not parallel: it swaps a registry entry.
func TestRunAndRecordRecordsTheReasons(t *testing.T) {
	dir := guardCheckout(t)
	const name = "check-references"
	orig := registry[name]
	defer func() { registry[name] = orig }()
	getenv, path := stateEnv(t, nil)

	registry[name] = func(_ []string, e core.Env, _, _ io.Writer) int {
		core.Reason(e, "F6")
		core.Reason(e, "F2")
		core.Reason(e, "F6")
		return 1
	}
	runAndRecord([]string{name}, io.Discard, io.Discard, getenv, func() string { return dir })
	if fired := lastRun(t, path); fired.Outcome != "fired" || !slices.Equal(fired.Reasons, []string{"F6", "F2"}) {
		t.Errorf("fired run recorded %+v; want outcome fired, reasons [F6 F2]", fired)
	}

	registry[name] = func(_ []string, e core.Env, _, _ io.Writer) int {
		core.Reason(e, "x")
		return 0
	}
	runAndRecord([]string{name}, io.Discard, io.Discard, getenv, func() string { return dir })
	ls := runLines(t, path)
	body := ls[len(ls)-1]
	var clear map[string]any
	if err := json.Unmarshal(body, &clear); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	if _, ok := clear["reasons"]; ok {
		t.Errorf("clear run recorded %s; want no reasons key", body)
	}
}

// TestGuardWorktreePrefersAWorktreeArgument pins guard-run-worktree-arg: the
// first argument that is an existing directory under a `-worktrees/<change>`
// path is the run's worktree, else the cwd.
func TestGuardWorktreePrefersAWorktreeArgument(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	wt := filepath.Join(tmp, "gymie-worktrees", "kan-1-x")
	sub := filepath.Join(wt, "sub")
	other := filepath.Join(tmp, "gymie-worktrees", "kan-3-z")
	plain := filepath.Join(tmp, "plain")
	for _, d := range []string{sub, other, plain} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	missing := filepath.Join(tmp, "gymie-worktrees", "kan-2-y")
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"worktree argument", []string{"run-verify-list", wt, "test"}, wt},
		{"a subdirectory counts", []string{"run-verify-list", sub}, sub},
		{"plain directory", []string{"recapture", plain}, "/repo"},
		{"missing worktree skipped", []string{"recapture", missing, other}, other},
		{"first match wins", []string{"recapture", wt, other}, wt},
		{"guard name never counts", []string{wt}, "/repo"},
	} {
		if got := guardWorktree(tc.args, "/repo"); got != tc.want {
			t.Errorf("%s: guardWorktree = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestRunAndRecordRecordsTheTargetWorktree: a guard driven from the main
// checkout at a change's worktree is recorded against that worktree. Not
// parallel: it swaps a registry entry.
func TestRunAndRecordRecordsTheTargetWorktree(t *testing.T) {
	main := guardCheckout(t)
	wt := filepath.Join(t.TempDir(), "gymie-worktrees", "kan-1-x")
	if err := os.MkdirAll(filepath.Join(wt, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	const name = "check-references"
	orig := registry[name]
	registry[name] = func(_ []string, _ core.Env, _, _ io.Writer) int { return 0 }
	defer func() { registry[name] = orig }()
	getenv, path := stateEnv(t, nil)
	runAndRecord([]string{name, wt}, io.Discard, io.Discard, getenv, func() string { return main })
	if got := lastRun(t, path); got.Worktree != wt {
		t.Errorf("recorded worktree %q, want the argument %q", got.Worktree, wt)
	}
}

// TestRunAndRecordFallsBackToTheCwd: a `-worktrees/<x>` argument that is no
// git checkout records the run under the cwd rather than dropping it. Not
// parallel: it swaps a registry entry.
func TestRunAndRecordFallsBackToTheCwd(t *testing.T) {
	main := guardCheckout(t)
	stale := filepath.Join(t.TempDir(), "gymie-worktrees", "kan-1-x")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	const name = "check-references"
	orig := registry[name]
	registry[name] = func(_ []string, _ core.Env, _, _ io.Writer) int { return 0 }
	defer func() { registry[name] = orig }()
	getenv, path := stateEnv(t, nil)
	runAndRecord([]string{name, stale}, io.Discard, io.Discard, getenv, func() string { return main })
	if got := lastRun(t, path); got.Worktree != main {
		t.Errorf("recorded worktree %q, want the cwd %q", got.Worktree, main)
	}
}

// TestRecordRunRecordsTheHeadlessCall: a run that made a headless model call
// records it with the run.
func TestRecordRunRecordsTheHeadlessCall(t *testing.T) {
	t.Parallel()
	getenv, path := stateEnv(t, nil)
	usd := 0.05
	h := &core.Headless{Role: "decider", Model: "opus", Effort: "low", CostUSD: &usd, DurationMS: 4200}
	recordRun(getenv, guardCheckout(t), "plan-check", 0, nil, h, "", time.Second)
	if got := lastRun(t, path); got.Headless == nil || *got.Headless.CostUSD != usd || got.Headless.Role != "decider" || got.Headless.DurationMS != 4200 {
		t.Errorf("headless = %+v, want the decider call", got.Headless)
	}
}

// TestNestedGuardRecordsItsOwnRun: a guard a driver runs in process through
// core.Nested writes its own guard_runs row with its own reasons, and none of
// them reach the driver's collector. Not parallel: it adds a registry entry.
func TestNestedGuardRecordsItsOwnRun(t *testing.T) {
	const probe = "test-nested-probe"
	registry[probe] = func(_ []string, env core.Env, stdout, _ io.Writer) int {
		fmt.Fprintln(stdout, "PROBE: refused")
		core.Reason(env, "probe-refused")
		return 1
	}
	t.Cleanup(func() { delete(registry, probe) })
	dir := guardCheckout(t)
	getenv, path := stateEnv(t, nil)
	driver := &core.Reasons{}
	env := core.Env{Getenv: getenv, Dir: dir, Reasons: driver, Nest: nester(getenv)}
	if code := core.Nested(probe, []string{dir}, env, io.Discard, io.Discard); code != 1 {
		t.Fatalf("exit %d, want the probe's 1", code)
	}
	if ids := driver.IDs(); len(ids) != 0 {
		t.Errorf("the driver recorded %v", ids)
	}
	r := lastRun(t, path)
	if r.Guard != probe || r.ExitCode != 1 || r.Worktree != dir || !slices.Equal(r.Reasons, []string{"probe-refused"}) {
		t.Errorf("row = %+v, want the probe's own run", r)
	}
}
