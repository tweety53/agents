package gitops

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
	"github.com/tweety53/agents/stats/internal/smoke"
)

// kwFlowBuilt is the real flow CLI, built once from this checkout: step 3's
// `flow state add-worktree` runs against it, never a stand-in, pointed at
// kwStore so it never reaches the dev store.
var kwFlowBuilt = sync.OnceValues(func() (string, error) {
	dir := filepath.Join(guardtest.ExecFixtures.Dir, "flow-cli")
	cmd := exec.Command("go", "build", "-o", dir+"/flow", "./cmd/flow")
	cmd.Dir = "../../.."
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build ./cmd/flow: %v\n%s", err, out)
	}
	return dir, nil
})

// kwFx is one kickoff fixture: a bare origin whose main carries
// .flow/project.md, the project cloned from it, and the environment the shim
// runs under.
type kwFx struct {
	origin, project string
	env             []string
}

const kwName = "kan-1-demo"

// kwNew builds the fixture; projectMD is .flow/project.md on origin's main
// ("" for none). withFlow puts the real flow CLI on PATH.
func kwNew(t *testing.T, projectMD string, withFlow bool) kwFx {
	t.Helper()
	fx := kwNoRepo(t, withFlow)
	guardtest.FixtureRepoWithOrigin(t, fx.project, fx.origin, guardtest.RepoShape{Branch: "main", Commit: "init"})
	var g guardtest.FxGit
	g.Git(fx.project, "config", "user.name", "test")
	g.Git(fx.project, "config", "user.email", "test@example.com")
	// Every project ignores .superpowers/, so kickoff adds no commit; one
	// that does not is TestKickoffWorktreeIgnoresScratch's.
	guardtest.WriteFile(t, fx.project+"/.gitignore", ".flow/sdd/\n.flow/changes/\n")
	if projectMD != "" {
		guardtest.WriteFile(t, fx.project+"/.flow/project.md", projectMD)
	} else {
		guardtest.WriteFile(t, fx.project+"/README.md", "readme\n")
	}
	g.Git(fx.project, "add", "-A")
	g.Git(fx.project, "commit", "-q", "-m", "project")
	g.Git(fx.project, "push", "-q", "origin", "HEAD:main")
	if g.Err != nil {
		t.Fatal(g.Err)
	}
	return fx
}

// kwNoRepo is kwNew's paths and environment with no repository built: the
// fixture of a refusal kickoff makes before it reads any repository.
func kwNoRepo(t *testing.T, withFlow bool) kwFx {
	t.Helper()
	// Physical, as git records a worktree's path.
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fx := kwFx{origin: tmp + "/origin.git", project: tmp + "/project"}
	// PATH without any directory holding a flow binary, so "flow absent"
	// means absent; the real CLI is prepended when asked for.
	var path []string
	if withFlow {
		dir, err := kwFlowBuilt()
		if err != nil {
			t.Fatalf("build flow: %v", err)
		}
		path = append(path, dir)
	}
	// The shim and its guards run git over this PATH (FixtureGitPath).
	gitDir, err := guardtest.FixtureGitDir()
	if err != nil {
		t.Fatal(err)
	}
	path = append(path, gitDir)
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		if _, err := os.Stat(filepath.Join(d, "flow")); err != nil {
			path = append(path, d)
		}
	}
	store := kwStore(t)
	fx.env = append(os.Environ(),
		"PATH="+strings.Join(path, string(filepath.ListSeparator)),
		"FLOW_ADDR="+store, "FLOW_RECORDS_ADDR="+store,
		"FLOW_STATE_DIR="+tmp+"/state",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com")
	return fx
}

// kwStore is a stand-in flowd holding change records in memory: a PUT keeps
// the body under its path, a GET returns it or 404s.
func kwStore(t *testing.T) string {
	t.Helper()
	var mu sync.Mutex
	recs := map[string][]byte{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Flow-Daemon", "flowd/1")
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			recs[r.URL.Path] = b
			_, _ = w.Write(b)
		case http.MethodGet:
			if b, ok := recs[r.URL.Path]; ok {
				_, _ = w.Write(b)
				return
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// flow runs the real CLI under the fixture's environment.
func (fx kwFx) flow(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	dir, err := kwFlowBuilt()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(dir+"/flow", args...)
	cmd.Env, cmd.Stdin = fx.env, strings.NewReader(stdin)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("flow %v: %v", args, err)
	}
	return string(out)
}

// started writes the STARTED record kickoff runs after.
func (fx kwFx) started(t *testing.T) {
	t.Helper()
	fx.flow(t, `{"state":"STARTED","updatedBy":"/flow","worktrees":{}}`, "state", "set", "-C", fx.project, kwName)
}

// run execs the real shim, so its siblings and the flow-guard build are the
// ones production runs.
func (fx kwFx) run(t *testing.T, args ...string) guardtest.GuardResult {
	t.Helper()
	cmd := exec.Command("bash", append([]string{guardtest.GuardShim(t, "kickoff-worktree")}, args...)...)
	cmd.Env = fx.env
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	rc := 0
	if err := cmd.Run(); err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatal(err)
		}
		rc = ee.ExitCode()
	}
	return guardtest.GuardResult{Rc: rc, Stdout: o.String(), Err: e.String(), Out: o.String() + e.String()}
}

func (fx kwFx) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	var g guardtest.FxGit
	out := g.Git(dir, args...)
	if g.Err != nil {
		t.Fatal(g.Err)
	}
	return out
}

const kwSetupMD = "# project\n\n## worktree setup\n\n```bash\ntouch setup-ran\necho second >> setup-ran\n```\n\nTrailing prose, never run.\n"

// Cost: 4.89 s — twelve runs of the real shim, each adding a worktree from a
// real origin, running setup, pushing and recording through the real flow
// CLI; the two refusals made before any repository is read build none.
// smoke: core — kickoff: worktree, branch, setup, push, the STARTED record
func TestKickoffWorktree(t *testing.T) {
	t.Parallel()
	if core.Registry["kickoff-worktree"] == nil {
		t.Fatal("kickoff-worktree is not registered")
	}
	// Built once before the fan-out, so no subtest waits on the build.
	if _, err := kwFlowBuilt(); err != nil {
		t.Fatalf("build flow: %v", err)
	}

	t.Run("fresh branch: add from origin/main, setup, push, persisted", func(t *testing.T) {
		t.Parallel()
		fx := kwNew(t, kwSetupMD, true)
		fx.started(t)
		r := fx.run(t, fx.project, kwName)
		wt := fx.project + "-worktrees/" + kwName
		mb := fx.git(t, fx.origin, "rev-parse", "main")
		if r.Rc != 0 || r.Stdout != "worktree: "+wt+"\nmerge-base: "+mb+"\n" {
			t.Fatalf("rc=%d out=%s", r.Rc, r.Out)
		}
		if b := fx.git(t, wt, "branch", "--show-current"); b != "flow/"+kwName {
			t.Errorf("branch = %q", b)
		}
		if got, err := os.ReadFile(wt + "/setup-ran"); err != nil || string(got) != "second\n" {
			t.Errorf("setup-ran = %q, %v", got, err)
		}
		if tip := fx.git(t, fx.origin, "rev-parse", "flow/"+kwName); tip != mb {
			t.Errorf("remote spectre/%s = %q, want %s", kwName, tip, mb)
		}
		if up := fx.git(t, wt, "rev-parse", "--abbrev-ref", "@{upstream}"); up != "origin/flow/"+kwName {
			t.Errorf("upstream = %q", up)
		}
		if rec := fx.flow(t, "", "state", "get", "-C", fx.project, kwName); !strings.Contains(rec, `"`+wt+`":"`+mb+`"`) ||
			!strings.Contains(rec, `"state":"STARTED"`) {
			t.Errorf("record = %s", rec)
		}
	})

	t.Run("existing remote branch: tracks it, merge base is its tip", func(t *testing.T) {
		t.Parallel()
		fx := kwNew(t, "", true)
		other := t.TempDir() + "/other"
		fx.git(t, "", "clone", "-q", fx.origin, other)
		fx.git(t, other, "config", "user.name", "test")
		fx.git(t, other, "config", "user.email", "test@example.com")
		fx.git(t, other, "commit", "-q", "--allow-empty", "-m", "captured plan")
		fx.git(t, other, "push", "-q", "origin", "HEAD:refs/heads/flow/"+kwName)
		tip := fx.git(t, other, "rev-parse", "HEAD")
		fx.started(t)
		r := fx.run(t, fx.project, kwName)
		wt := fx.project + "-worktrees/" + kwName
		if r.Rc != 0 || r.Stdout != "worktree: "+wt+"\nmerge-base: "+tip+"\n" {
			t.Fatalf("rc=%d out=%s", r.Rc, r.Out)
		}
		if !strings.Contains(r.Err, "no ## worktree setup") {
			t.Errorf("stderr does not say setup was skipped: %s", r.Err)
		}
	})

	t.Run("a failing setup command stops with exit 1, worktree already persisted", func(t *testing.T) {
		t.Parallel()
		fx := kwNew(t, "## worktree setup\n\n```bash\ntouch first-ran\nsh -c 'echo boom; exit 3'\ntouch never-ran\n```\n", true)
		fx.started(t)
		r := fx.run(t, fx.project, kwName)
		wt := fx.project + "-worktrees/" + kwName
		if r.Rc != 1 || !strings.Contains(r.Err, "sh -c 'echo boom; exit 3'") || !strings.Contains(r.Err, "boom") {
			t.Fatalf("rc=%d out=%s", r.Rc, r.Out)
		}
		if _, err := os.Stat(wt + "/first-ran"); err != nil {
			t.Errorf("first command did not run: %v", err)
		}
		if _, err := os.Stat(wt + "/never-ran"); err == nil {
			t.Errorf("a command after the failing one ran")
		}
		if rec := fx.flow(t, "", "state", "get", "-C", fx.project, kwName); !strings.Contains(rec, `"`+wt+`":`) {
			t.Errorf("worktree not persisted: %s", rec)
		}
		var g guardtest.FxGit
		if g.Git(fx.origin, "rev-parse", "-q", "--verify", "flow/"+kwName); g.Err == nil {
			t.Errorf("branch was pushed after a failed setup")
		}
	})

	t.Run("flow absent from PATH: exit 2 before any add", func(t *testing.T) {
		t.Parallel()
		fx := kwNoRepo(t, false)
		r := fx.run(t, fx.project, kwName)
		if r.Rc != 2 || r.Stdout != "" || !strings.Contains(r.Err, "kickoff-worktree: no flow binary on PATH") {
			t.Fatalf("rc=%d out=%s", r.Rc, r.Out)
		}
		if _, err := os.Stat(fx.project + "-worktrees"); err == nil {
			t.Errorf("<project>-worktrees exists: a worktree was added")
		}
	})

	t.Run("no STARTED record: exit 1, worktree and branch rolled back, nothing pushed", func(t *testing.T) {
		t.Parallel()
		fx := kwNew(t, "", true)
		r := fx.run(t, fx.project, kwName)
		if r.Rc != 1 || !strings.Contains(r.Err, "write STARTED before adding a worktree") {
			t.Fatalf("rc=%d out=%s", r.Rc, r.Out)
		}
		var g guardtest.FxGit
		if g.Git(fx.origin, "rev-parse", "-q", "--verify", "flow/"+kwName); g.Err == nil {
			t.Errorf("branch was pushed with nothing persisted")
		}
		if _, err := os.Stat(fx.project + "-worktrees/" + kwName); err == nil {
			t.Errorf("the worktree was left behind")
		}
		if out := g.Git(fx.project, "branch", "--list", "flow/"+kwName); out != "" {
			t.Errorf("branch flow/%s was left behind", kwName)
		}
		// A re-run once STARTED is written succeeds.
		fx.started(t)
		if r := fx.run(t, fx.project, kwName); r.Rc != 0 {
			t.Fatalf("re-run: rc=%d out=%s", r.Rc, r.Out)
		}
	})

	t.Run("named base: add from origin/<base>, base recorded on the branch", func(t *testing.T) {
		t.Parallel()
		fx := kwNew(t, "", true)
		other := t.TempDir() + "/other"
		fx.git(t, "", "clone", "-q", fx.origin, other)
		fx.git(t, other, "commit", "-q", "--allow-empty", "-m", "feature work")
		fx.git(t, other, "push", "-q", "origin", "HEAD:refs/heads/feature/offline-mode")
		tip := fx.git(t, other, "rev-parse", "HEAD")
		fx.started(t)
		r := fx.run(t, fx.project, kwName, "feature/offline-mode")
		wt := fx.project + "-worktrees/" + kwName
		if r.Rc != 0 || r.Stdout != "worktree: "+wt+"\nmerge-base: "+tip+"\n" {
			t.Fatalf("rc=%d out=%s", r.Rc, r.Out)
		}
		if got := fx.git(t, wt, "config", "--get", "branch.flow/"+kwName+".flowBase"); got != "feature/offline-mode" {
			t.Errorf("flowBase = %q", got)
		}
	})

	// kwPushFeature pushes an empty commit to feature/x on fx's origin and
	// returns its tip.
	kwPushFeature := func(t *testing.T, fx kwFx) string {
		t.Helper()
		other := t.TempDir() + "/other"
		fx.git(t, "", "clone", "-q", fx.origin, other)
		fx.git(t, other, "commit", "-q", "--allow-empty", "-m", "feature work")
		fx.git(t, other, "push", "-q", "origin", "HEAD:refs/heads/feature/x")
		return fx.git(t, other, "rev-parse", "HEAD")
	}

	t.Run("named base missing on origin: exit 2, nothing created or pushed", func(t *testing.T) {
		t.Parallel()
		fx := kwNew(t, "", true)
		fx.started(t)
		r := fx.run(t, fx.project, kwName, "feature/nope")
		if r.Rc != 2 || !strings.Contains(r.Err, "kickoff-worktree: origin/feature/nope does not exist") || !strings.Contains(r.Err, "--create-base") {
			t.Fatalf("rc=%d out=%s", r.Rc, r.Out)
		}
		var g guardtest.FxGit
		if g.Git("", "--git-dir", fx.origin, "rev-parse", "-q", "--verify", "refs/heads/feature/nope"); g.Err == nil {
			t.Errorf("feature/nope was created on origin")
		}
		if _, err := os.Stat(fx.project + "-worktrees/" + kwName); err == nil {
			t.Errorf("a worktree was added off a missing base")
		}
	})

	t.Run("--create-base: missing base created from the default branch and recorded", func(t *testing.T) {
		t.Parallel()
		fx := kwNew(t, "", true)
		fx.started(t)
		def := fx.git(t, fx.project, "rev-parse", "origin/HEAD")
		r := fx.run(t, "--create-base", fx.project, kwName, "feature/nope")
		if r.Rc != 0 || !strings.Contains(r.Err, "kickoff-worktree: origin/feature/nope did not exist") {
			t.Fatalf("rc=%d out=%s", r.Rc, r.Out)
		}
		if got := fx.git(t, "", "--git-dir", fx.origin, "rev-parse", "refs/heads/feature/nope"); got != def {
			t.Errorf("origin feature/nope = %q, want %q", got, def)
		}
		wt := fx.project + "-worktrees/" + kwName
		if got := fx.git(t, wt, "config", "--get", "branch.flow/"+kwName+".flowBase"); got != "feature/nope" {
			t.Errorf("flowBase = %q", got)
		}
	})

	t.Run("base carrying a remote prefix: exit 2 naming the bare branch, nothing pushed", func(t *testing.T) {
		t.Parallel()
		fx := kwNew(t, "", true)
		fx.git(t, fx.project, "remote", "add", "upstream", fx.origin)
		fx.started(t)
		for _, c := range []struct{ base, bare string }{{"origin/feature/templates", "feature/templates"}, {"upstream/main", "main"}} {
			r := fx.run(t, "--create-base", fx.project, kwName, c.base)
			if r.Rc != 2 || !strings.Contains(r.Err, "pass the bare branch name "+c.bare) {
				t.Fatalf("%s: rc=%d out=%s", c.base, r.Rc, r.Out)
			}
			var g guardtest.FxGit
			if g.Git("", "--git-dir", fx.origin, "rev-parse", "-q", "--verify", "refs/heads/"+c.base); g.Err == nil {
				t.Errorf("%s was created on origin", c.base)
			}
		}
		if _, err := os.Stat(fx.project + "-worktrees/" + kwName); err == nil {
			t.Errorf("a worktree was added")
		}
	})

	t.Run("base whose first segment names a remote but exists on origin: accepted", func(t *testing.T) {
		t.Parallel()
		fx := kwNew(t, "", true)
		other := t.TempDir() + "/other"
		fx.git(t, "", "clone", "-q", fx.origin, other)
		fx.git(t, other, "commit", "-q", "--allow-empty", "-m", "templates")
		fx.git(t, other, "push", "-q", "origin", "HEAD:refs/heads/feature/templates")
		tip := fx.git(t, other, "rev-parse", "HEAD")
		fx.git(t, fx.project, "remote", "add", "feature", fx.origin)
		fx.started(t)
		r := fx.run(t, fx.project, kwName, "feature/templates")
		wt := fx.project + "-worktrees/" + kwName
		if r.Rc != 0 || r.Stdout != "worktree: "+wt+"\nmerge-base: "+tip+"\n" {
			t.Fatalf("rc=%d out=%s", r.Rc, r.Out)
		}
	})

	t.Run("-C: another repo's worktree joins the existing change record, untracked base", func(t *testing.T) {
		t.Parallel()
		fx := kwNew(t, "", true)
		fx.started(t)
		// A second repository with its own origin and no record of its own; its
		// setup fails, so the branch is never pushed and its upstream is the
		// one the add left.
		fx2 := kwNew(t, "## worktree setup\n\n```bash\nexit 3\n```\n", true)
		fx2.env = fx.env
		tip := kwPushFeature(t, fx2)
		r := fx.run(t, "-C", fx.project, fx2.project, kwName, "feature/x")
		wt := fx2.project + "-worktrees/" + kwName
		if r.Rc != 1 || !strings.Contains(r.Err, "worktree setup command failed") {
			t.Fatalf("rc=%d out=%s", r.Rc, r.Out)
		}
		if rec := fx.flow(t, "", "state", "get", "-C", fx.project, kwName); !strings.Contains(rec, `"`+wt+`":"`+tip+`"`) {
			t.Errorf("record = %s", rec)
		}
		if b := fx.git(t, wt, "branch", "--show-current"); b != "flow/"+kwName {
			t.Errorf("branch = %q", b)
		}
		if got := fx.git(t, wt, "config", "--get", "branch.flow/"+kwName+".flowBase"); got != "feature/x" {
			t.Errorf("flowBase = %q", got)
		}
		var g guardtest.FxGit
		if up := g.Git(wt, "config", "--get", "branch.flow/"+kwName+".merge"); g.Err == nil {
			t.Errorf("flow/%s tracks %q", kwName, up)
		}
	})

	t.Run("pushed branch not on the named base: exit 1, rebase named, nothing added", func(t *testing.T) {
		t.Parallel()
		fx := kwNew(t, "", true)
		kwPushFeature(t, fx)
		fx.git(t, fx.project, "push", "-q", "origin", "main:refs/heads/flow/"+kwName)
		fx.started(t)
		r := fx.run(t, fx.project, kwName, "feature/x")
		if r.Rc != 1 || !strings.Contains(r.Err, "does not descend from origin/feature/x") || !strings.Contains(r.Err, "git rebase --onto origin/feature/x") {
			t.Fatalf("rc=%d out=%s", r.Rc, r.Out)
		}
		if _, err := os.Stat(fx.project + "-worktrees/" + kwName); err == nil {
			t.Errorf("a worktree was added off the wrong base")
		}
	})

	t.Run("usage: exit 2", func(t *testing.T) {
		t.Parallel()
		fx := kwNoRepo(t, true)
		r := fx.run(t, fx.project)
		if r.Rc != 2 || r.Err != "usage: flow-guard kickoff-worktree [-C <dir>] [--create-base] <project> <name> [<base>]\n" {
			t.Fatalf("rc=%d out=%s", r.Rc, r.Out)
		}
	})
}

// TestKickoffWorktreeSiblingLayout pins kickoff on the sibling layout
// (design.md: sibling-worktrees-layout): the worktree is created at
// <parent>/<repo>-worktrees/<name>, outside the repository, nothing is
// written to info/exclude, and the `worktree:` line names that path.
func TestKickoffWorktreeSiblingLayout(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	fx := kwNew(t, "", true)
	fx.started(t)
	exclude := fx.git(t, fx.project, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude")
	before, _ := os.ReadFile(exclude)
	r := fx.run(t, fx.project, kwName)
	wt := filepath.Dir(fx.project) + "/project-worktrees/" + kwName
	if r.Rc != 0 || !strings.HasPrefix(r.Stdout, "worktree: "+wt+"\n") {
		t.Fatalf("rc=%d out=%s", r.Rc, r.Out)
	}
	if b := fx.git(t, wt, "branch", "--show-current"); b != "flow/"+kwName {
		t.Errorf("branch = %q", b)
	}
	if after, _ := os.ReadFile(exclude); string(after) != string(before) {
		t.Errorf("info/exclude changed: %q -> %q", before, after)
	}
	if st := fx.git(t, fx.project, "status", "--porcelain", "--ignored"); st != "" {
		t.Errorf("project status = %q, want clean (the worktree is outside the repository)", st)
	}
}

// A project reached through a symlink gets its worktree beside the physical
// checkout.
func TestKickoffWorktreeSymlinkedProject(t *testing.T) {
	smoke.Heavy(t)
	t.Parallel()
	fx := kwNew(t, "", true)
	fx.started(t)
	link := filepath.Dir(fx.project) + "/link/via"
	guardtest.Mkdir(t, filepath.Dir(link))
	if err := os.Symlink(fx.project, link); err != nil {
		t.Fatal(err)
	}
	r := fx.run(t, link, kwName)
	wt := fx.project + "-worktrees/" + kwName
	if r.Rc != 0 || !strings.HasPrefix(r.Stdout, "worktree: "+wt+"\n") {
		t.Fatalf("rc=%d out=%s", r.Rc, r.Out)
	}
}

// TestKickoffWorktreeIgnoresScratch pins kickoff's ignore-scratch call
// (kan-1081 self-review, F2): in a project that does not ignore
// .superpowers/, the new branch's first commit ignores it, pushed with the
// branch, while the merge base stays the commit the add checked out.
func TestKickoffWorktreeIgnoresScratch(t *testing.T) {
	t.Parallel()
	fx := kwNew(t, "", true)
	other := t.TempDir() + "/other"
	fx.git(t, "", "clone", "-q", fx.origin, other)
	fx.git(t, other, "rm", "-q", ".gitignore")
	fx.git(t, other, "-c", "user.name=test", "-c", "user.email=test@example.com", "commit", "-q", "-m", "drop ignore")
	fx.git(t, other, "push", "-q", "origin", "HEAD:main")
	fx.started(t)
	r := fx.run(t, fx.project, kwName)
	wt := fx.project + "-worktrees/" + kwName
	if r.Rc != 0 {
		t.Fatalf("rc=%d out=%s", r.Rc, r.Out)
	}
	if s := fx.git(t, wt, "log", "-1", "--format=%s"); s != "chore: ignore .flow/ scratch" {
		t.Errorf("HEAD subject = %q", s)
	}
	head := fx.git(t, wt, "rev-parse", "HEAD")
	if tip := fx.git(t, wt, "rev-parse", "origin/flow/"+kwName); tip != head {
		t.Errorf("origin/flow/%s = %s, want HEAD %s", kwName, tip, head)
	}
	if want := "worktree: " + wt + "\nmerge-base: " + fx.git(t, wt, "rev-parse", "HEAD^") + "\n"; r.Stdout != want {
		t.Errorf("stdout = %q, want %q", r.Stdout, want)
	}
}
