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
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/stages"
)

// --- test git repo fixture ---

// gitRepo is a fresh temp directory registered as a fake repository's
// main checkout on branch main (fakeGit answers its git; no git runs),
// returned as t.TempDir gave it. repoOf(t, dir) reaches the repository to
// link worktrees, switch branches or can answers.
func gitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	newFakeRepo(t, dir, "main")
	return dir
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
	return testEnv{
		"FLOW_STATE_DIR":              t.TempDir(),
		"FLOW_RECORDS_ADDR":           "",
		"FLOW_ADDR":                   "",
		"CLAUDE_CODE_SESSION_ID":      "",
		"CLAUDECODE":                  "",
		"ANTIGRAVITY_CONVERSATION_ID": "",
		"ANTIGRAVITY_AGENT":           "",
		"FLOW_CALLER_AGENT":           "",
	}
}

// deadPortAddr is a flowd address nothing serves: routedDeps refuses it the
// way a dead port refuses a dial.
func deadPortAddr(t *testing.T) string {
	t.Helper()
	return "http://flowd-dead.invalid"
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

// --- an unreachable flowd fails loudly ---

// TestStoreUnreachableWordsTheLineByCause: a dead flowd fails a state write
// with exit 1, exactly one ⛔ line naming flowd, and nothing written under the
// state root. A refused connection reached no flowd, so nothing was recorded;
// a 5xx (or a timeout) may follow a commit, so the line says the outcome is
// unknown and to read it back before a re-run.
func TestStoreUnreachableWordsTheLineByCause(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	srv, _ := wireDaemon(http.StatusInternalServerError, "")
	for _, tc := range []struct{ name, addr, want, not string }{
		{"refused", deadPortAddr(t), "-- nothing recorded (", "outcome unknown"},
		{"5xx", srv.URL, "-- outcome unknown, read it back before re-running (", "nothing recorded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t)
			code, _, stderr := flowRunStdin(env, `{"state":"STARTED"}`, "state", "set", "-addr", tc.addr, "-timeout", "300ms", "-C", repo, "kan-16")
			if code != 1 || countLines(stderr) != 1 || !strings.HasPrefix(stderr, "⛔ flow: flowd unreachable") ||
				!strings.Contains(stderr, tc.want) || strings.Contains(stderr, tc.not) {
				t.Errorf("exit %d, stderr %q; want exit 1 and one line carrying %q, not %q", code, stderr, tc.want, tc.not)
			}
			if entries, err := os.ReadDir(env.stateRoot()); err != nil || len(entries) != 0 {
				t.Errorf("state root holds %d entries (err %v), want nothing written", len(entries), err)
			}
		})
	}
}

// TestReadVerbsPrintTheUnreachableLine: the read verbs a stage calls fail a
// dead flowd with the same one ⛔ line every write prints (core.md, An
// unreachable flowd stops the run), not a bare client error. `stage completed`
// keeps exit 2 -- exit 1 already means "not completed".
func TestReadVerbsPrintTheUnreachableLine(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	addr := deadPortAddr(t)
	for _, c := range []struct {
		args []string
		code int
	}{
		{[]string{"record", "findings", "-addr", addr, "-C", repo, "-change", "kan-16"}, 1},
		{[]string{"self-review", "findings", "-addr", addr, "-C", repo, "-change", "kan-16"}, 1},
		{[]string{"policy", "get", "-addr", addr}, 1},
		{[]string{"record", "dispatches", "-addr", addr, "-C", repo, "-change", "kan-16"}, 1},
		{[]string{"record", "decisions", "-addr", addr, "-C", repo, "-change", "kan-16"}, 1},
		{[]string{"self-review", "bundle", "-addr", addr, "-C", repo, "-change", "kan-16"}, 1},
		{[]string{"stage", "completed", "-addr", addr, "-C", repo, "-stage", "flow.verify", "kan-16"}, 2},
	} {
		t.Run(c.args[0]+" "+c.args[1], func(t *testing.T) {
			code, _, stderr := flowRun(newTestEnv(t), c.args...)
			if code != c.code || !strings.HasPrefix(stderr, "⛔ flow: flowd unreachable") || countLines(stderr) != 1 {
				t.Errorf("exit %d, stderr %q; want exit %d and exactly the flowd-unreachable line", code, stderr, c.code)
			}
		})
	}
}

// TestStateListNamesItselfOnAStrayArgument: the shared flag parser names the
// verb it parsed for.
func TestStateListNamesItselfOnAStrayArgument(t *testing.T) {
	t.Parallel()
	code, _, stderr := flowRun(newTestEnv(t), "state", "list", "-addr", deadPortAddr(t), "x")
	if want := "flow: state list takes no positional arguments\n"; code != 2 || !strings.HasPrefix(stderr, want) {
		t.Errorf("exit %d, stderr %q; want exit 2 starting %q", code, stderr, want)
	}
}

// --- state set ---

// TestStateSetRefusesWhatIsNotARecord pins the caller mistakes `state set`
// refuses (exit 2) before the store is contacted -- so an unreachable store
// never turns one into a fallback write: a body that is not a JSON object
// (a bare `null` once panicked assigning into the nil map it decodes into,
// and the literal was then written as a real record), and a worktrees entry
// whose merge base is not a lowercase 40-hex sha (a worktree path once landed
// in the merge-base position). A refusal names the offending path and value.
func TestStateSetRefusesWhatIsNotARecord(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	srv, reqs := wireDaemon(http.StatusOK, `{}`)
	for name, body := range map[string]string{
		"null":          `null`,
		"array":         `[1,2,3]`,
		"string":        `"just a string"`,
		"number":        `42`,
		"bool":          `true`,
		"worktree path": `{"state":"IN_PROGRESS","worktrees":{"/w/kan-16":"/Users/x/Projects/agents-worktrees/kan-265"}}`,
		"short sha":     `{"state":"IN_PROGRESS","worktrees":{"/w/kan-16":"0123456"}}`,
		"uppercase sha": `{"state":"IN_PROGRESS","worktrees":{"/w/kan-16":"0123456789ABCDEF0123456789ABCDEF01234567"}}`,
		"empty string":  `{"state":"IN_PROGRESS","worktrees":{"/w/kan-16":""}}`,
	} {
		t.Run(name, func(t *testing.T) {
			code, _, stderr := flowRunStdin(newTestEnv(t), body, "state", "set", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "kan-16")
			if code != 2 || len(*reqs) != 0 {
				t.Fatalf("exit %d, %d store calls, want 2 and none; stderr:\n%s", code, len(*reqs), stderr)
			}
			if strings.Contains(body, "worktrees") && (countLines(stderr) != 1 || !strings.Contains(stderr, "/w/kan-16")) {
				t.Errorf("stderr %q, want one line naming /w/kan-16", stderr)
			}
		})
	}
}

// TestMergeBaseRefusalNamesTheSortedFirstOffender pins which offender a body
// carrying several names: Go randomises map iteration, so without the sort in
// validateWorktreeMergeBases the reported path is whichever entry the runtime
// visited first and the same bad body gives a different message each run. The
// paths are listed in reverse sorted order, and the loop makes the assertion
// decisive rather than a coin toss.
func TestMergeBaseRefusalNamesTheSortedFirstOffender(t *testing.T) {
	t.Parallel()
	const body = `{"state":"IN_PROGRESS","worktrees":{"/w/zebra":"not-a-sha","/w/mike":"not-a-sha","/w/alpha":"not-a-sha"}}`
	for range 16 {
		if err := validateWorktreeMergeBases([]byte(body)); err == nil || !strings.Contains(err.Error(), "/w/alpha") {
			t.Fatalf("validateWorktreeMergeBases = %v, want a refusal naming the sorted-first path /w/alpha", err)
		}
	}
}

// TestStateSetSendsTheRecord pins what a successful `state set` sends: the
// main checkout's path beside the caller's state; updatedAt stamped by the CLI
// over whatever the body carried (a truncated caller instant compares earlier
// than any sub-second one in the same second, and the store refused the next
// write as moving state backwards); and worktree merge bases carried as a sha
// or null -- null is the contract's "no merge base recorded", not a lenient
// case to tighten.
func TestStateSetSendsTheRecord(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	const sha = "0123456789abcdef0123456789abcdef01234567"
	for _, c := range []struct {
		name, body string
		check      func(t *testing.T, got map[string]any)
	}{
		{"the main checkout path", `{"state":"IN_PROGRESS"}`, func(t *testing.T, got map[string]any) {
			if got["mainCheckoutPath"] == nil || got["mainCheckoutPath"] == "" || got["state"] != "IN_PROGRESS" {
				t.Errorf("body = %v, want mainCheckoutPath and state", got)
			}
		}},
		{"updatedAt stamped over the body's", `{"state":"IN_PROGRESS","updatedAt":"2020-01-01T00:00:00Z"}`, func(t *testing.T, got map[string]any) {
			at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(got["updatedAt"]))
			if err != nil || at.Before(time.Now().UTC().Add(-time.Minute)) {
				t.Errorf("updatedAt = %v (%v), want an instant read during this run", got["updatedAt"], err)
			}
		}},
		{"sha and null merge bases", `{"state":"IN_PROGRESS","worktrees":{"/w/recorded":"` + sha + `","/w/unrecorded":null}}`, func(t *testing.T, got map[string]any) {
			wt, _ := got["worktrees"].(map[string]any)
			if v, ok := wt["/w/unrecorded"]; wt["/w/recorded"] != sha || !ok || v != nil {
				t.Errorf("worktrees = %v, want /w/recorded the sha and /w/unrecorded null", wt)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, reqs := wireDaemon(http.StatusOK, `{"state":"IN_PROGRESS"}`)
			code, _, stderr := flowRunStdin(newTestEnv(t), c.body, "state", "set", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "kan-16")
			if code != 0 || stderr != "" {
				t.Fatalf("exit %d, stderr:\n%s", code, stderr)
			}
			var got map[string]any
			for _, r := range *reqs {
				if r.method != http.MethodGet {
					got = r.body
				}
			}
			c.check(t, got)
		})
	}
}

// TestStateSetStampIsFinerThanSecondPrecision guards the stamp's format:
// narrowing it back to time.RFC3339 would truncate to the second and
// reintroduce the collision the CLI-owned stamp removes. A fixed instant with
// a non-zero nanosecond component needs no reading of the wall clock.
func TestStateSetStampIsFinerThanSecondPrecision(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 8, 24, 10, 30, 45, 123456789, time.UTC)
	if got, want := formatUpdatedAt(at), "2026-08-24T10:30:45.123456789Z"; got != want {
		t.Errorf("formatUpdatedAt(%s) = %q, want %q", at, got, want)
	}
}

// TestMonotonicRefusalIsNotAFallback: a 409 from the daemon is the store
// correctly answering "no" -- non-zero exit, never reported as unreachable.
func TestMonotonicRefusalIsNotAFallback(t *testing.T) {
	t.Parallel()
	srv, _ := wireDaemon(http.StatusConflict, `{"error":"store: refused: write would move state backwards"}`)
	code, _, stderr := flowRunStdin(newTestEnv(t), `{"state":"STARTED","updatedAt":"2026-08-13T10:00:00Z"}`,
		"state", "set", "-addr", srv.URL, "-timeout", "500ms", "-C", gitRepo(t), "kan-16")
	if code == 0 || strings.Contains(stderr, "unreachable") {
		t.Errorf("exit %d, stderr %q; want non-zero and no unreachable line", code, stderr)
	}
}

// --- state get ---

// TestStateGetPrintsTheRecord pins `state get`: the store's record printed
// as is (flags may follow the change name); a change row whose only author is a
// stage mark's own bootstrap (stages.SyntheticChangeUpdatedBy) surfaced with
// `"synthetic": true`, and an ordinary record carrying no such field at all.
func TestStateGetPrintsTheRecord(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	synthetic := `{"state":"STARTED","updatedBy":"` + stages.SyntheticChangeUpdatedBy + `"}`
	for _, c := range []struct {
		name, body, want string
		nameFirst        bool
	}{
		{"a plain record", `{"state":"IN_PROGRESS"}`, `{"state":"IN_PROGRESS"}`, false},
		{"flags after the name", `{"state":"IN_PROGRESS"}`, `{"state":"IN_PROGRESS"}`, true},
		{"a synthetic record", synthetic, strings.TrimSuffix(synthetic, "}") + `,"synthetic":true}`, false},
		{"a genuine record", `{"state":"IN_PROGRESS","updatedBy":"/flow"}`, `{"state":"IN_PROGRESS","updatedBy":"/flow"}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, _ := wireDaemon(http.StatusOK, c.body)
			args := []string{"state", "get", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "kan-16"}
			if c.nameFirst {
				args = []string{"state", "get", "kan-16", "-addr", srv.URL, "-timeout", "500ms", "-C", repo}
			}
			code, stdout, stderr := flowRun(newTestEnv(t), args...)
			if code != 0 || stderr != "" || !jsonEqual(t, []byte(stdout), []byte(c.want)) {
				t.Errorf("exit %d stdout %s stderr %q, want 0 and %s", code, stdout, stderr, c.want)
			}
		})
	}
}

// stateGetPrefixServer answers the heads GET with rowsJSON -- refusing any
// lookup that does not carry the bare name as its prefix, so the filtering
// stays server-side -- a GET for one of resolvedNames with a 200 and a trivial
// record body (the dispatcher's own retry, once resolvePrefixCandidate has
// picked a name), and every other GET -- the bare name's own exact-match miss
// -- with 404.
func stateGetPrefixServer(rowsJSON string, resolvedNames ...string) http.HandlerFunc {
	return genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/changes/heads" {
			if r.URL.Query().Get("prefix") != "kan-574" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(rowsJSON))
			return
		}
		for _, name := range resolvedNames {
			if strings.HasSuffix(r.URL.Path, "/"+name) {
				_, _ = w.Write([]byte(`{"state":"STARTED"}`))
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	})
}

// TestStateGetPrefixResolution pins state get's one retry on an exact-name
// miss. Change names are always "<key>-<slug>", so a caller holding only
// "kan-574" misses by construction: exactly one prefix match resolves (a
// FINISHED row included -- the caller must learn a finished change exists
// under that key), several are listed and never guessed between (exit 2, no
// stdout), none is the ordinary miss (exit 1).
func TestStateGetPrefixResolution(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	row := func(name, state string) string {
		return `{"projectKey":"proj","name":"` + name + `","state":"` + state + `","updatedAt":"2026-09-19T20:22:00Z","updatedBy":"/flow"}`
	}
	for _, c := range []struct {
		name, rows string
		resolved   []string
		code       int
		naming     []string
	}{
		{"a unique match resolves", row("kan-574-step-1", "STARTED"), []string{"kan-574-step-1"}, 0, nil},
		{"a FINISHED row is still a match", row("kan-574-already-shipped", "FINISHED"), []string{"kan-574-already-shipped"}, 0, nil},
		{"several matches are never guessed between", row("kan-574-step-1", "STARTED") + "," + row("kan-574-fix-the-other-thing", "IN_PROGRESS"), nil, 2,
			[]string{"kan-574-step-1", "kan-574-fix-the-other-thing"}},
		{"no match is the ordinary miss", row("kan-999-unrelated-change", "STARTED"), nil, 1, []string{"no state recorded"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := newInProc(stateGetPrefixServer(`{"rows":[`+c.rows+`]}`, c.resolved...))
			code, stdout, stderr := flowRun(newTestEnv(t), "state", "get", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "kan-574")
			if code != c.code || (c.code != 0) != (stdout == "") || (c.code == 0) != (stderr == "") {
				t.Fatalf("exit %d stdout %q stderr %q, want exit %d", code, stdout, stderr, c.code)
			}
			for _, w := range c.naming {
				if !strings.Contains(stderr, w) {
					t.Errorf("stderr %q does not name %q", stderr, w)
				}
			}
		})
	}
}

// --- state list ---

type stateListOutputForTest struct {
	Records []struct {
		Name  string `json:"name"`
		State string `json:"state"`
	} `json:"records"`
}

// TestStateListSucceedsAgainstReachableStore: open changes only, from the lean
// heads route -- the live board's all-history enrichment is the web page's, not
// the CLI's.
func TestStateListSucceedsAgainstReachableStore(t *testing.T) {
	t.Parallel()
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/changes/heads" || r.URL.Query().Has("prefix") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"rows":[{"projectKey":"proj","name":"kan-1","state":"STARTED","updatedAt":"2026-08-13T10:00:00Z","updatedBy":"/flow"}]}`))
	}))
	code, stdout, stderr := flowRun(newTestEnv(t), "state", "list", "-addr", srv.URL, "-timeout", "500ms", "-C", gitRepo(t))
	var out stateListOutputForTest
	if err := json.Unmarshal([]byte(stdout), &out); code != 0 || stderr != "" || err != nil ||
		len(out.Records) != 1 || out.Records[0].Name != "kan-1" || out.Records[0].State != "STARTED" {
		t.Errorf("exit %d stdout %s stderr %q (%v), want one STARTED record kan-1", code, stdout, stderr, err)
	}
}

// --- address resolution ---

func TestResolveDefaultAddr(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, env, want string }{
		{"unset leaves the built-in default", "", defaultAddr},
		{"set replaces the built-in default", "http://127.0.0.1:4174", "http://127.0.0.1:4174"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := newTestEnv(t)
			env["FLOW_ADDR"] = tt.env
			if got := resolveDefaultAddr(env.get); got != tt.want {
				t.Fatalf("resolveDefaultAddr() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestResolveDefaultAddrFlagBeatsEnvironment(t *testing.T) {
	t.Parallel()
	srv, reqs := wireDaemon(http.StatusNotFound, "")
	env := newTestEnv(t)
	env["FLOW_ADDR"] = "http://127.0.0.1:4174"
	code, _, stderr := flowRun(env, "state", "get", "-addr", srv.URL, "-C", gitRepo(t), "some-change")
	if code != 1 || len(*reqs) == 0 {
		t.Fatalf("exit code = %d, requests %d, want 1 and the explicit -addr used; stderr=%s", code, len(*reqs), stderr)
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

// TestStateFind pins the cross-project record lookup: records from several
// projects, each carrying the worktrees field the state-record resolution
// reads; an unknown name is an empty list, not an error; no name is a usage
// error.
func TestStateFind(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	find := func(t *testing.T, body string, args ...string) (int, stateFindOutputForTest, string) {
		srv, _ := wireDaemon(http.StatusOK, body)
		code, stdout, stderr := flowRun(newTestEnv(t), append([]string{"state", "find", "-addr", srv.URL, "-timeout", "500ms", "-C", repo}, args...)...)
		var out stateFindOutputForTest
		if code == 0 {
			out = decodeStateFindOutput(t, []byte(stdout))
		}
		return code, out, stderr
	}
	t.Run("prints records", func(t *testing.T) {
		code, out, stderr := find(t, `{"source":"store","complete":true,"records":[
			{"projectKey":"proj-a","name":"kan-1","state":"STARTED","worktrees":{"/wt/a":"abc"},"updatedAt":"2026-09-10T10:00:00Z","updatedBy":"/flow"},
			{"projectKey":"proj-b","name":"kan-1","state":"IN_PROGRESS","updatedAt":"2026-09-10T11:00:00Z","updatedBy":"/flow"}]}`, "kan-1")
		if code != 0 || stderr != "" || len(out.Records) != 2 || out.Records[0].ProjectKey != "proj-a" || out.Records[1].ProjectKey != "proj-b" ||
			string(out.Records[0].Worktrees) == "" {
			t.Errorf("exit %d stderr %q records %+v, want both projects' records and the first's worktrees", code, stderr, out.Records)
		}
	})
	t.Run("an unknown name is empty", func(t *testing.T) {
		if code, out, _ := find(t, `{"source":"store","complete":true,"records":[]}`, "absent"); code != 0 || len(out.Records) != 0 {
			t.Errorf("exit %d records %+v, want 0 and none", code, out.Records)
		}
	})
	t.Run("a missing name is a usage error", func(t *testing.T) {
		if code, _, stderr := find(t, `{}`); code != 2 || !strings.Contains(stderr, "usage:") {
			t.Errorf("exit %d stderr %q, want 2 and a usage line", code, stderr)
		}
	})
}

func TestResolveRecordsAddr(t *testing.T) {
	t.Parallel()
	const records, run = "http://127.0.0.1:4173", "http://127.0.0.1:4299"
	for _, tt := range []struct{ name, recordsEnv, runEnv, want string }{
		{"records address wins over the run address", records, run, records},
		{"unset or empty records address falls back to the run address", "", run, run},
		{"both unset leaves the built-in default", "", "", defaultAddr},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := newTestEnv(t)
			env["FLOW_RECORDS_ADDR"], env["FLOW_ADDR"] = tt.recordsEnv, tt.runEnv
			if got := resolveRecordsAddr(env.get); got != tt.want {
				t.Fatalf("resolveRecordsAddr() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNoteAddrUsageNamesTheDecidingVariable(t *testing.T) {
	t.Parallel()
	const records, run = "http://127.0.0.1:4173", "http://127.0.0.1:4299"
	for _, c := range []struct {
		name, recordsEnv, runEnv, verb, addr string
		explicitAddr                         bool
		want, not                            string
	}{
		{"a records address is named and the run address is not", records, run, "record", records, false, "flow: using FLOW_RECORDS_ADDR=" + records, "using FLOW_ADDR="},
		{"no records address falls back to naming the run address", "", run, "record", run, false, "flow: using FLOW_ADDR=" + run, ""},
		{"a verb that resolved the run address is not named as records", records, run, "hazard", run, false, "flow: using FLOW_ADDR=" + run, "FLOW_RECORDS_ADDR="},
		{"neither variable decided the address prints nothing", "", "", "record", defaultAddr, false, "", ""},
		{"an explicit -addr flag silences the note", records, "", "record", "http://127.0.0.1:9999", true, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := newTestEnv(t)
			env["FLOW_RECORDS_ADDR"], env["FLOW_ADDR"] = c.recordsEnv, c.runEnv
			fset := flag.NewFlagSet(c.verb, flag.ContinueOnError)
			if c.explicitAddr {
				fset.String("addr", "", "")
				if err := fset.Set("addr", c.addr); err != nil {
					t.Fatal(err)
				}
			}
			var stderr bytes.Buffer
			noteAddrUsage(fset, &stderr, c.addr, env.get)
			got := stderr.String()
			if (c.want == "") != (got == "") || !strings.Contains(got, c.want) || (c.not != "" && strings.Contains(got, c.not)) {
				t.Errorf("stderr = %q, want %q and not %q", got, c.want, c.not)
			}
		})
	}
}

// --- state dir: the one resolvable place for the state directory ---

// contractProjectKey derives the project key from the change-record contract's
// own formula -- basename of the main checkout plus the first 8 hex of its
// sha1 -- computed here from first principles, never by calling
// config.ProjectKey, the function under test: a derivation that drifts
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

// TestStateDirPrintsProjectDirectory: stdout is exactly <StateRoot>/<project-key>
// for the -C target, one line, exit 0, with no store contact anywhere on the
// path (FLOW_ADDR is a dead port, so any attempt to reach it would fail the
// command). Run against a linked worktree it is still the MAIN checkout's
// directory -- the --git-common-dir resolution core.md calls load-bearing.
func TestStateDirPrintsProjectDirectory(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	wt := filepath.Join(t.TempDir(), "wt")
	repoOf(t, repo).addWorktree(t, wt, "wt")
	for name, dir := range map[string]string{"main checkout": repo, "linked worktree": wt} {
		t.Run(name, func(t *testing.T) {
			env := newTestEnv(t)
			env["FLOW_ADDR"] = deadPortAddr(t)
			code, stdout, stderr := flowRun(env, "state", "dir", "-C", dir)
			if want := filepath.Join(env.stateRoot(), contractProjectKey(t, repo)) + "\n"; code != 0 || stdout != want {
				t.Errorf("exit %d stdout %q stderr %q, want 0 and %q", code, stdout, stderr, want)
			}
		})
	}
}

// TestStateDirRefusals: a positional argument is a usage error naming state
// dir's own usage line; a -C target ProjectKey cannot resolve is exactly one
// flow: line on stderr and a non-zero exit -- a path that cannot be resolved
// never prints a directory that only looks resolved. Neither prints to stdout.
func TestStateDirRefusals(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		args []string
		code int // 0: any non-zero
		want string
	}{
		{"a positional argument", []string{"state", "dir", "-C", gitRepo(t), "unexpected-arg"}, 2, "flow state dir     [-C dir]"},
		{"a non-repository", []string{"state", "dir", "-C", t.TempDir()}, 0, "flow: "},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, stdout, stderr := flowRun(newTestEnv(t), c.args...)
			if (c.code != 0 && code != c.code) || code == 0 || stdout != "" || !strings.Contains(stderr, c.want) || (c.code == 0 && countLines(stderr) != 1) {
				t.Errorf("exit %d stdout %q stderr %q, want a refusal naming %q and no stdout", code, stdout, stderr, c.want)
			}
		})
	}
}

// --- state add-worktree: read-merge-write of one worktrees entry ---

const (
	awSha  = "0123456789abcdef0123456789abcdef01234567"
	awPeer = "89abcdef0123456789abcdef0123456789abcdef"
)

// awStore is a genuine-daemon fake holding one change record: GET answers
// it (404 when nil), PUT captures the body it was sent.
func awStore(t *testing.T, record []byte) (*inProc, *[][]byte) {
	t.Helper()
	var puts [][]byte
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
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
	code := run(context.Background(), routedDeps(), full, env.get, strings.NewReader(""), &stdout, &stderr)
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
			projectKey, _, err := routedDeps().projectKey(repo)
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

// TestStateResolvesTheRecordsAddress pins flow state to the record family
// (kan-1038): a state get reads FLOW_RECORDS_ADDR, not FLOW_ADDR.
func TestStateResolvesTheRecordsAddress(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	var reached bool
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"state":"STARTED","updatedAt":"2026-10-27T09:00:00Z"}`))
	}))
	env["FLOW_RECORDS_ADDR"] = srv.URL
	env["FLOW_ADDR"] = deadPortAddr(t)

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), routedDeps(),
		[]string{"state", "get", "-timeout", "500ms", "-C", repo, "kan-16"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 0 || !reached {
		t.Fatalf("state get exit = %d, reached FLOW_RECORDS_ADDR = %v; stderr:\n%s", code, reached, stderr.String())
	}
}

// A STARTED change goes IN_PROGRESS with no run instructions and no open
// flow.write-in-progress run.
func TestStateSetInProgressNeedsNoRunInstructions(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	put := false
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/stage-runs":
			_, _ = w.Write([]byte(`{"stageRuns":[]}`))
		case r.Method == http.MethodPut:
			put = true
			_, _ = w.Write([]byte(`{"state":"IN_PROGRESS"}`))
		default:
			_, _ = w.Write([]byte(`{"state":"STARTED"}`))
		}
	}))

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), routedDeps(),
		[]string{"state", "set", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "kan-16"},
		env.get, strings.NewReader(`{"state":"IN_PROGRESS"}`), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	if !put {
		t.Error("store not written")
	}
}
