//go:build integration

package integrate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/gitops"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// landFlow is the fixture's fake flow CLI: the change record in the file
// state, stage marks accepted, no findings. Any other verb fails the call.
func landFlow(state string) func(core.Env, []string, io.Reader, io.Writer, io.Writer) int {
	return func(_ core.Env, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
		var err error
		switch verb := strings.Join(args[:2], " "); verb {
		case "state get":
			var b []byte
			b, err = os.ReadFile(state)
			_, _ = stdout.Write(b)
		case "state set":
			var b []byte
			if b, err = io.ReadAll(stdin); err == nil {
				err = os.WriteFile(state, b, 0o644)
			}
		case "stage begin", "stage end":
		case "record findings":
			_, _ = io.WriteString(stdout, "[]\n")
		default:
			err = errors.New("unknown flow verb: " + verb)
		}
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		return 0
	}
}

// TestIntegrateChangeLandMergeAndPush is the integrate/land critical path on
// real git: prepare and commit a change spanning two repositories, then land
// it on the merge-and-push route into each bare origin.
func TestIntegrateChangeLandMergeAndPush(t *testing.T) {
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			vars[k] = v
		}
	}
	for k, v := range map[string]string{
		"HOME": work + "/home", "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "Test", "GIT_AUTHOR_EMAIL": "test@example.invalid",
		"GIT_COMMITTER_NAME": "Test", "GIT_COMMITTER_EMAIL": "test@example.invalid",
		"FLOW_GUARD_TELEMETRY": "off",
	} {
		vars[k] = v
	}
	var environ []string
	for k, v := range vars {
		environ = append(environ, k+"="+v)
	}
	g := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir, cmd.Env = dir, environ
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(p, s string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), mode); err != nil {
			t.Fatal(err)
		}
	}

	worktrees := map[string]string{}
	for _, r := range []string{"a", "b"} {
		main, origin, wt := work+"/"+r, work+"/"+r+"-origin.git", work+"/"+r+"-worktrees/demo"
		g(work, "init", "-q", "--bare", "-b", "main", origin)
		g(work, "init", "-q", "-b", "main", main)
		write(main+"/base.txt", "base\n", 0o644)
		write(main+"/.flow/project.yaml", "lint:\n  commands: |\n    test -f work-"+r+".txt\n", 0o644)
		write(main+"/.gitignore", ".flow/changes/\n", 0o644)
		g(main, "add", "-A")
		g(main, "commit", "-qm", "base")
		g(main, "remote", "add", "origin", origin)
		g(main, "push", "-q", "-u", "origin", "main")
		g(main, "remote", "set-head", "origin", "main")
		g(main, "worktree", "add", "-q", "-b", "flow/demo", wt, "main")
		write(wt+"/work-"+r+".txt", "work in "+r+"\n", 0o644)
		g(wt, "add", "-A")
		g(wt, "commit", "-qm", "feat("+r+"): task 1", "-m", "Task-Id: 1")
		worktrees[wt] = g(main, "rev-parse", "main")
	}
	c := work + "/a-worktrees/demo/.flow/changes/demo"
	write(c+"/tasks.md", "# Tasks\n\n- [x] 1. Do the work\n", 0o644)
	rec, _ := json.Marshal(map[string]any{"state": "IN_PROGRESS", "branch": "flow/demo", "worktrees": worktrees,
		"jiraIssue": "KAN-1", "prUrl": nil, "updatedBy": "/flow"})
	write(work+"/state.json", string(rec)+"\n", 0o644)

	env := core.Env{
		Getenv:    func(k string) string { return vars[k] },
		LookupEnv: func(k string) (string, bool) { v, ok := vars[k]; return v, ok },
		Environ:   func() []string { return environ },
		Dir:       "/",
		Flow:      landFlow(work + "/state.json"),
	}
	run := func(args ...string) string {
		t.Helper()
		var out, errb bytes.Buffer
		args = append(args, "--harness", "test", "--session-token", "mf-test")
		if rc := core.Registry["integrate-change"](args, env, &out, &errb); rc != 0 {
			t.Fatalf("integrate-change %s: rc %d\nstdout:\n%s\nstderr:\n%s", args[0], rc, out.String(), errb.String())
		}
		return out.String()
	}
	run("prepare", work+"/a", "demo")
	write(c+"/narrative.md", "\n## integrate run\n\nnarrative\n", 0o644)
	run("commit", work+"/a", "demo", work+"/a-worktrees/demo=feat(a): do the work", work+"/b=feat(b): do the work")
	out := run("land", work+"/a", "demo", "--route", "merge and push")

	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if last := lines[len(lines)-1]; !strings.HasPrefix(last, "NEXT: run the self-review pass") {
		t.Errorf("land's last line %q, want the self-review NEXT", last)
	}
	var got map[string]any
	b, _ := os.ReadFile(work + "/state.json")
	if json.Unmarshal(b, &got) != nil || got["state"] != "IN_PROGRESS" {
		t.Errorf("state.json %s, want IN_PROGRESS", b)
	}
	for _, r := range []string{"a", "b"} {
		wt := work + "/" + r + "-worktrees/demo"
		if files := g(work, "--git-dir", work+"/"+r+"-origin.git", "ls-tree", "--name-only", "main"); !strings.Contains(files, "work-"+r+".txt") {
			t.Errorf("origin %s main holds %q, want the change's work-%s.txt", r, files, r)
		}
		if g(wt, "config", "branch.flow/demo.flowLandBase") == "" {
			t.Errorf("%s: no flowLandBase recorded", wt)
		}
	}
}

// TestTaskWorktrees runs `flow task checkout`, `merge` and `clean` over real git: each
// unit is cut from its own commit, set up, and removed with its workspace.
func TestTaskWorktrees(t *testing.T) {
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const settings = "worktree_setup:\n  commands: |\n    echo ran >> setup.log\n" +
		"workspace_isolation:\n  resources:\n    - variable: APP_DB\n      kind: database\n      default: app\n      workspace: app_<id_underscored>\n" +
		"  create: |\n    echo create <id> >> \"$WORKSPACE_LOG\"\n  remove: |\n    echo remove <id> >> \"$WORKSPACE_LOG\"\n"
	type fixture struct {
		main, wt, log string
		ticked        *bool
		git           func(dir string, args ...string) string
		run           func(want int, verb, dir, unit, base string) string
	}
	setup := func(t *testing.T, name string) fixture {
		t.Helper()
		f := fixture{main: work + "/" + name, wt: work + "/" + name + "-worktrees/demo", log: work + "/" + name + ".log", ticked: new(bool)}
		var g guardtest.FxGit
		f.git = func(dir string, args ...string) string {
			t.Helper()
			out := g.Git(dir, args...)
			if g.Err != nil {
				t.Fatal(g.Err)
			}
			return out
		}
		guardtest.FixtureRepoWithOrigin(t, f.main, work+"/"+name+".git", guardtest.RepoShape{Branch: "main", Commit: "init"})
		guardtest.WriteFile(t, f.main+"/.flow/project.yaml", settings)
		guardtest.WriteFile(t, f.main+"/.gitignore", "setup.log\n")
		f.git(f.main, "add", "-A")
		f.git(f.main, "commit", "-qm", "settings")
		f.git(f.main, "push", "-q", "origin", "main")
		f.git(f.main, "worktree", "add", "-q", "-b", "flow/demo", f.wt)
		f.git(f.wt, "commit", "-q", "--allow-empty", "-m", "on the change")
		getenv := func(k string) string {
			if k == "WORKSPACE_LOG" {
				return f.log
			}
			return os.Getenv(k)
		}
		env := core.Env{Getenv: getenv, Dir: "/", Environ: func() []string { return append(os.Environ(), "WORKSPACE_LOG="+f.log) }}
		f.run = func(want int, verb, dir, unit, base string) string {
			t.Helper()
			var out, errb bytes.Buffer
			rc := 0
			switch verb {
			case "checkout":
				rc = TaskCheckout(env, dir, "demo", unit, base, &out, &errb)
			case "merge":
				rc = TaskMerge(env, dir, "demo", unit, func(string, string) (TaskPlan, error) {
					return TaskPlan{Ticked: *f.ticked, Tick: func() error { *f.ticked = true; return nil }}, nil
				}, &out, &errb)
			default:
				rc = TaskClean(env, dir, "demo", unit, &out, &errb)
			}
			if rc != want {
				t.Fatalf("%s %s: rc %d, want %d\nstdout:\n%s\nstderr:\n%s", verb, unit, rc, want, out.String(), errb.String())
			}
			return out.String()
		}
		return f
	}
	wantOut := func(t *testing.T, got, path, branch string) {
		t.Helper()
		id := gitops.WorkspaceID(branch)
		if want := "worktree: " + path + "\nWORKSPACE_ID=" + id + "\nAPP_DB=app_" + strings.ReplaceAll(id, "-", "_") + "\n"; got != want {
			t.Errorf("checkout printed %q, want %q", got, want)
		}
	}
	gone := func(t *testing.T, f fixture, path, branch string) {
		t.Helper()
		if core.IsDir(path) || branch != "" && f.git(f.main, "branch", "--list", branch) != "" {
			t.Errorf("%s or branch %q is left after clean", path, branch)
		}
	}

	t.Run("task", func(t *testing.T) {
		f := setup(t, "task")
		path := f.wt + "-t1"
		wantOut(t, f.run(0, "checkout", f.wt, "t1", ""), path, "demo-t1")
		if got, want := f.git(path, "rev-parse", "HEAD"), f.git(f.wt, "rev-parse", "HEAD"); got != want {
			t.Errorf("cut from %s, want the change worktree's HEAD %s", got, want)
		}
		guardtest.WriteFile(t, path+"/work.txt", "work\n")
		wantOut(t, f.run(0, "checkout", f.wt, "t1", ""), path, "demo-t1")
		if !core.IsFile(path + "/work.txt") {
			t.Error("a second checkout did not reuse the worktree")
		}
		if got := guardtest.ReadString(path + "/setup.log"); got != "ran\nran\n" {
			t.Errorf("worktree_setup log %q, want a run per checkout", got)
		}
		f.git(path, "add", "-A")
		f.git(path, "commit", "-qm", "unmerged")
		tip := f.git(path, "rev-parse", "HEAD")
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		f.run(0, "checkout", f.wt, "t1", "")
		if got := f.git(path, "rev-parse", "HEAD"); got != tip {
			t.Errorf("a branch left without a worktree was checked out at %s, want its own tip %s", got, tip)
		}
		guardtest.WriteFile(t, path+"/dirty.txt", "dirty\n")
		f.git(f.wt, "worktree", "lock", path) // git refuses to remove it
		f.run(1, "clean", f.wt, "t1", "")
		f.git(f.wt, "worktree", "unlock", path)
		f.run(0, "clean", f.wt, "t1", "")
		gone(t, f, path, "demo-t1")
		id := gitops.WorkspaceID("demo-t1")
		if got, want := guardtest.ReadString(f.log), strings.Repeat("create "+id+"\n", 3)+strings.Repeat("remove "+id+"\n", 2); got != want {
			t.Errorf("workspace commands %q, want %q", got, want)
		}
		f.run(0, "clean", f.wt, "t1", "")
	})

	t.Run("another change's worktree", func(t *testing.T) {
		f := setup(t, "foreign")
		for _, unit := range []string{"t1", "mutation-1"} {
			path := f.wt + "-" + unit
			f.git(f.main, "worktree", "add", "-q", "-b", "flow/demo-"+unit, path)
			guardtest.WriteFile(t, path+"/work.txt", "uncommitted\n")
			f.run(1, "clean", f.wt, unit, "")
			if !core.IsFile(path + "/work.txt") {
				t.Errorf("clean %s removed the work of change demo-%s", unit, unit)
			}
		}
	})

	t.Run("merge", func(t *testing.T) {
		f := setup(t, "merge")
		path := f.wt + "-t1"
		commit := func(dir, file, text, trailer string) string {
			t.Helper()
			guardtest.WriteFile(t, dir+"/"+file, text)
			f.git(dir, "add", "-A")
			f.git(dir, "commit", "-qm", "work", "-m", trailer)
			return f.git(dir, "rev-parse", "HEAD")
		}
		// Nothing may change on a refusal.
		refused := func(want int) {
			t.Helper()
			head, tip := f.git(f.wt, "rev-parse", "HEAD"), f.git(f.wt, "rev-parse", "demo-t1")
			status := f.git(f.wt, "status", "--porcelain")
			f.run(want, "merge", f.wt, "t1", "")
			if f.git(f.wt, "rev-parse", "HEAD") != head || f.git(f.wt, "rev-parse", "demo-t1") != tip || f.git(f.wt, "status", "--porcelain") != status || !core.IsDir(path) || *f.ticked {
				t.Error("a refused merge changed something")
			}
		}
		done := func(sha string) {
			t.Helper()
			f.git(f.wt, "merge-base", "--is-ancestor", sha, "HEAD")
			if !*f.ticked {
				t.Error("the task is not ticked")
			}
			gone(t, f, path, "demo-t1")
		}

		f.run(1, "merge", f.wt, "t1", "")

		// A landed change's commit with the same id is not this task's.
		commit(f.main, "landed.txt", "landed\n", "Task-Id: 1")
		f.git(f.main, "push", "-q", "origin", "main")
		f.git(f.wt, "merge", "-q", "--no-edit", "main")
		f.run(0, "checkout", f.wt, "t1", "")
		refused(3)
		commit(path, "a.txt", "a\n", "Task-Id: 11")
		refused(3)
		sha := commit(path, "b.txt", "b\n", "Task-Id: 1")
		guardtest.WriteFile(t, path+"/dirty.txt", "dirty\n")
		refused(3)
		if err := os.Remove(path + "/dirty.txt"); err != nil {
			t.Fatal(err)
		}
		f.git(path, "checkout", "-q", "--detach")
		refused(3)
		f.git(path, "checkout", "-q", "demo-t1")
		commit(f.wt, "other.txt", "other\n", "Task-Id: 2")

		// git does not start the merge: a file is in the way.
		guardtest.WriteFile(t, f.wt+"/b.txt", "untracked\n")
		refused(1)
		if err := os.Remove(f.wt + "/b.txt"); err != nil {
			t.Fatal(err)
		}

		// Another merge is in progress: conflicted, resolved but not
		// committed, and conflicted with its MERGE_HEAD gone.
		commit(f.main, "other.txt", "main's\n", "Task-Id: 2")
		conflict := func() {
			t.Helper()
			var g guardtest.FxGit
			if g.Git(f.wt, "merge", "main"); g.Err == nil {
				t.Fatal("merging main did not conflict")
			}
		}
		conflict()
		refused(1)
		f.git(f.wt, "add", "-A")
		refused(1)
		f.git(f.wt, "merge", "--abort")
		conflict()
		f.git(f.wt, "merge", "--quit")
		refused(1)
		f.git(f.wt, "reset", "-q", "--hard")

		f.run(0, "merge", f.wt, "t1", "")
		done(sha)
		f.run(0, "merge", f.wt, "t1", "") // stopped after the cleanup

		for _, stopped := range []string{"merge", "tick"} {
			*f.ticked = false
			f.run(0, "checkout", f.wt, "t1", "")
			sha = commit(path, stopped+".txt", "x\n", "Task-Id: 1")
			f.git(f.wt, "merge", "-q", "--no-edit", "demo-t1")
			if stopped == "tick" {
				*f.ticked = true
				// A removal cut short left the worktree without some files.
				if err := os.Remove(path + "/b.txt"); err != nil {
					t.Fatal(err)
				}
			}
			f.run(0, "merge", f.wt, "t1", "")
			done(sha)
		}

		// Ticked, but the branch holds work the change does not.
		f.run(0, "checkout", f.wt, "t1", "")
		commit(path, "b.txt", "task\n", "Task-Id: 1")
		f.run(1, "merge", f.wt, "t1", "")
		if !core.IsDir(path) {
			t.Fatal("unmerged work of a ticked task was removed")
		}

		*f.ticked = false
		head := commit(f.wt, "b.txt", "change\n", "Task-Id: 2")
		undone := func() {
			t.Helper()
			if f.git(f.wt, "rev-parse", "HEAD") != head || f.git(f.wt, "status", "--porcelain") != "" || *f.ticked {
				t.Error("a conflict did not leave the change worktree clean at its old HEAD")
			}
		}
		f.git(f.wt, "worktree", "lock", path) // git refuses to remove it
		f.run(1, "merge", f.wt, "t1", "")
		undone()
		f.git(f.wt, "worktree", "unlock", path)
		f.run(4, "merge", f.wt, "t1", "")
		gone(t, f, path, "demo-t1")
		undone()

		f.run(0, "checkout", f.wt, "t1", "")
		commit(path, "b.txt", "redone\n", "Task-Id: 1")
		head = commit(f.wt, "b.txt", "changed again\n", "Task-Id: 2")
		// The workspace remove command cannot append to a directory.
		if err := os.Remove(f.log); err != nil {
			t.Fatal(err)
		}
		guardtest.Mkdir(t, f.log)
		if out := f.run(4, "merge", f.wt, "t1", ""); !strings.Contains(out, "WORKSPACE-REMOVE-FAILED: ") {
			t.Errorf("the failed workspace removal is not printed: %q", out)
		}
		gone(t, f, path, "demo-t1")
		undone()
	})

	t.Run("mutation", func(t *testing.T) {
		f := setup(t, "mutation")
		path := f.wt + "-mutation-2"
		f.run(0, "checkout", f.wt, "mutation-2", "")
		guardtest.WriteFile(t, path+"/.gitignore", "mutated\n")
		f.git(f.wt, "commit", "-q", "--allow-empty", "-m", "next")
		if got, want := f.run(0, "checkout", f.wt, "mutation-2", ""), "worktree: "+path+"\n"; got != want {
			t.Errorf("checkout printed %q, want %q", got, want)
		}
		if got := f.git(path, "rev-parse", "HEAD"); got != f.git(f.wt, "rev-parse", "HEAD") || f.git(path, "status", "--porcelain") != "" {
			t.Errorf("the copy at %s is not a fresh one of the current HEAD", got)
		}
		if f.git(path, "branch", "--show-current") != "" || guardtest.ReadString(path+"/setup.log") != "ran\n" {
			t.Error("the copy is on a branch or was not set up")
		}
		f.run(0, "clean", f.wt, "mutation-2", "")
		gone(t, f, path, "")
		if got := guardtest.ReadString(f.log); got != "" {
			t.Errorf("a mutation copy ran workspace commands: %q", got)
		}
	})

	t.Run("request", func(t *testing.T) {
		f := setup(t, "request")
		path := f.wt + "-r1"
		f.run(1, "checkout", f.main, "r1", "")
		gone(t, f, path, "demo-r1")

		// origin/release moves after the last fetch, so only a fetch finds it.
		other := work + "/request-other"
		f.git("", "clone", "-q", work+"/request.git", other)
		f.git(other, "commit", "-q", "--allow-empty", "-m", "release")
		f.git(other, "push", "-q", "origin", "HEAD:release")
		wantOut(t, f.run(0, "checkout", f.main, "r1", "release"), path, "demo-r1")
		if got, want := f.git(path, "rev-parse", "HEAD"), f.git(other, "rev-parse", "HEAD"); got != want {
			t.Errorf("cut from %s, want origin/release %s", got, want)
		}
		f.run(1, "checkout", f.main, "r1", "main")
		f.run(0, "checkout", f.main, "r1", "")

		f.run(0, "checkout", path, "mutation-1", "")
		if got, want := f.git(path+"-mutation-1", "rev-parse", "HEAD"), f.git(path, "rev-parse", "HEAD"); got != want {
			t.Errorf("the request's copy is at %s, want the request's HEAD %s", got, want)
		}
		f.run(0, "clean", path, "mutation-1", "")
		gone(t, f, path+"-mutation-1", "")

		guardtest.WriteFile(t, path+"/work.txt", "work\n")
		f.run(1, "clean", f.main, "r1", "")
		f.git(path, "add", "-A")
		f.git(path, "commit", "-qm", "request")
		f.run(1, "clean", f.main, "r1", "")
		if !core.IsFile(path + "/work.txt") {
			t.Fatal("a refused clean removed the worktree")
		}
		tip := f.git(path, "rev-parse", "HEAD")
		f.git(path, "push", "-q", "origin", "demo-r1")
		// The second run finds nothing local; the pushed branch still stays.
		for range 2 {
			f.run(0, "clean", f.main, "r1", "")
			gone(t, f, path, "demo-r1")
			if got := f.git(work+"/request.git", "rev-parse", "demo-r1"); got != tip {
				t.Errorf("the pushed branch is at %q, want it kept at %s", got, tip)
			}
		}

		// Landed on the recorded base, which is not origin/HEAD.
		f.run(0, "checkout", f.main, "r2", "release")
		f.git(f.wt+"-r2", "commit", "-q", "--allow-empty", "-m", "landed")
		f.git(f.wt+"-r2", "push", "-q", "origin", "HEAD:release", "HEAD:demo-r2")
		f.run(0, "clean", f.main, "r2", "")
		gone(t, f, f.wt+"-r2", "demo-r2")
		if got := f.git(work+"/request.git", "branch", "--list", "demo-r2"); got != "" {
			t.Errorf("the landed request's remote branch is left: %q", got)
		}
	})

	t.Run("land", func(t *testing.T) {
		f := setup(t, "land")
		origin := work + "/land.git"
		f.git(f.main, "push", "-q", "origin", "main:release")
		// Every landing below meets a base that moved after its request was cut.
		other := work + "/land-other"
		f.git("", "clone", "-q", "-b", "release", origin, other)
		moveBase := func() string {
			t.Helper()
			f.git(other, "pull", "-q", "origin", "release")
			f.git(other, "commit", "-q", "--allow-empty", "-m", "base moved")
			f.git(other, "push", "-q", "origin", "release")
			return f.git(other, "rev-parse", "HEAD")
		}
		request := func(unit string) string {
			t.Helper()
			f.run(0, "checkout", f.main, unit, "release")
			path := f.wt + "-" + unit
			guardtest.WriteFile(t, path+"/"+unit+".txt", "work\n")
			f.git(path, "add", "-A")
			f.git(path, "commit", "-qm", "request")
			return path
		}
		env := core.Env{Getenv: os.Getenv, Dir: "/"}
		landing := func(want int, unit, route, prURL string) string {
			t.Helper()
			var out, errb bytes.Buffer
			if rc := TaskLand(env, f.main, "demo", unit, route, prURL, func(...string) int { return 0 }, &out, &errb); rc != want {
				t.Fatalf("%s %s: rc %d, want %d\nstdout:\n%s\nstderr:\n%s", route, unit, rc, want, out.String(), errb.String())
			}
			return out.String()
		}
		handedOff := func(path, unit, base, out, pr string) {
			t.Helper()
			head := f.git(path, "rev-parse", "HEAD")
			if want := "commit: " + head + "\nbase: " + base + "\n" + pr; out != want {
				t.Errorf("printed %q, want %q", out, want)
			}
			if got := f.git(origin, "rev-parse", "demo-"+unit); got != head {
				t.Errorf("origin/demo-%s is %s, want %s", unit, got, head)
			}
			if got := f.git(origin, "rev-parse", "release"); got != base {
				t.Errorf("the base branch moved to %s, want %s", got, base)
			}
			f.git(path, "merge-base", "--is-ancestor", base, "HEAD")
		}

		path := request("r1")
		base := moveBase()
		handedOff(path, "r1", base, landing(0, "r1", "manual", ""), "")

		path = request("r2")
		noGH := env
		noGH.Getenv = func(k string) string {
			if k == "PATH" {
				return ""
			}
			return os.Getenv(k)
		}
		withGH := env
		env = noGH
		if out := landing(1, "r2", "pull request", ""); out != "" {
			t.Errorf("without gh it printed %q", out)
		}
		env = withGH
		pushed := f.git(path, "rev-parse", "HEAD")
		if got := f.git(origin, "rev-parse", "demo-r2"); got != pushed {
			t.Errorf("without gh the branch is at %s, want it pushed at %s", got, pushed)
		}
		for _, pr := range []string{"https://forge.invalid/2", "none"} {
			base = moveBase()
			handedOff(path, "r2", base, landing(0, "r2", "pull request", pr), "pr: "+pr+"\n")
		}

		// Someone else's commit on the request's branch is never overwritten.
		f.git(other, "fetch", "-q", "origin")
		f.git(other, "checkout", "-q", "-B", "review", "origin/demo-r2")
		f.git(other, "commit", "-q", "--allow-empty", "-m", "a reviewer's")
		f.git(other, "push", "-q", "origin", "HEAD:demo-r2")
		theirs := f.git(other, "rev-parse", "HEAD")
		f.git(other, "checkout", "-q", "release")
		moveBase()
		landing(1, "r2", "pull request", "none")
		if got := f.git(origin, "rev-parse", "demo-r2"); got != theirs {
			t.Errorf("another's commit %s was overwritten by %s", theirs, got)
		}

		path = request("r3")
		base = moveBase()
		main := f.git(origin, "rev-parse", "main")
		out := landing(0, "r3", "merge and push", "")
		head := f.git(path, "rev-parse", "HEAD")
		if out != "commit: "+head+"\nbase: "+base+"\n" || f.git(origin, "rev-parse", "release") != head || f.git(origin, "rev-parse", "main") != main {
			t.Errorf("printed %q; want %s on the recorded base alone", out, head)
		}
	})
}
