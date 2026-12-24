package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// requestDaemon is a fake flowd for the request verb: it records every call
// it serves and answers a stage-run read with the rows of runs whose stage
// is the read's stage query parameter.
type requestDaemon struct {
	mu     sync.Mutex
	calls  []string
	bodies [][]byte
	// queries holds each call's project_key query parameter.
	queries []string
	runs    string
	// record is the body GET /api/v1/records/<project>/<change> answers.
	record string
	// owner is the project flowd knows the change under ("" for none):
	// GET /api/v1/changes/find answers it.
	owner string
}

func (d *requestDaemon) handler(t *testing.T) http.HandlerFunc {
	return genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		body, err := readAll(r)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		d.mu.Lock()
		runs, owner, record := d.runs, d.owner, d.record
		if r.URL.Path == "/api/v1/changes/find" {
			// The change's project lookup is not a record call: left out of calls.
			d.mu.Unlock()
			found := "[]"
			if owner != "" {
				found = fmt.Sprintf(`[{"projectKey":%q,"name":%q}]`, owner, r.URL.Query().Get("name"))
			}
			_, _ = w.Write([]byte(`{"records":` + found + `}`))
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/records/") {
			// The findings read is not a stage-run read: left out of calls.
			d.mu.Unlock()
			if record == "" {
				record = "{}"
			}
			_, _ = w.Write([]byte(record))
			return
		}
		d.calls = append(d.calls, r.Method+" "+r.URL.Path)
		d.queries = append(d.queries, r.URL.Query().Get("project_key"))
		d.bodies = append(d.bodies, body)
		d.mu.Unlock()
		if r.Method == http.MethodGet {
			var all []map[string]any
			if err := json.Unmarshal([]byte(runs), &all); err != nil {
				t.Errorf("fixture runs: %v", err)
			}
			kept := []map[string]any{}
			for _, row := range all {
				if row["stage"] == r.URL.Query().Get("stage") {
					kept = append(kept, row)
				}
			}
			b, _ := json.Marshal(kept)
			_, _ = w.Write([]byte(`{"total":0,"stageRuns":` + string(b) + `}`))
			return
		}
		_, _ = w.Write([]byte(`{"n":1}`))
	})
}

func (d *requestDaemon) reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls, d.bodies, d.queries = nil, nil, nil
}

func (d *requestDaemon) count(prefix string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, c := range d.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// requestFixture is a peer checkout on branch <name> carrying
// the session marker and a .flow/project.yaml declaring a `lint` list
// and `ui_paths` `web/**`, its git fakeGit: origin/HEAD is main, and a linear
// history of commits (commit) answers the gate's ancestry, diff and
// ls-tree questions in every worktree of the fixture.
type requestFixture struct {
	peer, name string
	repo       *fakeRepo
	wts        []string // the worktrees answering, peer first
	history    []fixtureCommitRow
	ignored    bool // .flow/changes/ is gitignored
}

type fixtureCommitRow struct {
	sha, path string
	pushed    bool
}

func newRequestFixture(t *testing.T) *requestFixture {
	t.Helper()
	const name = "interactive-20261030-1000"
	peer := filepath.Join(t.TempDir(), "peer")
	fx := &requestFixture{peer: peer, name: name, repo: newFakeRepo(t, peer, name), wts: []string{peer}, ignored: true,
		history: []fixtureCommitRow{{sha: strings.Repeat("0", 39) + "1", pushed: true}}}
	fx.writeProject(t, fixtureSettings)
	writeTestFile(t, filepath.Join(peer, ".gitignore"), ".flow/changes/\n")
	writeTestFile(t, fx.marker(peer), "")
	fx.sync()
	return fx
}

// marker is the file naming wt as the session's worktree.
func (fx *requestFixture) marker(wt string) string {
	return filepath.Join(wt, ".flow/changes", fx.name, "session")
}

// fixtureSettings is the fixture's .flow/project.yaml, and noLintSettings the
// same without the lint list.
const (
	noLintSettings  = "visual_verification:\n  ui_paths: [\"web/**\"]\n"
	fixtureSettings = "lint:\n  commands: |\n    true\n" + noLintSettings
)

// head is the session branch's newest commit.
func (fx *requestFixture) head() string { return fx.history[len(fx.history)-1].sha }

// stamp writes sha as the peer's flow-lint-green, as a green lint list does.
func (fx *requestFixture) stamp(t *testing.T, sha string) {
	t.Helper()
	writeTestFile(t, filepath.Join(fx.peer, ".git", "flow-lint-green"), sha+"\n")
}

func (fx *requestFixture) writeProject(t *testing.T, settings string) {
	t.Helper()
	writeTestFile(t, filepath.Join(fx.peer, ".flow/project.yaml"), settings)
}

// unignore drops .flow/changes/ from the ignore list.
func (fx *requestFixture) unignore(t *testing.T) {
	t.Helper()
	if err := os.Remove(filepath.Join(fx.peer, ".gitignore")); err != nil {
		t.Fatal(err)
	}
	fx.ignored = false
	fx.sync()
}

// addWorktree links a worktree at dir on branch carrying
// .flow/changes/<name>/, without the session marker, and the peer's settings file, answering
// as the peer does.
func (fx *requestFixture) addWorktree(t *testing.T, dir, branch string) string {
	t.Helper()
	fx.repo.addWorktree(t, dir, branch)
	settings, err := os.ReadFile(filepath.Join(fx.peer, ".flow/project.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, ".flow/project.yaml"), string(settings))
	if err := os.MkdirAll(filepath.Join(dir, ".flow/changes", fx.name), 0o755); err != nil {
		t.Fatal(err)
	}
	fx.wts = append(fx.wts, dir)
	fx.sync()
	return dir
}

// commit commits path on the session branch and, when push, lands it on
// origin/main; it returns the full sha.
func (fx *requestFixture) commit(t *testing.T, path string, push bool) string {
	t.Helper()
	sum := sha1.Sum([]byte(fmt.Sprintf("%s %d", path, len(fx.history))))
	fx.history = append(fx.history, fixtureCommitRow{hex.EncodeToString(sum[:]), path, push})
	fx.sync()
	return fx.head()
}

// sync cans every worktree's answers for the current history.
func (fx *requestFixture) sync() {
	for _, wt := range fx.wts {
		r := fx.repo
		r.on(wt, "/origin.git\n", "remote", "get-url", "origin")
		r.on(wt, "", "-c", "core.askpass=true", "fetch", "--quiet", "origin")
		r.on(wt, "origin/main\n", "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
		if fx.ignored {
			r.on(wt, "", "check-ignore", "-q", "--no-index", ".flow/changes/")
		} else {
			r.fail(wt, 1, "", "check-ignore", "-q", "--no-index", ".flow/changes/")
		}
		var tracked []string
		for i, c := range fx.history {
			if strings.HasPrefix(c.path, ".flow/changes/") {
				tracked = append(tracked, c.path)
			}
			r.on(wt, strings.Join(append(tracked, ""), "\n"), "ls-tree", "-r", "--name-only", c.sha, "--", ".flow/changes")
			if c.pushed {
				r.on(wt, "", "merge-base", "--is-ancestor", c.sha, "origin/main")
			} else {
				r.fail(wt, 1, "", "merge-base", "--is-ancestor", c.sha, "origin/main")
			}
			for j, d := range fx.history {
				if i <= j {
					r.on(wt, "", "merge-base", "--is-ancestor", c.sha, d.sha)
				} else {
					r.fail(wt, 1, "", "merge-base", "--is-ancestor", c.sha, d.sha)
				}
				var files []string
				for _, e := range fx.history[min(i+1, len(fx.history)):max(i+1, j+1)] {
					files = append(files, e.path+"\n")
				}
				r.on(wt, strings.Join(files, ""), "diff", "--name-only", c.sha+".."+d.sha)
			}
		}
	}
}

func runRequest(addr, dir string, env testEnv, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	full := append([]string{"record", "request", args[0], "-addr", addr, "-timeout", "2s", "-C", dir}, args[1:]...)
	code := run(context.Background(), routedDeps(), full, env.get, strings.NewReader(""), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// TestRecordRequestBeginEnd pins `flow record request begin|end`'s wire
// and usage (KAN-1061): what each half posts, every usage error, and the
// loud failure a dead store gives.
func TestRecordRequestBeginEnd(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	fx := newRequestFixture(t)
	d := &requestDaemon{runs: "[]"}
	srv := newInProc(d.handler(t))

	code, stdout, stderr := runRequest(srv.URL, fx.peer, env, "begin", "-change", fx.name, "-n", "1", "-title", "Fix the pill")
	if code != 0 || !strings.Contains(stdout, "recorded: request 1") {
		t.Fatalf("begin exit=%d stdout=%q stderr=%q, want 0 printing recorded: request 1", code, stdout, stderr)
	}
	if len(d.calls) != 1 || d.calls[0] != "POST /api/v1/records/"+mustProjectKey(t, fx.peer)+"/"+fx.name+"/requests" {
		t.Fatalf("calls = %v, want one POST to the requests route", d.calls)
	}
	var got map[string]any
	if err := json.Unmarshal(d.bodies[0], &got); err != nil {
		t.Fatalf("decode %s: %v", d.bodies[0], err)
	}
	if got["n"] != float64(1) || got["title"] != "Fix the pill" || got["receivedAt"] == nil {
		t.Errorf("begin body = %s, want n, title and receivedAt", d.bodies[0])
	}

	d.reset()
	if code, _, stderr := runRequest(srv.URL, fx.peer, env, "end", "-change", fx.name, "-n", "1", "-outcome", "answered"); code != 0 {
		t.Fatalf("end answered exit=%d stderr=%q, want 0", code, stderr)
	}
	if err := json.Unmarshal(d.bodies[0], &got); err != nil {
		t.Fatalf("decode %s: %v", d.bodies[0], err)
	}
	if got["outcome"] != "answered" || got["commitSha"] != nil || got["baseSha"] != nil || got["endedAt"] == nil {
		t.Errorf("end body = %s, want answered with no shas and an endedAt", d.bodies[0])
	}

	d.reset()
	if code, _, stderr := runRequest(srv.URL, fx.peer, env, "end", "-change", fx.name, "-n", "1", "-outcome", "dropped", "-reason", "superseded"); code != 0 {
		t.Fatalf("end dropped exit=%d stderr=%q, want 0", code, stderr)
	}
	if err := json.Unmarshal(d.bodies[0], &got); err != nil || got["reason"] != "superseded" {
		t.Errorf("end dropped body = %s (%v), want reason superseded", d.bodies[0], err)
	}

	sha := strings.Repeat("a", 40)
	d.reset()
	for name, args := range map[string][]string{
		"begin without title or reason": {"begin", "-change", fx.name, "-n", "1"},
		"begin -n 0":                    {"begin", "-change", fx.name, "-n", "0", "-title", "t"},
		"answered with a commit":        {"end", "-change", fx.name, "-n", "1", "-outcome", "answered", "-commit", sha},
		"an unknown outcome":            {"end", "-change", fx.name, "-n", "1", "-outcome", "merged"},
		"landed without -base":          {"end", "-change", fx.name, "-n", "1", "-outcome", "landed", "-commit", sha},
		"dropped without -reason":       {"end", "-change", fx.name, "-n", "1", "-outcome", "dropped"},
		"answered with -reason":         {"end", "-change", fx.name, "-n", "1", "-outcome", "answered", "-reason", "r"},
		"handed-off without -base":      {"end", "-change", fx.name, "-n", "1", "-outcome", "handed-off", "-commit", sha},
		"landed with -pr-url":           {"end", "-change", fx.name, "-n", "1", "-outcome", "landed", "-commit", sha, "-base", sha, "-pr-url", "https://example.com/pull/7"},
		"answered with -pr-url":         {"end", "-change", fx.name, "-n", "1", "-outcome", "answered", "-pr-url", "https://example.com/pull/7"},
		"-pr-url not http(s)":           {"end", "-change", fx.name, "-n", "1", "-outcome", "handed-off", "-commit", sha, "-base", sha, "-pr-url", "ftp://example.com/7"},
		"-pr-url none":                  {"end", "-change", fx.name, "-n", "1", "-outcome", "handed-off", "-commit", sha, "-base", sha, "-pr-url", "none"},
	} {
		if code, _, stderr := runRequest(srv.URL, fx.peer, env, args...); code != 2 {
			t.Errorf("%s: exit=%d stderr=%q, want 2", name, code, stderr)
		}
	}
	if len(d.calls) != 0 {
		t.Errorf("a usage error reached the daemon: %v", d.calls)
	}

	dead := deadPortAddr(t)
	code, _, stderr = runRequest(dead, fx.peer, env, "begin", "-change", fx.name, "-n", "2", "-title", "Queued")
	if code != 1 || !strings.Contains(stderr, "flowd unreachable") {
		t.Fatalf("begin on a dead store exit=%d stderr=%q, want 1 with the flowd-unreachable line", code, stderr)
	}
}

// TestRequestLandNeedsVerifyWithScreenshotOnUI pins design.md's Request-end guard: a
// landed end is refused before any write unless its commit is on
// origin/<base> and, when its range touches `ui paths`, the request's latest
// flow.verify run ended completed with a screenshot.
func TestRequestLandNeedsVerifyWithScreenshotOnUI(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	fx := newRequestFixture(t)
	base := fx.head()
	docs := fx.commit(t, "docs/a.md", true)
	ui := fx.commit(t, "web/x.ts", true)
	unpushed := fx.commit(t, "docs/b.md", false)

	d := &requestDaemon{runs: "[]"}
	srv := newInProc(d.handler(t))

	end := func(commit, from string) (int, string) {
		t.Helper()
		d.reset()
		fx.stamp(t, commit)
		code, _, stderr := runRequest(srv.URL, fx.peer, env, "end", "-change", fx.name, "-n", "3", "-outcome", "landed", "-commit", commit, "-base", from)
		return code, stderr
	}
	refused := func(t *testing.T, code int, stderr string, want string) {
		t.Helper()
		if code != 1 || !strings.Contains(stderr, want) {
			t.Errorf("exit=%d stderr=%q, want 1 naming %q", code, stderr, want)
		}
		if n := d.count("POST"); n != 0 {
			t.Errorf("a refused end reached the daemon with %d write(s)", n)
		}
	}
	// runs is request 3's verify rows; metrics is the last row's metrics member.
	runs := func(outcomes ...string) string {
		rows := make([]string, len(outcomes))
		for k, o := range outcomes {
			rows[k] = fmt.Sprintf(`{"stageRunId":%d,"command":"/flow-interactive","stage":"flow.verify","request":3,"startedAt":"2026-10-30T10:%02d:00Z","endedAt":"2026-10-30T10:%02d:30Z","outcome":%q}`, k+1, k*5, k*5, o)
		}
		return "[" + strings.Join(rows, ",") + "]"
	}
	withShot := func(rows string, at time.Time) string {
		return strings.TrimSuffix(strings.TrimSuffix(rows, "]"), "}") + shotMetrics(shotAt(t, at)) + "}]"
	}

	t.Run("a commit not on the base", func(t *testing.T) {
		code, stderr := end(unpushed, docs)
		refused(t, code, stderr, "origin/main")
	})
	t.Run("a base not an ancestor of the commit", func(t *testing.T) {
		code, stderr := end(docs, ui)
		refused(t, code, stderr, "-base")
	})
	t.Run("a range touching no ui path", func(t *testing.T) {
		d.runs = runs("completed")
		if code, stderr := end(docs, base); code != 0 {
			t.Fatalf("exit=%d stderr=%q, want 0", code, stderr)
		}
		if n := d.count("GET"); n != 1 {
			t.Errorf("a non-UI range read %d stage-run list(s), want the verify read alone", n)
		}
	})
	t.Run("a ui range whose verify carries no screenshot", func(t *testing.T) {
		d.runs = runs("completed")
		code, stderr := end(ui, docs)
		refused(t, code, stderr, "-screenshot")
	})
	t.Run("a ui range whose latest verify completed with a screenshot", func(t *testing.T) {
		d.runs = withShot(runs("failed", "completed"), time.Date(2026, 10, 30, 10, 5, 10, 0, time.UTC))
		if code, stderr := end(ui, docs); code != 0 {
			t.Fatalf("exit=%d stderr=%q, want 0", code, stderr)
		}
		if n := d.count("POST"); n != 1 {
			t.Errorf("writes = %d, want 1", n)
		}
	})
	t.Run("the store down", func(t *testing.T) {
		fx.stamp(t, ui)
		code, _, stderr := runRequest(deadPortAddr(t), fx.peer, env, "end", "-change", fx.name, "-n", "3", "-outcome", "landed", "-commit", ui, "-base", docs)
		if code != 1 || !strings.Contains(stderr, "flowd unreachable") {
			t.Fatalf("a UI end on a dead store: exit=%d stderr=%q, want 1 with the flowd-unreachable line", code, stderr)
		}
	})
	t.Run("no visual verification section", func(t *testing.T) {
		fx.writeProject(t, "glossary: g.md\n")
		defer fx.writeProject(t, fixtureSettings)
		d.runs = runs("completed")
		if code, stderr := end(ui, docs); code != 0 {
			t.Errorf("exit=%d stderr=%q, want 0", code, stderr)
		}
	})
	t.Run("an empty ui paths", func(t *testing.T) {
		fx.writeProject(t, "visual_verification:\n  ui_paths: []\n")
		defer fx.writeProject(t, fixtureSettings)
		code, stderr := end(ui, docs)
		refused(t, code, stderr, "`ui paths` is absent or empty")
	})
	t.Run("no checkout carrying the change", func(t *testing.T) {
		d.reset()
		code, _, stderr := runRequest(srv.URL, fx.peer, env, "end", "-change", "interactive-other", "-n", "1", "-outcome", "landed", "-commit", docs, "-base", base)
		refused(t, code, stderr, ".flow/changes/interactive-other/session")
	})
}

// TestRecordRequestEndHandedOff pins the handed-off gate: landed's, except
// that the commit is the tip of the request's pushed branch and not on the
// base, and a UI range needs no screenshot.
func TestRecordRequestEndHandedOff(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	fx := newRequestFixture(t)
	base := fx.head()
	onBase := fx.commit(t, "docs/a.md", true)
	ui := fx.commit(t, "web/x.ts", false)
	const pr = "https://example.com/pull/7"
	verify := func(outcome string) string {
		return `[{"stageRunId":1,"command":"/flow-interactive","stage":"flow.verify","request":3,"startedAt":"2026-10-30T10:00:00Z","endedAt":"2026-10-30T10:01:00Z","outcome":"` + outcome + `"}]`
	}
	d := &requestDaemon{}
	srv := newInProc(d.handler(t))

	for _, tc := range []struct {
		name, commit, tip, stamp, verify string
		args                             []string
		refusal, wantPR                  string
	}{
		{name: "with a PR url", commit: ui, tip: ui, stamp: ui, verify: "completed", args: []string{"-pr-url", pr}, wantPR: pr},
		{name: "without a PR url", commit: ui, tip: ui, stamp: ui, verify: "completed"},
		{name: "branch not pushed", commit: ui, stamp: ui, verify: "completed", refusal: "is not the tip of origin/" + fx.name + "-r3"},
		{name: "branch pushed at another commit", commit: ui, tip: onBase, stamp: ui, verify: "completed", refusal: "is not the tip of origin/" + fx.name + "-r3"},
		{name: "commit already on the base", commit: onBase, tip: onBase, stamp: onBase, verify: "completed", refusal: "already on origin/main"},
		{name: "lint not green", commit: ui, tip: ui, stamp: base, verify: "completed", refusal: "flow-lint-green"},
		{name: "verify not completed", commit: ui, tip: ui, stamp: ui, verify: "failed", refusal: "not completed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d.reset()
			d.runs = verify(tc.verify)
			fx.stamp(t, tc.stamp)
			ref := []string{"rev-parse", "--verify", "--quiet", "refs/remotes/origin/" + fx.name + "-r3"}
			if tc.tip == "" {
				fx.repo.fail(fx.peer, 1, "", ref...)
			} else {
				fx.repo.on(fx.peer, tc.tip+"\n", ref...)
			}
			args := append([]string{"end", "-change", fx.name, "-n", "3", "-outcome", "handed-off", "-commit", tc.commit, "-base", base}, tc.args...)
			code, _, stderr := runRequest(srv.URL, fx.peer, env, args...)
			if tc.refusal != "" {
				if code != 1 || !strings.Contains(stderr, tc.refusal) || d.count("POST") != 0 {
					t.Errorf("exit=%d writes=%d stderr=%q, want 1 naming %q", code, d.count("POST"), stderr, tc.refusal)
				}
				return
			}
			if code != 0 || d.count("POST") != 1 {
				t.Fatalf("exit=%d writes=%d stderr=%q, want 0 and one write", code, d.count("POST"), stderr)
			}
			var got struct{ Outcome, CommitSha, BaseSha, PrUrl string }
			if err := json.Unmarshal(d.bodies[len(d.bodies)-1], &got); err != nil {
				t.Fatal(err)
			}
			if got.Outcome != "handed-off" || got.CommitSha != tc.commit || got.BaseSha != base || got.PrUrl != tc.wantPR {
				t.Errorf("end body = %+v, want handed-off %s on %s with PR url %q", got, tc.commit, base, tc.wantPR)
			}
		})
	}
}

// shotAt writes a screenshot file whose modification time is at.
func shotAt(t *testing.T, at time.Time) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "shot.png")
	if err := os.WriteFile(p, []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
	return p
}

// shotMetrics is a stage-run row's metrics member naming screenshot p.
func shotMetrics(p string) string { return `,"metrics":{"screenshot":` + strconv.Quote(p) + `}` }

func mustProjectKey(t *testing.T, dir string) string {
	t.Helper()
	key, _, err := routedDeps().projectKey(dir)
	if err != nil {
		t.Fatalf("project key: %v", err)
	}
	return key
}

// TestRecordRequestEndLandedNeedsVerify pins the verify half of the
// Request-end guard: every landed end, whatever its range touches, needs the
// request's latest flow.verify run ended completed.
func TestRecordRequestEndLandedNeedsVerify(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	fx := newRequestFixture(t)
	base := fx.head()
	docs := fx.commit(t, "docs/a.md", true)
	ui := fx.commit(t, "web/x.ts", true)

	d := &requestDaemon{runs: "[]"}
	srv := newInProc(d.handler(t))
	end := func(commit, from string) (int, string) {
		t.Helper()
		d.reset()
		fx.stamp(t, commit)
		code, _, stderr := runRequest(srv.URL, fx.peer, env, "end", "-change", fx.name, "-n", "3", "-outcome", "landed", "-commit", commit, "-base", from)
		return code, stderr
	}
	row := func(stage string, id int, started, ended, outcome string) string {
		return fmt.Sprintf(`{"stageRunId":%d,"command":"/flow-interactive","stage":%q,"request":3,"startedAt":%q,"endedAt":%q,"outcome":%q}`, id, stage, started, ended, outcome)
	}
	verify := func(outcome string) string {
		return row("flow.verify", 1, "2026-10-30T10:00:00Z", "2026-10-30T10:01:00Z", outcome)
	}
	refused := func(t *testing.T, runs string) {
		t.Helper()
		d.runs = runs
		code, stderr := end(docs, base)
		if code != 1 || !strings.Contains(stderr, "flow.verify") {
			t.Errorf("exit=%d stderr=%q, want 1 naming flow.verify", code, stderr)
		}
		if n := d.count("POST"); n != 0 {
			t.Errorf("a refused end reached the daemon with %d write(s)", n)
		}
	}
	t.Run("a non-ui range with no verify run", func(t *testing.T) { refused(t, "[]") })
	t.Run("a latest verify failed", func(t *testing.T) {
		refused(t, "["+verify("completed")+","+row("flow.verify", 2, "2026-10-30T10:05:00Z", "2026-10-30T10:06:00Z", "failed")+"]")
	})
	t.Run("a completed verify", func(t *testing.T) {
		shot := shotMetrics(shotAt(t, time.Date(2026, 10, 30, 10, 0, 30, 0, time.UTC)))
		d.runs = "[" + strings.TrimSuffix(verify("completed"), "}") + shot + "}]"
		for _, from := range [][2]string{{docs, base}, {ui, docs}} {
			if code, stderr := end(from[0], from[1]); code != 0 {
				t.Fatalf("exit=%d stderr=%q, want 0", code, stderr)
			}
			if n := d.count("POST"); n != 1 {
				t.Errorf("writes = %d, want 1", n)
			}
		}
	})
}

// TestRecordRequestEndRefusesChainedUICheck pins the evidence half of the
// Request-end guard (kan-1081 self-review, F1): a completed UI check counts
// only with a -screenshot naming a file modified inside its run — an 11 s
// run carrying none, the sleep-padded mark, is refused.
func TestRecordRequestEndRefusesChainedUICheck(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	fx := newRequestFixture(t)
	docs := fx.commit(t, "docs/a.md", true)
	ui := fx.commit(t, "web/x.ts", true)
	fx.stamp(t, ui)

	d := &requestDaemon{}
	srv := newInProc(d.handler(t))
	started := time.Date(2026, 10, 30, 10, 2, 0, 0, time.UTC)
	ended := started.Add(11 * time.Second)
	end := func(metrics string) (int, string) {
		t.Helper()
		d.reset()
		d.runs = `[{"stageRunId":2,"command":"/flow-interactive","stage":"flow.verify","request":3,"startedAt":"` + started.Format(time.RFC3339Nano) + `","endedAt":"` + ended.Format(time.RFC3339Nano) + `","outcome":"completed"` + metrics + `}]`
		code, _, stderr := runRequest(srv.URL, fx.peer, env, "end", "-change", fx.name, "-n", "3", "-outcome", "landed", "-commit", ui, "-base", docs)
		return code, stderr
	}
	refused := func(t *testing.T, code int, stderr, want string) {
		t.Helper()
		if code != 1 || !strings.Contains(stderr, want) || d.count("POST") != 0 {
			t.Errorf("exit=%d writes=%d stderr=%q, want 1 naming %q", code, d.count("POST"), stderr, want)
		}
	}
	t.Run("no screenshot", func(t *testing.T) {
		code, stderr := end("")
		refused(t, code, stderr, "-screenshot")
	})
	t.Run("missing file", func(t *testing.T) {
		code, stderr := end(shotMetrics(filepath.Join(t.TempDir(), "gone.png")))
		refused(t, code, stderr, "gone.png")
	})
	t.Run("stale screenshot", func(t *testing.T) {
		code, stderr := end(shotMetrics(shotAt(t, started.Add(-time.Minute))))
		refused(t, code, stderr, "outside its run")
	})
	t.Run("inside the run", func(t *testing.T) {
		if code, stderr := end(shotMetrics(shotAt(t, started.Add(5*time.Second)))); code != 0 || d.count("POST") != 1 {
			t.Errorf("exit=%d writes=%d stderr=%q, want 0 and one write", code, d.count("POST"), stderr)
		}
	})
}

// TestRecordRequestEndNeedsLintGreen pins the lint half of the Request-end
// guard (kan-1081 self-review, F1): a landed end needs -commit to be the sha
// a green lint list stamped in flow-lint-green, unless the project declares
// no lint list.
func TestRecordRequestEndNeedsLintGreen(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	fx := newRequestFixture(t)
	base := fx.head()
	docs := fx.commit(t, "docs/a.md", true)

	d := &requestDaemon{runs: `[{"stageRunId":99,"command":"/flow-interactive","stage":"flow.verify","request":3,"startedAt":"2026-10-30T09:00:00Z","outcome":"completed"}]`}
	srv := newInProc(d.handler(t))
	end := func() (int, string) {
		t.Helper()
		d.reset()
		code, _, stderr := runRequest(srv.URL, fx.peer, env, "end", "-change", fx.name, "-n", "3", "-outcome", "landed", "-commit", docs, "-base", base)
		return code, stderr
	}
	t.Run("no stamp", func(t *testing.T) {
		if code, stderr := end(); code != 1 || !strings.Contains(stderr, "flow-lint-green") || d.count("POST") != 0 {
			t.Errorf("exit=%d writes=%d stderr=%q, want 1 naming flow-lint-green", code, d.count("POST"), stderr)
		}
	})
	t.Run("another sha", func(t *testing.T) {
		fx.stamp(t, base)
		if code, stderr := end(); code != 1 || d.count("POST") != 0 {
			t.Errorf("exit=%d writes=%d stderr=%q, want 1", code, d.count("POST"), stderr)
		}
	})
	t.Run("the commit", func(t *testing.T) {
		fx.stamp(t, docs)
		if code, stderr := end(); code != 0 || d.count("POST") != 1 {
			t.Errorf("exit=%d writes=%d stderr=%q, want 0 and one write", code, d.count("POST"), stderr)
		}
	})
	t.Run("broken settings", func(t *testing.T) {
		for _, c := range [][3]string{
			{"project.yaml", "\"no\\epe\": 1\n", "line 1: unknown key `no\\x1bpe`"},
			{"project.md", "## lint\n", ".flow/project.md is no longer read — merge the base branch"},
		} {
			fx := newRequestFixture(t)
			base := fx.head()
			docs := fx.commit(t, "docs/a.md", true)
			fx.stamp(t, docs)
			if err := os.Remove(filepath.Join(fx.peer, ".flow/project.yaml")); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, filepath.Join(fx.peer, ".flow", c[0]), c[1])
			d.reset()
			code, _, stderr := runRequest(srv.URL, fx.peer, env, "end", "-change", fx.name, "-n", "3", "-outcome", "landed", "-commit", docs, "-base", base)
			if code != 1 || !strings.Contains(stderr, c[2]) || d.count("POST") != 0 {
				t.Errorf("%s: exit=%d writes=%d stderr=%q, want 1 naming %q", c[0], code, d.count("POST"), stderr, c[2])
			}
		}
	})
	t.Run("undeclared lint", func(t *testing.T) {
		fx := newRequestFixture(t)
		fx.writeProject(t, noLintSettings)
		base := fx.head()
		docs := fx.commit(t, "docs/a.md", true)
		d.reset()
		code, _, stderr := runRequest(srv.URL, fx.peer, env, "end", "-change", fx.name, "-n", "3", "-outcome", "landed", "-commit", docs, "-base", base)
		if code != 0 || d.count("POST") != 1 {
			t.Errorf("exit=%d writes=%d stderr=%q, want 0 and one write", code, d.count("POST"), stderr)
		}
	})
}

// TestRecordRequestEndRefusesScratchDir pins the Request-end guard's
// .flow/changes/ check (kan-1080 self-review, F3): a landed end is refused
// while the session checkout does not ignore .flow/changes/, or while -commit
// tracks a path under it, before the store is written.
func TestRecordRequestEndRefusesScratchDir(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	d := &requestDaemon{runs: `[{"stageRunId":99,"command":"/flow-interactive","stage":"flow.verify","request":3,"startedAt":"2026-10-30T09:00:00Z","outcome":"completed"}]`}
	srv := newInProc(d.handler(t))
	end := func(fx *requestFixture, commit, base string) (int, string) {
		t.Helper()
		d.reset()
		fx.stamp(t, commit)
		code, _, stderr := runRequest(srv.URL, fx.peer, env, "end", "-change", fx.name, "-n", "3", "-outcome", "landed", "-commit", commit, "-base", base)
		if code == 1 && d.count("POST") != 0 {
			t.Errorf("a refused end reached the daemon")
		}
		return code, stderr
	}

	t.Run("not ignored", func(t *testing.T) {
		fx := newRequestFixture(t)
		base := fx.head()
		fx.unignore(t)
		commit := fx.commit(t, "docs/a.md", true)
		if code, stderr := end(fx, commit, base); code != 1 || !strings.Contains(stderr, ".flow/changes/ is not gitignored") {
			t.Errorf("exit=%d stderr=%q, want 1 naming the missing ignore", code, stderr)
		}
	})
	t.Run("tracked at commit", func(t *testing.T) {
		fx := newRequestFixture(t)
		base := fx.head()
		path := ".flow/changes/" + fx.name + "/edit.py"
		commit := fx.commit(t, path, true)
		if code, stderr := end(fx, commit, base); code != 1 || !strings.Contains(stderr, "tracks .flow/changes/"+fx.name+"/edit.py") {
			t.Errorf("exit=%d stderr=%q, want 1 naming the tracked path", code, stderr)
		}
	})
	t.Run("ignored and untracked", func(t *testing.T) {
		fx := newRequestFixture(t)
		base := fx.head()
		commit := fx.commit(t, "docs/a.md", true)
		if code, stderr := end(fx, commit, base); code != 0 {
			t.Errorf("exit=%d stderr=%q, want 0", code, stderr)
		}
	})
}

// TestRecordRequestEndPrefersRequestWorktree pins the Request-end guard's
// checkout choice under parallel executors: request n's landing is checked
// in the linked worktree on branch <name>-r<n>, which holds scratch but no
// session marker, while the scratch ignore check runs in the session's
// worktree; without a request worktree, the session's is checked.
func TestRecordRequestEndPrefersRequestWorktree(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	fx := newRequestFixture(t)
	base := fx.head()
	docs := fx.commit(t, "docs/a.md", true)
	fx.repo.checkout(fx.peer, "main")
	root := filepath.Dir(fx.peer)
	parallel := fx.addWorktree(t, filepath.Join(root, "a"), fx.name+"-r3")
	session := fx.addWorktree(t, filepath.Join(root, "b"), fx.name)
	if err := os.Rename(fx.marker(fx.peer), fx.marker(session)); err != nil {
		t.Fatal(err)
	}
	stamp := func(wt, sha string) {
		t.Helper()
		writeTestFile(t, filepath.Join(fx.peer, ".git", "worktrees", filepath.Base(wt), "flow-lint-green"), sha+"\n")
	}

	d := &requestDaemon{runs: `[{"stageRunId":99,"command":"/flow-interactive","stage":"flow.verify","request":3,"startedAt":"2026-10-30T09:00:00Z","outcome":"completed"},{"stageRunId":98,"command":"/flow-interactive","stage":"flow.verify","request":4,"startedAt":"2026-10-30T09:00:00Z","outcome":"completed"}]`}
	srv := newInProc(d.handler(t))
	end := func(n string) (int, string) {
		t.Helper()
		d.reset()
		code, _, stderr := runRequest(srv.URL, fx.peer, env, "end", "-change", fx.name, "-n", n, "-outcome", "landed", "-commit", docs, "-base", base)
		return code, stderr
	}
	stamp(session, docs)
	stamp(parallel, base)
	if code, stderr := end("3"); code != 1 || !strings.Contains(stderr, "flow-lint-green") || d.count("POST") != 0 {
		t.Errorf("stamp in session only: exit=%d writes=%d stderr=%q, want 1 naming flow-lint-green", code, d.count("POST"), stderr)
	}
	if code, stderr := end("4"); code != 0 || d.count("POST") != 1 {
		t.Errorf("no -r4 worktree: exit=%d writes=%d stderr=%q, want 0 from the session worktree", code, d.count("POST"), stderr)
	}
	stamp(session, base)
	stamp(parallel, docs)
	if code, stderr := end("3"); code != 0 || d.count("POST") != 1 {
		t.Errorf("stamp in -r3: exit=%d writes=%d stderr=%q, want 0 and one write", code, d.count("POST"), stderr)
	}

	// The ignore check reads the session's checkout, not the request's.
	fx.repo.fail(parallel, 1, "", "check-ignore", "-q", "--no-index", ".flow/changes/")
	if code, stderr := end("3"); code != 0 || d.count("POST") != 1 {
		t.Errorf("scratch not ignored in -r3: exit=%d writes=%d stderr=%q, want 0 and one write", code, d.count("POST"), stderr)
	}
	fx.repo.fail(session, 1, "", "check-ignore", "-q", "--no-index", ".flow/changes/")
	if code, stderr := end("3"); code != 1 || !strings.Contains(stderr, "/b — add it to the project's root .gitignore") || d.count("POST") != 0 {
		t.Errorf("scratch not ignored in the session: exit=%d writes=%d stderr=%q, want 1 naming the session", code, d.count("POST"), stderr)
	}
}

// TestRecordRequestEndReadsTheChangesProject pins a request landed in
// another repository: -C names that repository's worktree, whose project key
// differs from the one flowd knows the change under, and the end reads the
// request's verify runs and writes the end under the change's own project.
func TestRecordRequestEndReadsTheChangesProject(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	fx := newRequestFixture(t)
	base := fx.head()
	docs := fx.commit(t, "docs/a.md", true)
	fx.stamp(t, docs)

	const owner = "session-project"
	d := &requestDaemon{owner: owner, runs: `[{"stageRunId":1,"command":"/flow-interactive","stage":"flow.verify","request":3,"startedAt":"2026-10-30T09:00:00Z","outcome":"completed"}]`}
	srv := newInProc(d.handler(t))
	code, _, stderr := runRequest(srv.URL, fx.peer, env, "end", "-change", fx.name, "-n", "3", "-outcome", "landed", "-commit", docs, "-base", base)
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q, want 0", code, stderr)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for i, c := range d.calls {
		switch {
		case strings.HasPrefix(c, "GET /api/v1/stage-runs") && d.queries[i] != owner:
			t.Errorf("verify read under project %q, want %q", d.queries[i], owner)
		case strings.HasPrefix(c, "POST ") && c != "POST /api/v1/records/"+owner+"/"+fx.name+"/requests/end":
			t.Errorf("end written to %s, want under project %q", c, owner)
		}
	}
}

// TestRecordRequestEndRefusesAnUnresolvedOtherRepository pins the dead-store
// half of a request landed in another repository: with flowd unreachable the
// change's project cannot be resolved, so the end fails loudly with exit 1
// and nothing is written anywhere.
func TestRecordRequestEndRefusesAnUnresolvedOtherRepository(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	fx := newRequestFixture(t)
	base := fx.head()
	docs := fx.commit(t, "docs/a.md", true)
	fx.stamp(t, docs)
	fx.repo.checkout(fx.peer, fx.name+"-rec")

	code, _, stderr := runRequest(deadPortAddr(t), fx.peer, env, "end", "-change", fx.name, "-n", "3", "-outcome", "landed", "-commit", docs, "-base", base)
	if code != 1 || !strings.Contains(stderr, "flowd unreachable") {
		t.Fatalf("exit=%d stderr=%q, want 1 with the flowd-unreachable line", code, stderr)
	}
}

// TestRecordRequestEndLandsInAnotherRepository pins a request whose work
// landed in another repository, whose checkout holds scratch but no session marker:
// -C names that repository's checkout, which the gate checks in place of the
// session's, without the ignore check.
func TestRecordRequestEndLandsInAnotherRepository(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	fx := newRequestFixture(t)
	if err := os.Remove(fx.marker(fx.peer)); err != nil {
		t.Fatal(err)
	}
	fx.unignore(t)
	base := fx.head()
	docs := fx.commit(t, "docs/a.md", true)
	fx.stamp(t, docs)

	const owner = "session-project"
	d := &requestDaemon{owner: owner, runs: `[{"stageRunId":1,"command":"/flow-interactive","stage":"flow.verify","request":3,"startedAt":"2026-10-30T09:00:00Z","outcome":"completed"}]`}
	srv := newInProc(d.handler(t))
	code, _, stderr := runRequest(srv.URL, fx.peer, env, "end", "-change", fx.name, "-n", "3", "-outcome", "landed", "-commit", docs, "-base", base)
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q, want 0", code, stderr)
	}
	if d.count("POST /api/v1/records/"+owner+"/"+fx.name+"/requests/end") != 1 {
		t.Errorf("calls %v, want the end written under %q", d.calls, owner)
	}
	// That repository's request worktree holds the request's panel reports.
	parallel := fx.addWorktree(t, filepath.Join(filepath.Dir(fx.peer), "a"), fx.name+"-r3")
	report := filepath.Join(changeRoot(parallel, fx.name), "panel-report-4-primary.md")
	writeTestFile(t, report, "Critical: 0\nImportant: 1\nMinor: 0\n")
	if code, _, stderr := runRequest(srv.URL, fx.peer, env, "end", "-change", fx.name, "-n", "3", "-outcome", "landed", "-commit", docs, "-base", base); code != 1 || !strings.Contains(stderr, "panel-4-primary reported 1 finding(s)") {
		t.Errorf("unrecorded finding in -r3: exit=%d stderr=%q, want 1 naming panel-4-primary", code, stderr)
	}
	if err := os.Remove(report); err != nil {
		t.Fatal(err)
	}
	// The same checkout as the change's own project is no other repository: refused.
	d.owner = ""
	if code, _, _ := runRequest(srv.URL, fx.peer, env, "end", "-change", fx.name, "-n", "3", "-outcome", "landed", "-commit", docs, "-base", base); code != 1 {
		t.Errorf("same-repo end without scratch: exit=%d, want 1", code)
	}
}

// TestRecordRequestEndRefusesUnrecordedPanelFindings: a landed end is refused
// while a panel report declares more findings than the store holds for its
// round and slot.
func TestRecordRequestEndRefusesUnrecordedPanelFindings(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	fx := newRequestFixture(t)
	base := fx.head()
	docs := fx.commit(t, "docs/a.md", true)
	fx.stamp(t, docs)
	writeTestFile(t, filepath.Join(changeRoot(fx.peer, fx.name), "panel-report-4-primary.md"), "Critical: 0\nImportant: 1\nMinor: 0\n")

	d := &requestDaemon{runs: "[]", record: `{"findings":[]}`}
	srv := newInProc(d.handler(t))
	code, _, stderr := runRequest(srv.URL, fx.peer, env, "end", "-change", fx.name, "-n", "3", "-outcome", "landed", "-commit", docs, "-base", base)
	if code != 1 || !strings.Contains(stderr, "panel-4-primary reported 1 finding(s)") || d.count("POST") != 0 {
		t.Errorf("exit=%d writes=%d stderr=%q, want 1 naming panel-4-primary", code, d.count("POST"), stderr)
	}
}
