package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/fallback"
	"github.com/tweety53/agents/stats/internal/stages"
)

// --- test git repo fixture ---

// gitRepo creates a real git repository in a fresh temp directory and
// returns its path -- required by TestProjectKeyIsIdenticalFromAWorktree's
// own instruction to use a real worktree, not a simulated path, and used
// as the -C target by every other test here so ProjectKey has something
// real to resolve. The repository is built once per test binary
// (gitRepoTemplate) and copied: two hundred tests ask for the same
// one-commit repository, and the copy spawns no git.
func gitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	gitRepoTemplate.once.Do(buildGitRepoTemplate)
	if gitRepoTemplate.err != nil {
		t.Fatal(gitRepoTemplate.err)
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(gitRepoTemplate.dir)); err != nil {
		t.Fatalf("copy the template repository: %v", err)
	}
	return dir
}

// gitRepoTemplate is the one-commit repository gitRepo copies; TestMain
// removes its directory.
var gitRepoTemplate struct {
	once sync.Once
	dir  string
	err  error
}

func buildGitRepoTemplate() {
	dir, err := os.MkdirTemp("", "flow-cli-gitrepo-")
	if err != nil {
		gitRepoTemplate.err = err
		return
	}
	gitRepoTemplate.dir = dir
	for _, args := range [][]string{{"init", "-q"}, {"commit", "--allow-empty", "-q", "-m", "initial"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			gitRepoTemplate.err = fmt.Errorf("git %v: %v\n%s", args, err, out)
			return
		}
	}
}

// shortDefaultTimeout shortens defaultTimeout to 250ms for one test, so a
// test proving a deadline outlives it, or that a WaitDelay bounded by it
// fires, does not wait the real 2s out. It writes a package var: its caller
// must not call t.Parallel -- a sequential test finishes before any parallel
// one resumes, so no other test ever reads the shortened value.
func shortDefaultTimeout(t *testing.T) {
	t.Helper()
	old := defaultTimeout
	defaultTimeout = 250 * time.Millisecond
	t.Cleanup(func() { defaultTimeout = old })
}

// testEnv is one test's environment, handed to run as its getenv: the keys
// the test sets; every other key reads the process's. A test that sets its
// variables here instead of in the process environment can run under t.Parallel
// (decision cli-per-call-env).
type testEnv map[string]string

// get is e[k] when the test set k, the process's value otherwise.
func (e testEnv) get(k string) string {
	if v, ok := e[k]; ok {
		return v
	}
	return os.Getenv(k)
}

// stateRoot is the test's FLOW_STATE_DIR.
func (e testEnv) stateRoot() string { return e["FLOW_STATE_DIR"] }

// newTestEnv is a test environment whose FLOW_STATE_DIR is a fresh temp
// directory, so the test never touches the real state tree or another
// test's. FLOW_RECORDS_ADDR and FLOW_ADDR are pinned empty (read as unset):
// a worktree's environment exports them, and get's process-environment read
// would otherwise leak that export into every test -- a test that wants one sets it.
func newTestEnv(t *testing.T) testEnv {
	t.Helper()
	return testEnv{"FLOW_STATE_DIR": t.TempDir(), "FLOW_RECORDS_ADDR": "", "FLOW_ADDR": "", "CLAUDE_CODE_SESSION_ID": "", "FLOW_CALLER_AGENT": ""}
}

func deadPortAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := "http://" + ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	return addr
}

// daemonHeaderName and daemonHeaderValue must match internal/client's own
// (unexported) constants and internal/api.DaemonHeader / DaemonHeaderValue
// exactly. See internal/api.DaemonHeader's doc comment for why this header
// exists: F1's fix for a look-alike server on the configured port
// answering with a status the CLI would otherwise trust as a genuine
// store answer.
const (
	daemonHeaderName  = "Flow-Daemon"
	daemonHeaderValue = "flowd/1"
)

// genuineDaemon wraps handler so every response it writes carries the
// header a real flowd sets on every response. Tests exercising the CLI
// against a store that genuinely answered use this; tests exercising F1's
// look-alike-server fallback deliberately do not.
func genuineDaemon(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(daemonHeaderName, daemonHeaderValue)
		handler(w, r)
	}
}

// countLines counts non-empty lines in s: a loud failure is exactly one
// line -- not zero (silently swallowed), not a stack trace's worth.
func countLines(s string) int {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return 0
	}
	return len(strings.Split(s, "\n"))
}

// --- state set: a dead flowd fails loudly ---

// TestStateSetFailsLoudlyWhenStoreUnreachable pins the one outcome an
// unreachable store has: exit 1, exactly one ⛔ line naming flowd, and
// nothing written under the state root.
// smoke: core — flow state set against a dead flowd fails loudly
func TestStateSetFailsLoudlyWhenStoreUnreachable(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "set", "-addr", deadPortAddr(t), "-timeout", "300ms", "-C", repo, "kan-16"},
		env.get, strings.NewReader(`{"state":"STARTED"}`), &stdout, &stderr)

	if code != 1 {
		t.Fatalf("exit code = %d, want 1; stderr:\n%s", code, stderr.String())
	}
	if countLines(stderr.String()) != 1 || !strings.HasPrefix(stderr.String(), "⛔ flow: flowd unreachable") {
		t.Errorf("stderr = %q, want exactly the flowd-unreachable line", stderr.String())
	}
	if entries, err := os.ReadDir(env.stateRoot()); err != nil || len(entries) != 0 {
		t.Errorf("state root holds %d entries (err %v), want nothing written", len(entries), err)
	}
}

// TestStoreUnreachableWordsTheLineByCause: a refused connection reached no
// flowd, so nothing was recorded; a 5xx (or a timeout) may follow a commit,
// so the line says the outcome is unknown and to read it back before a
// re-run rather than promising nothing landed.
func TestStoreUnreachableWordsTheLineByCause(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	for _, tc := range []struct{ name, addr, want, not string }{
		{"refused", deadPortAddr(t), "-- nothing recorded (", "outcome unknown"},
		{"5xx", srv.URL, "-- outcome unknown, read it back before re-running (", "nothing recorded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(context.Background(),
				[]string{"state", "set", "-addr", tc.addr, "-timeout", "300ms", "-C", repo, "kan-16"},
				newTestEnv(t).get, strings.NewReader(`{"state":"STARTED"}`), &stdout, &stderr)
			if code != 1 || !strings.HasPrefix(stderr.String(), "⛔ flow: flowd unreachable") ||
				!strings.Contains(stderr.String(), tc.want) || strings.Contains(stderr.String(), tc.not) {
				t.Errorf("exit %d, stderr %q; want exit 1 and the line carrying %q, not %q", code, stderr.String(), tc.want, tc.not)
			}
		})
	}
}

// TestReadVerbsPrintTheUnreachableLine: the read verbs a stage calls fail a
// dead flowd with the same one ⛔ line every write prints (core.md, An
// unreachable flowd stops the run), not a bare client error.
func TestReadVerbsPrintTheUnreachableLine(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	addr := deadPortAddr(t)
	for _, args := range [][]string{
		{"record", "findings", "-addr", addr, "-C", repo, "-change", "kan-16"},
		{"record", "next-ref", "-addr", addr, "-C", repo, "-change", "kan-16"},
		{"self-review", "findings", "-addr", addr, "-C", repo, "-change", "kan-16"},
		{"policy", "get", "-addr", addr},
		{"policy", "grants", "-addr", addr, "-change", "kan-16"},
		{"record", "dispatches", "-addr", addr, "-C", repo, "-change", "kan-16"},
		{"record", "verdicts", "-addr", addr, "-C", repo},
		{"record", "decisions", "-addr", addr, "-C", repo, "-change", "kan-16"},
		{"self-review", "bundle", "-addr", addr, "-C", repo, "-change", "kan-16"},
	} {
		t.Run(args[0]+" "+args[1], func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), args, newTestEnv(t).get, strings.NewReader(""), &stdout, &stderr)
			if code != 1 || !strings.HasPrefix(stderr.String(), "⛔ flow: flowd unreachable") || countLines(stderr.String()) != 1 {
				t.Errorf("exit %d, stderr %q; want exit 1 and exactly the flowd-unreachable line", code, stderr.String())
			}
		})
	}
}

// TestStageCompletedPrintsTheUnreachableLine: `stage completed` keeps exit 2
// for a store it cannot read -- exit 1 already means "not completed" -- but
// says so with the same flowd-unreachable line every other verb prints.
func TestStageCompletedPrintsTheUnreachableLine(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"stage", "completed", "-addr", deadPortAddr(t), "-C", gitRepo(t), "-stage", "flow.verify", "kan-16"},
		newTestEnv(t).get, strings.NewReader(""), &stdout, &stderr)
	if code != 2 || !strings.HasPrefix(stderr.String(), "⛔ flow: flowd unreachable") || countLines(stderr.String()) != 1 {
		t.Errorf("exit %d, stderr %q; want exit 2 and exactly the flowd-unreachable line", code, stderr.String())
	}
}

// TestStateListAndResolveNameThemselvesOnAStrayArgument: the shared flag
// parser names the verb it parsed for, so `state resolve x` never answers
// as `state list`.
func TestStateListAndResolveNameThemselvesOnAStrayArgument(t *testing.T) {
	t.Parallel()
	for _, verb := range []string{"list", "resolve"} {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"state", verb, "-addr", deadPortAddr(t), "x"},
			newTestEnv(t).get, strings.NewReader(""), &stdout, &stderr)
		if want := "flow: state " + verb + " takes no positional arguments\n"; code != 2 || !strings.HasPrefix(stderr.String(), want) {
			t.Errorf("state %s x: exit %d, stderr %q; want exit 2 starting %q", verb, code, stderr.String(), want)
		}
	}
}

// --- state set: F4 -- a non-object JSON body is a usage error, never storable ---

// TestStateSetRejectsNullBody reproduces F4: a bare JSON `null` satisfies
// json.Valid, previously reached withMainCheckoutPath, and panicked
// assigning into the nil map that null decodes into. The panic was
// recovered, but the literal `null` was then written as if it were a real
// record. It must instead be rejected as a usage error.
func TestStateSetRejectsNullBody(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "set", "-addr", deadPortAddr(t), "-timeout", "300ms", "-C", repo, "kan-16"},
		env.get, strings.NewReader("null"),
		&stdout, &stderr)

	if code != 2 {
		t.Fatalf("exit code = %d, want 2 (a null body is a usage error); stderr:\n%s", code, stderr.String())
	}
}

// TestStateSetRejectsNonObjectJSONBody covers the other non-object JSON
// shapes json.Valid alone would have let through: an array, a bare string,
// and a bare number.
func TestStateSetRejectsNonObjectJSONBody(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)

	for _, body := range []string{`[1,2,3]`, `"just a string"`, `42`, `true`} {
		t.Run(body, func(t *testing.T) {
			env := newTestEnv(t)
			var stdout, stderr bytes.Buffer
			code := run(context.Background(),
				[]string{"state", "set", "-addr", deadPortAddr(t), "-timeout", "300ms", "-C", repo, "kan-16"},
				env.get, strings.NewReader(body),
				&stdout, &stderr)
			if code != 2 {
				t.Fatalf("body %s: exit code = %d, want 2; stderr:\n%s", body, code, stderr.String())
			}
		})
	}
}

// --- state set: a monotonic refusal is not a fallback trigger ---

func TestMonotonicRefusalIsNotAFallback(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"store: refused: write would move state backwards"}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "set", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "kan-16"},
		env.get, strings.NewReader(`{"state":"STARTED","updatedAt":"2026-08-13T10:00:00Z"}`),
		&stdout, &stderr)

	if code == 0 {
		t.Fatalf("exit code = 0, want non-zero: a refusal is not a fallback trigger, it is the store correctly answering \"no\"")
	}
	if strings.Contains(stderr.String(), "unreachable") {
		t.Errorf("stderr reports the refusal as unreachable, which conflates the two: %s", stderr.String())
	}
}

// --- state set: F1 -- a look-alike 409 from a non-daemon server must fall back ---

// --- state set: succeeds against a real running fake store ---

// smoke: core — flow state set against a reachable store
func TestStateSetSucceedsAgainstReachableStore(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var gotBody []byte
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		var err error
		gotBody, err = readAll(r)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"state":"IN_PROGRESS"}`))
	}))
	defer srv.Close()

	body := `{"state":"IN_PROGRESS","updatedAt":"2026-08-13T10:00:00Z"}`
	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "set", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "kan-16"},
		env.get, strings.NewReader(body),
		&stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty on a clean success", stderr.String())
	}

	var got map[string]any
	if err := json.Unmarshal(gotBody, &got); err != nil {
		t.Fatalf("decode request body sent to store: %v", err)
	}
	if got["mainCheckoutPath"] == nil || got["mainCheckoutPath"] == "" {
		t.Errorf("request body did not carry mainCheckoutPath: %s", gotBody)
	}
	if got["state"] != "IN_PROGRESS" {
		t.Errorf("request body state = %v, want IN_PROGRESS", got["state"])
	}
}

// --- state set: updatedAt is stamped by the CLI, at full precision ---

// updatedAtOf decodes body as a JSON object and returns its "updatedAt"
// field, failing the test if the field is absent or is not a string. The
// three tests below all assert on that one field across a different set
// of destinations, so reading it is worth naming once.
func updatedAtOf(t *testing.T, body []byte) string {
	t.Helper()
	var got struct {
		UpdatedAt *string `json:"updatedAt"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	if got.UpdatedAt == nil {
		t.Fatalf("body carried no updatedAt: %s", body)
	}
	return *got.UpdatedAt
}

// TestStateSetStampsUpdatedAtOverBodyValue is the regression test for
// KAN-284's actual cause. The store orders a same-state write by
// "updatedAt", and every skill wrote that field truncated to the second;
// a stage mark's synthetic bootstrap wrote it from time.Now() at
// nanosecond precision. A truncated instant compares as earlier than any
// sub-second instant inside the same second, so the next write -- a fix,
// which by the pipeline's own rule does not move the state -- was refused
// as moving state backwards. The CLI now owns the field: whatever the
// body carried is overwritten before the body reaches the store.
func TestStateSetStampsUpdatedAtOverBodyValue(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var gotBody []byte
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		var err error
		gotBody, err = readAll(r)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"state":"IN_PROGRESS"}`))
	}))
	defer srv.Close()

	before := time.Now().UTC().Add(-time.Second)
	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "set", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "kan-16"},
		env.get, strings.NewReader(`{"state":"IN_PROGRESS","updatedAt":"2020-01-01T00:00:00Z"}`),
		&stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}

	stamped := updatedAtOf(t, gotBody)
	if stamped == "2020-01-01T00:00:00Z" {
		t.Fatalf("request body carried the caller's updatedAt %q -- the CLI must overwrite it", stamped)
	}
	at, err := time.Parse(time.RFC3339Nano, stamped)
	if err != nil {
		t.Fatalf("stamped updatedAt %q does not parse as RFC3339Nano: %v", stamped, err)
	}
	if at.Before(before) {
		t.Errorf("stamped updatedAt = %s, want an instant read during this run (at or after %s)", at, before)
	}
}

// TestStateSetStampIsFinerThanSecondPrecision guards the format itself:
// narrowing it back to time.RFC3339 would truncate to the second and
// reintroduce exactly the collision this change removes.
//
// It asserts on formatUpdatedAt rather than on a `state set` run because
// the property under test is the format, and the format is the only part
// of the stamp that does not depend on when the test happens to run: a
// fixed instant with a non-zero nanosecond component formats to exactly
// one string under time.RFC3339Nano and to a whole-second string under
// time.RFC3339, so the regression is caught with no reading of the wall
// clock at all.
func TestStateSetStampIsFinerThanSecondPrecision(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 8, 24, 10, 30, 45, 123456789, time.UTC)
	const want = "2026-08-24T10:30:45.123456789Z"
	if got := formatUpdatedAt(at); got != want {
		t.Errorf("formatUpdatedAt(%s) = %q, want %q -- a whole-second value means the format was narrowed to time.RFC3339", at, got, want)
	}
}

// --- state set: a recorded merge base is a sha or nothing ---

// TestStateSetAcceptsShaAndNullMergeBases pins the two values the
// `worktrees` map is allowed to carry. `null` is not a lenient case left
// to be tightened later: the change record contract defines it as *no merge
// base recorded*, which is what a worktree registered before its base is
// known carries, so a check that rejected it would refuse writes the
// pipeline makes on purpose.
func TestStateSetAcceptsShaAndNullMergeBases(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var gotBody []byte
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		var err error
		gotBody, err = readAll(r)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"state":"IN_PROGRESS"}`))
	}))
	defer srv.Close()

	const sha = "0123456789abcdef0123456789abcdef01234567"
	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "set", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "kan-16"},
		env.get, strings.NewReader(`{"state":"IN_PROGRESS","worktrees":{"/w/recorded":"`+sha+`","/w/unrecorded":null}}`),
		&stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}

	var got struct {
		Worktrees map[string]*string `json:"worktrees"`
	}
	if err := json.Unmarshal(gotBody, &got); err != nil {
		t.Fatalf("decode request body sent to store: %v", err)
	}
	if recorded := got.Worktrees["/w/recorded"]; recorded == nil || *recorded != sha {
		t.Errorf("request body = %s, want /w/recorded to carry the sha %s", gotBody, sha)
	}
	if unrecorded, ok := got.Worktrees["/w/unrecorded"]; !ok || unrecorded != nil {
		t.Errorf("request body = %s, want /w/unrecorded to carry null", gotBody)
	}
}

// TestStateSetRefusesMalformedMergeBase covers the value KAN-265 recorded
// and could not correct -- a worktree path written into the merge-base
// position -- together with the other shapes that are not a sha: a short
// sha, an uppercase sha, and an empty string. The refusal is a caller
// mistake reported at the point it was made, so it exits 2 rather than
// taking the never-block fallback an unreachable store takes, and it
// happens before the store is touched at all: the fake daemon below fails
// the test if it is called.
func TestStateSetRefusesMalformedMergeBase(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)

	for name, value := range map[string]string{
		"worktree path": "/Users/x/Projects/agents-worktrees/kan-265",
		"short sha":     "0123456",
		"uppercase sha": "0123456789ABCDEF0123456789ABCDEF01234567",
		"empty string":  "",
	} {
		t.Run(name, func(t *testing.T) {
			env := newTestEnv(t)
			srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("the store was called: a malformed merge base must be refused before the store is touched")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{}`))
			}))
			defer srv.Close()

			encoded, err := json.Marshal(value)
			if err != nil {
				t.Fatalf("encode %q: %v", value, err)
			}
			var stdout, stderr bytes.Buffer
			code := run(context.Background(),
				[]string{"state", "set", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "kan-16"},
				env.get, strings.NewReader(`{"state":"IN_PROGRESS","worktrees":{"/w/kan-16":`+string(encoded)+`}}`),
				&stdout, &stderr)

			if code != 2 {
				t.Fatalf("exit code = %d, want 2 (a caller mistake, not a store outage); stderr:\n%s", code, stderr.String())
			}
			if got := countLines(stderr.String()); got != 1 {
				t.Errorf("stderr line count = %d, want exactly 1:\n%s", got, stderr.String())
			}
			if !strings.Contains(stderr.String(), "/w/kan-16") {
				t.Errorf("stderr does not name the offending worktree path: %q", stderr.String())
			}
			// Quoted, so the empty string is legible as a rejected value
			// rather than invisible in the middle of the sentence.
			if !strings.Contains(stderr.String(), strconv.Quote(value)) {
				t.Errorf("stderr does not name the rejected value %q: %q", value, stderr.String())
			}
		})
	}
}

// TestMergeBaseRefusalNamesTheSortedFirstOffender pins which offender a
// body carrying several of them names. Go randomises map iteration, so
// without the sort in validateWorktreeMergeBases the reported path is
// whichever entry the runtime happened to visit first, and the same bad
// body produces a different message on consecutive runs -- a refusal a
// reader cannot reproduce from the message they were given.
//
// The loop is what makes the assertion decisive rather than a coin toss:
// one unsorted scan of three offenders names the sorted-first one with
// probability 1/3, so a single iteration would pass half the time with
// the sort deleted, while sixteen consecutive iterations doing so is not
// a thing that happens. The JSON below lists the paths in reverse sorted
// order for the same reason -- a decode that merely preserved input order
// would name /w/zebra and fail here.
func TestMergeBaseRefusalNamesTheSortedFirstOffender(t *testing.T) {
	t.Parallel()
	const body = `{"state":"IN_PROGRESS","worktrees":{"/w/zebra":"not-a-sha","/w/mike":"not-a-sha","/w/alpha":"not-a-sha"}}`

	for range 16 {
		err := validateWorktreeMergeBases([]byte(body))
		if err == nil {
			t.Fatalf("validateWorktreeMergeBases(%s) = nil, want a refusal", body)
		}
		if !strings.Contains(err.Error(), "/w/alpha") {
			t.Fatalf("refusal names %q, want the sorted-first offending path /w/alpha -- a body with several bad values must report the same one on every run", err)
		}
	}
}

// TestStateSetRefusalWritesNoFallback pins that the check sits before the
// project key is resolved, so a refused value never reaches the store: it
// would otherwise hide until check-finish-preflight.sh refuses at the
// finish gate.
func TestStateSetRefusalWritesNoFallback(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "set", "-addr", deadPortAddr(t), "-timeout", "300ms", "-C", repo, "kan-16"},
		env.get, strings.NewReader(`{"state":"IN_PROGRESS","worktrees":{"/w/kan-16":"/w/kan-16"}}`),
		&stdout, &stderr)

	if code != 2 {
		t.Fatalf("exit code = %d, want 2: an unreachable store does not turn a caller mistake into a fallback; stderr:\n%s", code, stderr.String())
	}
}

// --- state get: falls back and says so ---

// smoke: core — flow state get against a reachable store
func TestStateGetSucceedsAgainstReachableStore(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"state":"IN_PROGRESS"}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "get", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "kan-16"},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	if !jsonEqual(t, stdout.Bytes(), []byte(`{"state":"IN_PROGRESS"}`)) {
		t.Errorf("stdout = %s", stdout.Bytes())
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty when the store answers cleanly", stderr.String())
	}
}

// TestStateGetMarksSyntheticRecord is kan-174 task 2's "A synthetic record
// is not a state" half: a change row whose only author is a stage mark's
// own bootstrap side effect (stages.SyntheticChangeUpdatedBy) is
// surfaced as `"synthetic": true` in `state get`'s output, so a caller
// (skills/flow/SKILL.md's Reading the state) can test a field instead of
// comparing "updatedBy" strings itself.
func TestStateGetMarksSyntheticRecord(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	syntheticBody, err := json.Marshal(map[string]string{
		"state":     "STARTED",
		"updatedBy": stages.SyntheticChangeUpdatedBy,
	})
	if err != nil {
		t.Fatalf("marshal synthetic fixture: %v", err)
	}
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(syntheticBody)
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "get", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "kan-16"},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	var out struct {
		State     string `json:"state"`
		UpdatedBy string `json:"updatedBy"`
		Synthetic bool   `json:"synthetic"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		t.Fatalf("decode stdout: %v (%s)", err, stdout.Bytes())
	}
	if !out.Synthetic {
		t.Errorf("synthetic = false, want true for updatedBy %q", out.UpdatedBy)
	}
	if out.State != "STARTED" {
		t.Errorf("state = %q, want the record's own state preserved", out.State)
	}
}

// TestStateGetDoesNotMarkGenuineRecordSynthetic is the negative case
// alongside TestStateGetMarksSyntheticRecord: a record written by an
// actual pipeline command is passed through with no "synthetic" field at
// all, not merely a false one -- proving markSyntheticIfNeeded leaves an
// ordinary record untouched rather than annotating every record it sees.
func TestStateGetDoesNotMarkGenuineRecordSynthetic(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"state":"IN_PROGRESS","updatedBy":"/flow"}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "get", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "kan-16"},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		t.Fatalf("decode stdout: %v (%s)", err, stdout.Bytes())
	}
	if _, present := out["synthetic"]; present {
		t.Errorf(`stdout carries a "synthetic" field for a genuine record: %s`, stdout.Bytes())
	}
}

// --- state get: prefix resolution on an exact-name miss ---
//
// Change names are always "<key>-<slug>", never a bare Jira key, so a
// caller holding only "kan-574" misses the exact lookup by construction.
// resolvePrefixCandidate is state get's one retry: it lists the board (the
// same call `state resolve` makes) and looks for exactly one row whose name
// is the requested name or starts with "<name>-".

// stateGetPrefixServer answers the state-board GET with rowsJSON, a GET
// for one of resolvedNames with a 200 and a trivial record body (the
// dispatcher's own retry, once resolvePrefixCandidate has picked a
// name), and every other GET -- the bare name's own exact-match miss --
// with 404.
func stateGetPrefixServer(rowsJSON string, resolvedNames ...string) http.HandlerFunc {
	resolved := map[string]bool{}
	for _, n := range resolvedNames {
		resolved[n] = true
	}
	return genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/api/v1/stats/state-board") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(rowsJSON))
			return
		}
		for name := range resolved {
			if strings.HasSuffix(r.URL.Path, "/"+name) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"state":"STARTED"}`))
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	})
}

func TestStateGetResolvesUniquePrefixMatch(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	srv := httptest.NewServer(stateGetPrefixServer(`{"view":"state-board","rows":[
		{"projectKey":"proj","name":"kan-574-step-1-frontend-calendar-marks","state":"STARTED","updatedAt":"2026-09-19T20:22:00Z","updatedBy":"/flow"}
	]}`, "kan-574-step-1-frontend-calendar-marks"))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "get", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "kan-574"},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (exactly one prefix match resolves); stderr:\n%s", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty on a clean prefix resolution", stderr.String())
	}
}

func TestStateGetReportsAmbiguousPrefixMatch(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	srv := httptest.NewServer(stateGetPrefixServer(`{"view":"state-board","rows":[
		{"projectKey":"proj","name":"kan-574-step-1-frontend-calendar-marks","state":"STARTED","updatedAt":"2026-09-19T20:22:00Z","updatedBy":"/flow"},
		{"projectKey":"proj","name":"kan-574-fix-the-other-thing","state":"IN_PROGRESS","updatedAt":"2026-09-19T21:00:00Z","updatedBy":"/flow"}
	]}`))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "get", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "kan-574"},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 2 {
		t.Fatalf("exit code = %d, want 2 (ambiguous prefix must never guess); stdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want nothing printed on an ambiguous match", stdout.String())
	}
	if !strings.Contains(stderr.String(), "kan-574-step-1-frontend-calendar-marks") || !strings.Contains(stderr.String(), "kan-574-fix-the-other-thing") {
		t.Errorf("stderr does not list both candidates: %q", stderr.String())
	}
}

func TestStateGetPrefixMatchIncludesFinishedRows(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	// resolveCandidates (state resolve's own helper) drops FINISHED rows,
	// but a get-time retry must not: a caller landing here by way of a
	// bare-key miss needs to learn a FINISHED change already exists under
	// that key, not have it silently filtered out of consideration.
	srv := httptest.NewServer(stateGetPrefixServer(`{"view":"state-board","rows":[
		{"projectKey":"proj","name":"kan-574-already-shipped","state":"FINISHED","updatedAt":"2026-09-19T20:22:00Z","updatedBy":"/flow"}
	]}`, "kan-574-already-shipped"))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "get", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "kan-574"},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (a FINISHED row is still a unique match); stderr:\n%s", code, stderr.String())
	}
}

func TestStateGetNoPrefixMatchIsOrdinaryMiss(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	srv := httptest.NewServer(stateGetPrefixServer(`{"view":"state-board","rows":[
		{"projectKey":"proj","name":"kan-999-unrelated-change","state":"STARTED","updatedAt":"2026-09-19T20:22:00Z","updatedBy":"/flow"}
	]}`))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "get", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "kan-574"},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (zero prefix matches is the ordinary miss); stdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "no state recorded") {
		t.Errorf("stderr = %q, want the ordinary miss message", stderr.String())
	}
}

// --- state list ---
//
// `state list` is F1's fix: skills/flow-status/SKILL.md and
// skills/flow-contracts/core.md's Change name resolution enumerate
// through this command rather than a hand-written curl call against GET
// /api/v1/stats/state-board, so they inherit the daemon-header check, the
// ErrUnavailable classification and the request timeout the CLI's other
// state commands already have (see internal/client's own ListStateBoard
// tests for the header-mutation proof at the client layer). These tests
// cover the CLI layer on top of that.

type stateListOutputForTest struct {
	Records []struct {
		Name      string `json:"name"`
		State     string `json:"state"`
		UpdatedAt string `json:"updatedAt"`
		UpdatedBy string `json:"updatedBy"`
	} `json:"records"`
}

func decodeStateListOutput(t *testing.T, raw []byte) stateListOutputForTest {
	t.Helper()
	var out stateListOutputForTest
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode state list output: %v (%s)", err, raw)
	}
	return out
}

func TestStateListSucceedsAgainstReachableStore(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"view":"state-board","rows":[
			{"projectKey":"proj","name":"kan-1","state":"STARTED","updatedAt":"2026-08-13T10:00:00Z","updatedBy":"/flow","nextCommand":"/flow"}
		]}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "list", "-addr", srv.URL, "-timeout", "500ms", "-C", repo},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty when the store answers cleanly", stderr.String())
	}
	out := decodeStateListOutput(t, stdout.Bytes())
	if len(out.Records) != 1 || out.Records[0].Name != "kan-1" || out.Records[0].State != "STARTED" {
		t.Errorf("records = %+v", out.Records)
	}
}

// --- state resolve: the change-name candidate set ---

// stateResolveOutputForTest mirrors stateResolveOutput's JSON shape.
type stateResolveOutputForTest struct {
	Candidates []struct {
		Name  string `json:"name"`
		State string `json:"state"`
	} `json:"candidates"`
}

func decodeStateResolveOutput(t *testing.T, raw []byte) stateResolveOutputForTest {
	t.Helper()
	var out stateResolveOutputForTest
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode state resolve output: %v (%s)", err, raw)
	}
	return out
}

func candidateNames(out stateResolveOutputForTest) []string {
	names := make([]string, len(out.Candidates))
	for i, c := range out.Candidates {
		names[i] = c.Name
	}
	return names
}

func containsName(names []string, name string) bool {
	for _, n := range names {
		if n == name {
			return true
		}
	}
	return false
}

// changesDirFixture creates the worktrees <mainCheckout>-worktrees/kan-a
// and kan-b, each holding its own spectre/changes/<name>/, plus
// <mainCheckout>-worktrees/other holding no change directory and
// <mainCheckout>/spectre/changes/kan-z, which a gitignored change directory
// in the main checkout never makes a candidate.
func changesDirFixture(t *testing.T, mainCheckout string) {
	t.Helper()
	wts := mainCheckout + "-worktrees"
	for _, dir := range []string{
		filepath.Join(wts, "kan-a", "spectre", "changes", "kan-a"),
		filepath.Join(wts, "kan-b", "spectre", "changes", "kan-b"),
		filepath.Join(wts, "other"),
		filepath.Join(mainCheckout, "spectre", "changes", "kan-z"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
}

func TestStateResolveStoreDropsFinished(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"view":"state-board","rows":[
			{"projectKey":"proj","name":"kan-1","state":"IN_PROGRESS","updatedAt":"2026-08-13T10:00:00Z","updatedBy":"/flow"},
			{"projectKey":"proj","name":"kan-2","state":"FINISHED","updatedAt":"2026-08-13T10:00:00Z","updatedBy":"/flow-fast"}
		]}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "resolve", "-addr", srv.URL, "-timeout", "500ms", "-C", repo},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	out := decodeStateResolveOutput(t, stdout.Bytes())
	names := candidateNames(out)
	if !containsName(names, "kan-1") {
		t.Errorf("candidates = %v, want kan-1 present", names)
	}
	if containsName(names, "kan-2") {
		t.Errorf("candidates = %v, want kan-2 (FINISHED) dropped", names)
	}
}

// resolveFallback runs `flow state resolve` against a dead daemon, so the
// fallback path answers.
func resolveFallback(t *testing.T, repo string, env testEnv) stateResolveOutputForTest {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "resolve", "-addr", deadPortAddr(t), "-timeout", "300ms", "-C", repo},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	return decodeStateResolveOutput(t, stdout.Bytes())
}

func TestStateResolveTakesNoPositionalArguments(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "resolve", "-C", repo, "unexpected-arg"},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 2 {
		t.Fatalf("exit code = %d, want 2 (usage error)", code)
	}
}

func TestStateListTakesNoPositionalArguments(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "list", "-C", repo, "unexpected-arg"},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 2 {
		t.Fatalf("exit code = %d, want 2 (usage error)", code)
	}
}

func TestResolveDefaultAddr(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	tests := []struct {
		name string
		env  string
		set  bool
		want string
	}{
		{name: "unset leaves the built-in default", set: false, want: defaultAddr},
		{name: "set replaces the built-in default", env: "http://127.0.0.1:4174", set: true, want: "http://127.0.0.1:4174"},
		{name: "empty is treated as unset", env: "", set: true, want: defaultAddr},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.set {
				env["FLOW_ADDR"] = tt.env
			} else {
				env["FLOW_ADDR"] = ""
			}
			if got := resolveDefaultAddr(env.get); got != tt.want {
				t.Fatalf("resolveDefaultAddr() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestResolveDefaultAddrFlagBeatsEnvironment(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	env["FLOW_ADDR"] = "http://127.0.0.1:4174"

	var handled string
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		handled = r.Host
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "get", "-addr", srv.URL, "-C", repo, "some-change"},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 1 {
		t.Fatalf("exit code = %d, want 1; stderr=%s", code, stderr.String())
	}
	if handled == "" {
		t.Fatalf("explicit -addr was not used: request never reached the test server")
	}
}

// --- helpers ---

func jsonEqual(t *testing.T, a, b []byte) bool {
	t.Helper()
	var av, bv any
	if err := json.Unmarshal(a, &av); err != nil {
		t.Fatalf("decode a: %v (%s)", err, a)
	}
	if err := json.Unmarshal(b, &bv); err != nil {
		t.Fatalf("decode b: %v (%s)", err, b)
	}
	aj, _ := json.Marshal(av)
	bj, _ := json.Marshal(bv)
	return string(aj) == string(bj)
}

func readAll(r *http.Request) ([]byte, error) {
	defer func() { _ = r.Body.Close() }()
	return io.ReadAll(r.Body)
}

// --- state find: the cross-project record lookup ---

type stateFindOutputForTest struct {
	Records []struct {
		ProjectKey string          `json:"projectKey"`
		Name       string          `json:"name"`
		State      string          `json:"state"`
		Worktrees  json.RawMessage `json:"worktrees"`
		UpdatedAt  string          `json:"updatedAt"`
		UpdatedBy  string          `json:"updatedBy"`
	} `json:"records"`
}

func decodeStateFindOutput(t *testing.T, raw []byte) stateFindOutputForTest {
	t.Helper()
	var out stateFindOutputForTest
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode state find output: %v (%s)", err, raw)
	}
	return out
}

func TestStateFindPrintsRecords(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"source":"store","complete":true,"records":[
			{"projectKey":"proj-a","name":"kan-1","state":"STARTED","worktrees":{"/wt/a":"abc"},"updatedAt":"2026-09-10T10:00:00Z","updatedBy":"/flow"},
			{"projectKey":"proj-b","name":"kan-1","state":"IN_PROGRESS","updatedAt":"2026-09-10T11:00:00Z","updatedBy":"/flow"}
		]}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "find", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "kan-1"},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty when the store answers cleanly", stderr.String())
	}
	out := decodeStateFindOutput(t, stdout.Bytes())
	if len(out.Records) != 2 {
		t.Fatalf("records = %+v, want 2", out.Records)
	}
	if out.Records[0].ProjectKey != "proj-a" || out.Records[1].ProjectKey != "proj-b" {
		t.Errorf("records carry wrong projects: %+v", out.Records)
	}
	if string(out.Records[0].Worktrees) == "" {
		t.Errorf("records[0].Worktrees empty — the field the state-record resolution reads")
	}
}

func TestStateFindUnknownIsEmpty(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"source":"store","complete":true,"records":[]}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "find", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "absent"},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	out := decodeStateFindOutput(t, stdout.Bytes())
	if len(out.Records) != 0 {
		t.Fatalf("records = %+v, want empty", out.Records)
	}
}

func TestStateFindRequiresName(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "find", "-addr", deadPortAddr(t), "-timeout", "300ms", "-C", repo},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 2 {
		t.Fatalf("exit code = %d, want 2 for a missing change name", code)
	}
	if !strings.Contains(stderr.String(), "usage:") {
		t.Errorf("stderr = %q, want a usage line", stderr.String())
	}
}

func TestResolveRecordsAddr(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	tests := []struct {
		name       string
		recordsEnv string
		recordsSet bool
		runEnv     string
		runSet     bool
		want       string
	}{
		{name: "records address wins over the run address", recordsEnv: "http://127.0.0.1:4173", recordsSet: true, runEnv: "http://127.0.0.1:4299", runSet: true, want: "http://127.0.0.1:4173"},
		{name: "unset records address falls back to the run address", recordsSet: false, runEnv: "http://127.0.0.1:4299", runSet: true, want: "http://127.0.0.1:4299"},
		{name: "both unset leaves the built-in default", recordsSet: false, runSet: false, want: defaultAddr},
		{name: "empty records address is treated as unset", recordsEnv: "", recordsSet: true, runEnv: "http://127.0.0.1:4299", runSet: true, want: "http://127.0.0.1:4299"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.recordsSet {
				env["FLOW_RECORDS_ADDR"] = tt.recordsEnv
			} else {
				env["FLOW_RECORDS_ADDR"] = ""
			}
			if tt.runSet {
				env["FLOW_ADDR"] = tt.runEnv
			} else {
				env["FLOW_ADDR"] = ""
			}
			if got := resolveRecordsAddr(env.get); got != tt.want {
				t.Fatalf("resolveRecordsAddr() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNoteAddrUsageNamesTheDecidingVariable(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	t.Run("a records address is named and the run address is not", func(t *testing.T) {
		env["FLOW_RECORDS_ADDR"] = "http://127.0.0.1:4173"
		env["FLOW_ADDR"] = "http://127.0.0.1:4299"

		var stderr bytes.Buffer
		noteAddrUsage(flag.NewFlagSet("record", flag.ContinueOnError), &stderr, "http://127.0.0.1:4173", env.get)

		if !strings.Contains(stderr.String(), "flow: using FLOW_RECORDS_ADDR=http://127.0.0.1:4173") {
			t.Errorf("stderr = %q, want the records address named", stderr.String())
		}
		if strings.Contains(stderr.String(), "using FLOW_ADDR=") {
			t.Errorf("stderr = %q, want no run-address line beside the records one", stderr.String())
		}
	})

	t.Run("no records address falls back to naming the run address", func(t *testing.T) {
		env["FLOW_RECORDS_ADDR"] = ""
		env["FLOW_ADDR"] = "http://127.0.0.1:4299"

		var stderr bytes.Buffer
		noteAddrUsage(flag.NewFlagSet("record", flag.ContinueOnError), &stderr, "http://127.0.0.1:4299", env.get)

		if !strings.Contains(stderr.String(), "flow: using FLOW_ADDR=http://127.0.0.1:4299") {
			t.Errorf("stderr = %q, want the run address named", stderr.String())
		}
	})

	t.Run("a verb that resolved the run address is not named as records", func(t *testing.T) {
		env["FLOW_RECORDS_ADDR"] = "http://127.0.0.1:4173"
		env["FLOW_ADDR"] = "http://127.0.0.1:4299"

		var stderr bytes.Buffer
		noteAddrUsage(flag.NewFlagSet("hazard", flag.ContinueOnError), &stderr, "http://127.0.0.1:4299", env.get)

		if !strings.Contains(stderr.String(), "flow: using FLOW_ADDR=http://127.0.0.1:4299") {
			t.Errorf("stderr = %q, want the run address named", stderr.String())
		}
		if strings.Contains(stderr.String(), "FLOW_RECORDS_ADDR=") {
			t.Errorf("stderr = %q, want no records line for an address the records variable did not decide", stderr.String())
		}
	})

	t.Run("neither variable decided the address prints nothing", func(t *testing.T) {
		env["FLOW_RECORDS_ADDR"] = ""
		env["FLOW_ADDR"] = ""

		var stderr bytes.Buffer
		noteAddrUsage(flag.NewFlagSet("record", flag.ContinueOnError), &stderr, defaultAddr, env.get)

		if stderr.Len() != 0 {
			t.Errorf("stderr = %q, want empty", stderr.String())
		}
	})

	t.Run("an explicit -addr flag silences the note", func(t *testing.T) {
		env["FLOW_RECORDS_ADDR"] = "http://127.0.0.1:4173"

		fset := flag.NewFlagSet("record", flag.ContinueOnError)
		fset.String("addr", "", "")
		if err := fset.Set("addr", "http://127.0.0.1:9999"); err != nil {
			t.Fatalf("set addr: %v", err)
		}

		var stderr bytes.Buffer
		noteAddrUsage(fset, &stderr, "http://127.0.0.1:9999", env.get)

		if stderr.Len() != 0 {
			t.Errorf("stderr = %q, want empty", stderr.String())
		}
	})
}

// --- state dir: the one resolvable place for the state directory ---

// contractProjectKey derives the project key from the change-record contract's
// own formula -- basename of the main checkout plus the first 8 hex of its
// sha1 -- computed here from first principles, never by calling
// fallback.ProjectKey, the function under test: a derivation that drifts
// from the contract (the hash width, the basename join) fails the tests
// instead of defining its own expectation.
func contractProjectKey(t *testing.T, mainCheckout string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(mainCheckout)
	if err != nil {
		t.Fatalf("EvalSymlinks(%s): %v", mainCheckout, err)
	}
	sum := sha1.Sum([]byte(resolved))
	return filepath.Base(resolved) + "-" + hex.EncodeToString(sum[:])[:8]
}

// TestStateDirPrintsProjectDirectory: the whole point of the command --
// stdout is exactly <StateRoot>/<project-key> for the -C target, one line,
// exit 0, with no store contact anywhere on the path.
func TestStateDirPrintsProjectDirectory(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	root := env.stateRoot()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "dir", "-C", repo},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	if want := filepath.Join(root, contractProjectKey(t, repo)) + "\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
}

// TestStateDirNeverContactsTheStore: with a store address pointed at a
// dead port -- FLOW_ADDR set, nothing listening -- the command still
// answers correctly and exits 0. The store-contact-free property the usage
// text and core.md claim is exercised here, not only asserted: any
// attempt to reach the address would fail this command.
func TestStateDirNeverContactsTheStore(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	root := env.stateRoot()
	env["FLOW_ADDR"] = deadPortAddr(t)

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "dir", "-C", repo},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0 with the store down; stderr:\n%s", code, stderr.String())
	}
	if want := filepath.Join(root, contractProjectKey(t, repo)) + "\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
}

// TestStateDirResolvesWorktreeToMainCheckoutKey: run against a linked
// worktree (-C), the printed directory is still the MAIN checkout's state
// directory -- the --git-common-dir resolution core.md calls
// load-bearing, the one record a worktree and its main checkout share.
func TestStateDirResolvesWorktreeToMainCheckoutKey(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	root := env.stateRoot()

	worktreeParent := t.TempDir()
	worktreeDir := filepath.Join(worktreeParent, "wt")
	cmd := exec.Command("git", "worktree", "add", "-q", worktreeDir)
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v\n%s", err, out)
	}

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "dir", "-C", worktreeDir},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	if want := filepath.Join(root, contractProjectKey(t, repo)) + "\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want the main checkout's directory %q", stdout.String(), want)
	}
}

func TestStateDirTakesNoPositionalArguments(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "dir", "-C", repo, "unexpected-arg"},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 2 {
		t.Fatalf("exit code = %d, want 2 (usage error)", code)
	}
	if !strings.Contains(stderr.String(), "flow state dir     [-C dir]") {
		t.Errorf("stderr = %q, want state dir's own usage line on it", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
}

// TestStateDirRejectsNonRepository: a -C target ProjectKey cannot resolve
// is a resolution failure -- exactly one flow: line on stderr, nothing on
// stdout, non-zero exit, the same course runStateResolve takes. A path
// that cannot be resolved never prints a directory that only looks
// resolved.
func TestStateDirRejectsNonRepository(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	dir := t.TempDir()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "dir", "-C", dir},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code == 0 {
		t.Fatalf("exit code = 0, want non-zero for a non-repository -C target")
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if got := countLines(stderr.String()); got != 1 {
		t.Errorf("stderr line count = %d, want exactly 1:\n%s", got, stderr.String())
	}
}

// --- state add-worktree: read-merge-write of one worktrees entry ---

const (
	awSha  = "0123456789abcdef0123456789abcdef01234567"
	awPeer = "89abcdef0123456789abcdef0123456789abcdef"
)

// awStore is a genuine-daemon fake holding one change record: GET answers
// it (404 when nil), PUT captures the body it was sent.
func awStore(t *testing.T, record []byte) (*httptest.Server, *[][]byte) {
	t.Helper()
	var puts [][]byte
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			if record == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(record)
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			puts = append(puts, b)
			_, _ = w.Write(b)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &puts
}

// awRun runs `flow state add-worktree` with args after the fixed flags.
func awRun(t *testing.T, addr, repo string, env testEnv, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	full := append([]string{"state", "add-worktree", "-addr", addr, "-timeout", "500ms", "-C", repo}, args...)
	code := run(context.Background(), full, env.get, strings.NewReader(""), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// awDecode decodes a written record into its fields.
func awDecode(t *testing.T, body []byte) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return m
}

func awWorktrees(t *testing.T, m map[string]json.RawMessage) map[string]*string {
	t.Helper()
	var w map[string]*string
	if err := json.Unmarshal(m["worktrees"], &w); err != nil {
		t.Fatalf("decode worktrees %s: %v", m["worktrees"], err)
	}
	return w
}

func TestStateAddWorktreeMergesEntry(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	srv, puts := awStore(t, []byte(`{"state":"STARTED","updatedBy":"/flow","updatedAt":"2026-09-30T10:00:00Z"}`))

	code, stdout, stderr := awRun(t, srv.URL, repo, env, "kan-16", "/abs/wt", awSha)
	if code != 0 || stdout != "" || stderr != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if len(*puts) != 1 {
		t.Fatalf("PUTs = %d, want 1", len(*puts))
	}
	got := awWorktrees(t, awDecode(t, (*puts)[0]))
	if len(got) != 1 || got["/abs/wt"] == nil || *got["/abs/wt"] != awSha {
		t.Errorf("worktrees = %v, want {/abs/wt: %s}", got, awSha)
	}
}

func TestStateAddWorktreePreservesPeersAndState(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	srv, puts := awStore(t, []byte(`{"state":"IN_PROGRESS","updatedBy":"/flow","updatedAt":"2026-09-30T10:00:00Z",`+
		`"jira":"KAN-16","worktrees":{"/abs/peer":"`+awPeer+`","/abs/unbased":null,"/abs/wt":"`+awPeer+`"}}`))

	if code, _, stderr := awRun(t, srv.URL, repo, env, "kan-16", "/abs/wt", awSha); code != 0 {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	if len(*puts) != 1 {
		t.Fatalf("PUTs = %d, want 1", len(*puts))
	}
	m := awDecode(t, (*puts)[0])
	if string(m["state"]) != `"IN_PROGRESS"` || string(m["jira"]) != `"KAN-16"` || string(m["updatedBy"]) != `"/flow"` {
		t.Errorf("state/jira/updatedBy changed: %s", (*puts)[0])
	}
	w := awWorktrees(t, m)
	if len(w) != 3 || w["/abs/peer"] == nil || *w["/abs/peer"] != awPeer || w["/abs/unbased"] != nil ||
		w["/abs/wt"] == nil || *w["/abs/wt"] != awSha {
		t.Errorf("worktrees = %s", m["worktrees"])
	}
}

func TestStateAddWorktreeRefusals(t *testing.T) {
	t.Parallel()
	synthetic := []byte(`{"state":"STARTED","updatedBy":"` + stages.SyntheticChangeUpdatedBy + `"}`)
	real := []byte(`{"state":"STARTED","updatedBy":"/flow"}`)
	for _, c := range []struct {
		name   string
		record []byte
		args   []string
		code   int
		stderr string
	}{
		{"relative path", real, []string{"kan-16", "rel/wt", awSha}, 2, "flow: worktree path \"rel/wt\" is not absolute\n"},
		{"short sha", real, []string{"kan-16", "/abs/wt", "abc123"}, 2, "flow: merge base \"abc123\" is not a 40-character lowercase hex sha\n"},
		{"uppercase sha", real, []string{"kan-16", "/abs/wt", strings.ToUpper(awSha)}, 2, "flow: merge base \"" + strings.ToUpper(awSha) + "\" is not a 40-character lowercase hex sha\n"},
		{"two arguments", real, []string{"kan-16", "/abs/wt"}, 2, "flow: expected three arguments: the change name, the worktree's absolute path and its merge base\n" + stateUsage},
		{"no record", nil, []string{"kan-16", "/abs/wt", awSha}, 1, "flow: no state recorded for <key>/kan-16 -- write STARTED before adding a worktree\n"},
		{"synthetic-only record", synthetic, []string{"kan-16", "/abs/wt", awSha}, 1, "flow: only a synthetic record for <key>/kan-16 -- write STARTED before adding a worktree\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo := gitRepo(t)
			env := newTestEnv(t)
			root := env.stateRoot()
			srv, puts := awStore(t, c.record)
			projectKey, _, err := fallback.ProjectKey(repo)
			if err != nil {
				t.Fatal(err)
			}
			code, stdout, stderr := awRun(t, srv.URL, repo, env, c.args...)
			want := strings.ReplaceAll(c.stderr, "<key>", projectKey)
			if code != c.code || stdout != "" || stderr != want {
				t.Fatalf("code=%d stdout=%q\nstderr=%q\nwant  =%q", code, stdout, stderr, want)
			}
			if len(*puts) != 0 {
				t.Errorf("PUTs = %d, want none", len(*puts))
			}
			if entries, _ := os.ReadDir(root); len(entries) != 0 {
				t.Errorf("state root holds %d entries, want nothing written", len(entries))
			}
		})
	}
}

// TestStateGetAcceptsFlagsAfterTheName pins that a flag may follow the
// change name: Go's flag package stops at the first positional, so
// `flow state get <name> -C <dir>` used to exit 2 with "expected exactly one
// argument".
func TestStateGetAcceptsFlagsAfterTheName(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	diskBody := []byte(`{"state":"IN_PROGRESS","updatedAt":"2026-08-13T09:00:00Z"}`)
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(diskBody)
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "get", "kan-16", "-addr", srv.URL, "-timeout", "500ms", "-C", repo},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	if !jsonEqual(t, stdout.Bytes(), diskBody) {
		t.Errorf("stdout = %s, want the stored record %s", stdout.Bytes(), diskBody)
	}
}

// TestStateResolvesTheRecordsAddress pins flow state to the record family
// (kan-1038): a state get reads FLOW_RECORDS_ADDR, not FLOW_ADDR.
func TestStateResolvesTheRecordsAddress(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	var reached bool
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"state":"STARTED","updatedAt":"2026-10-27T09:00:00Z"}`))
	}))
	defer srv.Close()
	env["FLOW_RECORDS_ADDR"] = srv.URL
	env["FLOW_ADDR"] = deadPortAddr(t)

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"state", "get", "-timeout", "500ms", "-C", repo, "kan-16"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 0 || !reached {
		t.Fatalf("state get exit = %d, reached FLOW_RECORDS_ADDR = %v; stderr:\n%s", code, reached, stderr.String())
	}
}
