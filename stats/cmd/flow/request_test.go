package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/tweety53/agents/stats/internal/smoke"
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
		runs, owner := d.runs, d.owner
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
// .superpowers/sdd/<name>/, with a bare origin whose origin/HEAD is main and
// a .flow/project.md declaring a `## lint` list and `ui paths` `web/**`.
type requestFixture struct {
	peer, name string
	git        func(args ...string) string
}

func newRequestFixture(t *testing.T) requestFixture {
	t.Helper()
	root := t.TempDir()
	peer, origin := filepath.Join(root, "peer"), filepath.Join(root, "origin.git")
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	const name = "interactive-20261030-1000"
	run(root, "init", "-q", "--bare", "-b", "main", origin)
	run(root, "init", "-q", "-b", "main", peer)
	fx := requestFixture{peer: peer, name: name, git: func(args ...string) string { return run(peer, args...) }}
	fx.writeProject(t, fixtureProject)
	if err := os.WriteFile(filepath.Join(peer, ".gitignore"), []byte(".superpowers/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fx.git("add", ".flow", ".gitignore")
	fx.git("commit", "-q", "-m", "base")
	fx.git("remote", "add", "origin", origin)
	fx.git("push", "-q", "origin", "main")
	fx.git("remote", "set-head", "origin", "main")
	fx.git("checkout", "-q", "-b", name)
	if err := os.MkdirAll(filepath.Join(peer, ".superpowers/sdd", name), 0o755); err != nil {
		t.Fatal(err)
	}
	return fx
}

// fixtureProject is the fixture's .flow/project.md body.
const fixtureProject = "## lint\n\n```bash\ntrue\n```\n\n## visual verification\n\n| Setting | Value |\n|---------|-------|\n| `ui paths` | `web/**` |\n"

// stamp writes sha as the peer's flow-lint-green, as a green lint list does.
func (fx requestFixture) stamp(t *testing.T, sha string) {
	t.Helper()
	if err := os.WriteFile(fx.git("rev-parse", "--path-format=absolute", "--git-path", "flow-lint-green"), []byte(sha+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (fx requestFixture) writeProject(t *testing.T, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(fx.peer, ".flow"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fx.peer, ".flow/project.md"), []byte("# p\n\n"+body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// commit commits path on the session branch and, when push, lands it on
// origin/main; it returns the full sha.
func (fx requestFixture) commit(t *testing.T, path string, push bool) string {
	t.Helper()
	full := filepath.Join(fx.peer, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(path+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fx.git("add", path)
	fx.git("commit", "-q", "-m", "feat: "+path)
	if push {
		fx.git("push", "-q", "origin", fx.name+":main")
		fx.git("fetch", "-q", "origin")
	}
	return fx.git("rev-parse", "HEAD")
}

func runRequest(addr, dir string, env testEnv, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	full := append([]string{"record", "request", args[0], "-addr", addr, "-timeout", "2s", "-C", dir}, args[1:]...)
	code := run(context.Background(), full, env.get, strings.NewReader(""), &stdout, &stderr)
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
	srv := httptest.NewServer(d.handler(t))
	defer srv.Close()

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
	smoke.Heavy(t)
	t.Parallel()
	env := newTestEnv(t)
	fx := newRequestFixture(t)
	base := fx.git("rev-parse", "HEAD")
	docs := fx.commit(t, "docs/a.md", true)
	ui := fx.commit(t, "web/x.ts", true)
	unpushed := fx.commit(t, "docs/b.md", false)

	d := &requestDaemon{runs: "[]"}
	srv := httptest.NewServer(d.handler(t))
	defer srv.Close()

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
		fx.writeProject(t, "## lint\n")
		defer fx.writeProject(t, fixtureProject)
		d.runs = runs("completed")
		if code, stderr := end(ui, docs); code != 0 {
			t.Errorf("exit=%d stderr=%q, want 0", code, stderr)
		}
	})
	t.Run("an empty ui paths", func(t *testing.T) {
		fx.writeProject(t, "## visual verification\n\n| Setting | Value |\n|---------|-------|\n| `ui paths` | |\n")
		defer fx.writeProject(t, fixtureProject)
		code, stderr := end(ui, docs)
		refused(t, code, stderr, "`ui paths` is absent or empty")
	})
	t.Run("no checkout carrying the change", func(t *testing.T) {
		d.reset()
		code, _, stderr := runRequest(srv.URL, fx.peer, env, "end", "-change", "interactive-other", "-n", "1", "-outcome", "landed", "-commit", docs, "-base", base)
		refused(t, code, stderr, ".superpowers/sdd/interactive-other")
	})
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
	key, _, err := fallback.ProjectKey(dir)
	if err != nil {
		t.Fatalf("project key: %v", err)
	}
	return key
}

// TestRecordRequestEndLandedNeedsVerify pins the verify half of the
// Request-end guard: every landed end, whatever its range touches, needs the
// request's latest flow.verify run ended completed.
func TestRecordRequestEndLandedNeedsVerify(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	env := newTestEnv(t)
	fx := newRequestFixture(t)
	base := fx.git("rev-parse", "HEAD")
	docs := fx.commit(t, "docs/a.md", true)
	ui := fx.commit(t, "web/x.ts", true)

	d := &requestDaemon{runs: "[]"}
	srv := httptest.NewServer(d.handler(t))
	defer srv.Close()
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
	smoke.Heavy(t)
	t.Parallel()
	env := newTestEnv(t)
	fx := newRequestFixture(t)
	docs := fx.commit(t, "docs/a.md", true)
	ui := fx.commit(t, "web/x.ts", true)
	fx.stamp(t, ui)

	d := &requestDaemon{}
	srv := httptest.NewServer(d.handler(t))
	defer srv.Close()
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
	smoke.Heavy(t)
	t.Parallel()
	env := newTestEnv(t)
	fx := newRequestFixture(t)
	base := fx.git("rev-parse", "HEAD")
	docs := fx.commit(t, "docs/a.md", true)

	d := &requestDaemon{runs: `[{"stageRunId":99,"command":"/flow-interactive","stage":"flow.verify","request":3,"startedAt":"2026-10-30T09:00:00Z","outcome":"completed"}]`}
	srv := httptest.NewServer(d.handler(t))
	defer srv.Close()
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
	t.Run("undeclared lint", func(t *testing.T) {
		// project-get reads HEAD's .flow/project.md, so the lint-less
		// project is committed and landed before the request's commit.
		fx := newRequestFixture(t)
		fx.writeProject(t, "## visual verification\n\n| Setting | Value |\n|---------|-------|\n| `ui paths` | `web/**` |\n")
		fx.git("commit", "-q", "-am", "chore: no lint list")
		base := fx.git("rev-parse", "HEAD")
		docs := fx.commit(t, "docs/a.md", true)
		d.reset()
		code, _, stderr := runRequest(srv.URL, fx.peer, env, "end", "-change", fx.name, "-n", "3", "-outcome", "landed", "-commit", docs, "-base", base)
		if code != 0 || d.count("POST") != 1 {
			t.Errorf("exit=%d writes=%d stderr=%q, want 0 and one write", code, d.count("POST"), stderr)
		}
	})
}

// TestRecordRequestEndRefusesSuperpowers pins the Request-end guard's
// .superpowers/ check (kan-1080 self-review, F3): a landed end is refused
// while the session checkout does not ignore .superpowers/, or while -commit
// tracks a path under it, before the store is written.
func TestRecordRequestEndRefusesSuperpowers(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	env := newTestEnv(t)
	d := &requestDaemon{runs: `[{"stageRunId":99,"command":"/flow-interactive","stage":"flow.verify","request":3,"startedAt":"2026-10-30T09:00:00Z","outcome":"completed"}]`}
	srv := httptest.NewServer(d.handler(t))
	defer srv.Close()
	end := func(fx requestFixture, commit, base string) (int, string) {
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
		base := fx.git("rev-parse", "HEAD")
		fx.git("rm", "-q", ".gitignore")
		fx.git("commit", "-q", "-m", "chore: drop ignore")
		commit := fx.commit(t, "docs/a.md", true)
		if code, stderr := end(fx, commit, base); code != 1 || !strings.Contains(stderr, ".superpowers/ is not gitignored") {
			t.Errorf("exit=%d stderr=%q, want 1 naming the missing ignore", code, stderr)
		}
	})
	t.Run("tracked at commit", func(t *testing.T) {
		fx := newRequestFixture(t)
		base := fx.git("rev-parse", "HEAD")
		path := ".superpowers/sdd/" + fx.name + "/edit.py"
		if err := os.WriteFile(filepath.Join(fx.peer, path), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		fx.git("add", "-f", path)
		fx.git("commit", "-q", "-m", "feat: edit script")
		fx.git("push", "-q", "origin", fx.name+":main")
		fx.git("fetch", "-q", "origin")
		commit := fx.git("rev-parse", "HEAD")
		if code, stderr := end(fx, commit, base); code != 1 || !strings.Contains(stderr, "tracks .superpowers/sdd/"+fx.name+"/edit.py") {
			t.Errorf("exit=%d stderr=%q, want 1 naming the tracked path", code, stderr)
		}
	})
	t.Run("ignored and untracked", func(t *testing.T) {
		fx := newRequestFixture(t)
		base := fx.git("rev-parse", "HEAD")
		commit := fx.commit(t, "docs/a.md", true)
		if code, stderr := end(fx, commit, base); code != 0 {
			t.Errorf("exit=%d stderr=%q, want 0", code, stderr)
		}
	})
}

// TestRecordRequestEndPrefersRequestWorktree pins the Request-end guard's
// checkout choice under parallel executors: request n's landing is checked
// in the linked worktree on branch <name>-r<n> when one carries the change,
// even though the session worktree <name> is listed first; without one, the
// first carrying linked worktree is checked as before.
func TestRecordRequestEndPrefersRequestWorktree(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	env := newTestEnv(t)
	fx := newRequestFixture(t)
	base := fx.git("rev-parse", "HEAD")
	docs := fx.commit(t, "docs/a.md", true)
	fx.git("checkout", "-q", "main")
	root := filepath.Dir(fx.peer)
	session, parallel := filepath.Join(root, "a"), filepath.Join(root, "b")
	fx.git("worktree", "add", "-q", session, fx.name)
	fx.git("worktree", "add", "-q", "-b", fx.name+"-r3", parallel, docs)
	for _, wt := range []string{session, parallel} {
		if err := os.MkdirAll(filepath.Join(wt, ".superpowers/sdd", fx.name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stamp := func(wt, sha string) {
		t.Helper()
		out, err := exec.Command("git", "-C", wt, "rev-parse", "--path-format=absolute", "--git-path", "flow-lint-green").Output()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(strings.TrimSpace(string(out)), []byte(sha+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	d := &requestDaemon{runs: `[{"stageRunId":99,"command":"/flow-interactive","stage":"flow.verify","request":3,"startedAt":"2026-10-30T09:00:00Z","outcome":"completed"},{"stageRunId":98,"command":"/flow-interactive","stage":"flow.verify","request":4,"startedAt":"2026-10-30T09:00:00Z","outcome":"completed"}]`}
	srv := httptest.NewServer(d.handler(t))
	defer srv.Close()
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
}

// TestRecordRequestEndReadsTheChangesProject pins a request landed in
// another repository: -C names that repository's worktree, whose project key
// differs from the one flowd knows the change under, and the end reads the
// request's verify runs and writes the end under the change's own project.
func TestRecordRequestEndReadsTheChangesProject(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	env := newTestEnv(t)
	fx := newRequestFixture(t)
	base := fx.git("rev-parse", "HEAD")
	docs := fx.commit(t, "docs/a.md", true)
	fx.stamp(t, docs)

	const owner = "session-project"
	d := &requestDaemon{owner: owner, runs: `[{"stageRunId":1,"command":"/flow-interactive","stage":"flow.verify","request":3,"startedAt":"2026-10-30T09:00:00Z","outcome":"completed"}]`}
	srv := httptest.NewServer(d.handler(t))
	defer srv.Close()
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
	smoke.Heavy(t)
	t.Parallel()
	env := newTestEnv(t)
	fx := newRequestFixture(t)
	base := fx.git("rev-parse", "HEAD")
	docs := fx.commit(t, "docs/a.md", true)
	fx.stamp(t, docs)
	fx.git("branch", "-q", "-m", fx.name, fx.name+"-rec")

	code, _, stderr := runRequest(deadPortAddr(t), fx.peer, env, "end", "-change", fx.name, "-n", "3", "-outcome", "landed", "-commit", docs, "-base", base)
	if code != 1 || !strings.Contains(stderr, "flowd unreachable") {
		t.Fatalf("exit=%d stderr=%q, want 1 with the flowd-unreachable line", code, stderr)
	}
}

// TestRecordRequestEndLandsInAnotherRepository pins a request whose work
// landed in another repository that carries none of the session's scratch:
// -C names that repository's checkout, which the gate checks in place of the
// session's, without the .superpowers/ checks.
func TestRecordRequestEndLandsInAnotherRepository(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	env := newTestEnv(t)
	fx := newRequestFixture(t)
	if err := os.RemoveAll(filepath.Join(fx.peer, ".superpowers")); err != nil {
		t.Fatal(err)
	}
	fx.git("rm", "-q", ".gitignore")
	fx.git("commit", "-q", "-m", "no scratch ignore")
	fx.git("push", "-q", "origin", fx.name+":main")
	base := fx.git("rev-parse", "HEAD")
	docs := fx.commit(t, "docs/a.md", true)
	fx.stamp(t, docs)

	const owner = "session-project"
	d := &requestDaemon{owner: owner, runs: `[{"stageRunId":1,"command":"/flow-interactive","stage":"flow.verify","request":3,"startedAt":"2026-10-30T09:00:00Z","outcome":"completed"}]`}
	srv := httptest.NewServer(d.handler(t))
	defer srv.Close()
	code, _, stderr := runRequest(srv.URL, fx.peer, env, "end", "-change", fx.name, "-n", "3", "-outcome", "landed", "-commit", docs, "-base", base)
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q, want 0", code, stderr)
	}
	if d.count("POST /api/v1/records/"+owner+"/"+fx.name+"/requests/end") != 1 {
		t.Errorf("calls %v, want the end written under %q", d.calls, owner)
	}
	// The same checkout as the change's own project is no other repository: refused.
	d.owner = ""
	if code, _, _ := runRequest(srv.URL, fx.peer, env, "end", "-change", fx.name, "-n", "3", "-outcome", "landed", "-commit", docs, "-base", base); code != 1 {
		t.Errorf("same-repo end without scratch: exit=%d, want 1", code)
	}
}
