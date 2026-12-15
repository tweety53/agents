//go:build integration

package gitops

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// TestKickoffWorktreeRealGit runs kickoff-worktree over real git against a
// bare origin: the worktree is added on flow/<name> beside the project, the
// project's setup runs in it, and the branch is pushed. `flow` is a stub that
// accepts the state write.
func TestKickoffWorktreeRealGit(t *testing.T) {
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	origin, project, bin := tmp+"/origin.git", tmp+"/project", tmp+"/bin"
	guardtest.FixtureRepoWithOrigin(t, project, origin, guardtest.RepoShape{Branch: "main", Commit: "init"})
	var g guardtest.FxGit
	g.Git(project, "config", "user.name", "test")
	g.Git(project, "config", "user.email", "test@example.com")
	guardtest.WriteFile(t, project+"/.gitignore", ".flow/sdd/\n.flow/changes/\n")
	guardtest.WriteFile(t, project+"/.flow/project.md", "## worktree setup\n\n```bash\ntouch setup-ran\n```\n")
	g.Git(project, "add", "-A")
	g.Git(project, "commit", "-q", "-m", "project")
	g.Git(project, "push", "-q", "origin", "HEAD:main")
	if g.Err != nil {
		t.Fatal(g.Err)
	}
	guardtest.WriteFile(t, bin+"/flow", "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(bin+"/flow", 0o755); err != nil {
		t.Fatal(err)
	}
	path := bin + string(filepath.ListSeparator) + os.Getenv("PATH")
	env := core.Env{Dir: tmp, Getenv: func(k string) string {
		if k == "PATH" {
			return path
		}
		return os.Getenv(k)
	}}
	// project-get lives in the guard root package, outside this test binary's
	// Registry: its answer here is the project file, whose fenced lines are
	// the setup.
	env.Nest = func(_ string, _ core.Func, args []string, _ core.Env, stdout, _ io.Writer) int {
		b, err := os.ReadFile(args[0] + "/.flow/project.md")
		if err != nil {
			return 2
		}
		stdout.Write(b)
		return 0
	}

	var out, errb strings.Builder
	if rc := kickoffWorktree([]string{project, kwName}, env, &out, &errb); rc != 0 {
		t.Fatalf("rc=%d stdout=%q stderr=%q", rc, out.String(), errb.String())
	}
	wt := project + "-worktrees/" + kwName
	mb := g.Git(origin, "rev-parse", "main")
	if want := "worktree: " + wt + "\nmerge-base: " + mb + "\n"; out.String() != want {
		t.Fatalf("stdout = %q, want %q", out.String(), want)
	}
	if b := g.Git(wt, "branch", "--show-current"); b != "flow/"+kwName {
		t.Errorf("branch = %q", b)
	}
	if _, err := os.Stat(wt + "/setup-ran"); err != nil {
		t.Errorf("setup did not run: %v", err)
	}
	if tip := g.Git(origin, "rev-parse", "flow/"+kwName); tip != mb {
		t.Errorf("pushed tip = %q, want %q", tip, mb)
	}
	if g.Err != nil {
		t.Fatal(g.Err)
	}
}

// TestDefaultExecRealProcesses runs core.DefaultExec over real processes:
// output folding, env, stdin, exit and start errors; a timed call SIGTERMs
// its whole process group (a TERM trap runs) and SIGKILLs it after the
// grace, so no helper outlives it; an untimed call waits for a background
// grandchild holding its pipes and still reports exit 0.
func TestDefaultExecRealProcesses(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "termed")
	sh := func(script string) core.Call { return core.Call{Name: "/bin/sh", Args: []string{"-c", script}} }
	with := func(c core.Call, f func(*core.Call)) core.Call { f(&c); return c }
	for _, tc := range []struct {
		name               string
		call               core.Call
		stdout, stderr     string
		code               int
		err                error // errors.Is target; nil wants no Err
		startErr, orphaned bool
		marker             string        // a file the call must have written
		within             time.Duration // the call returns within this
	}{
		{name: "separate streams", call: sh("echo out; echo err >&2"), stdout: "out\n", stderr: "err\n"},
		{name: "combined", call: with(sh("echo out; echo err >&2"), func(c *core.Call) { c.Combined = true }), stdout: "out\nerr\n"},
		{name: "env replaces the environment", call: with(sh(`echo "$X:$HOME"`), func(c *core.Call) { c.Env = []string{"X=1"} }), stdout: "1:\n"},
		{name: "stdin", call: core.Call{Name: "/bin/cat", Stdin: strings.NewReader("hi")}, stdout: "hi"},
		{name: "exit code", call: sh("exit 3"), code: 3},
		{name: "start error", call: core.Call{Name: "/nonexistent/x"}, code: 126, startErr: true},
		{name: "timeout kills the group", call: with(sh("sleep 30 & echo $!; wait"), func(c *core.Call) { c.Timeout = 300 * time.Millisecond }),
			code: 143, err: context.DeadlineExceeded, orphaned: true},
		{name: "timeout SIGTERMs the group before the kill", call: with(sh(`trap 'echo > "$M"; exit 0' TERM; echo $$; sleep 30 & wait`),
			func(c *core.Call) { c.Env = []string{"M=" + marker}; c.Timeout = 300 * time.Millisecond }),
			err: context.DeadlineExceeded, orphaned: true, marker: marker},
		{name: "timeout SIGKILLs a group ignoring SIGTERM", call: with(sh(`trap '' TERM; echo $$; while :; do sleep 0.1; done`),
			func(c *core.Call) { c.Timeout = 300 * time.Millisecond }),
			code: 137, err: context.DeadlineExceeded, orphaned: true, within: 300*time.Millisecond + 3*time.Second},
		{name: "untimed call waits out a background grandchild", call: sh("echo ok; sleep 2 &"), stdout: "ok\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			r := core.DefaultExec(tc.call)
			if d := time.Since(start); tc.within > 0 && d > tc.within {
				t.Errorf("returned after %v, want within %v", d, tc.within)
			}
			if tc.marker != "" {
				if _, err := os.Stat(tc.marker); err != nil {
					t.Errorf("TERM trap never ran: %v", err)
				}
			}
			if tc.orphaned {
				pid, err := strconv.Atoi(strings.TrimSpace(string(r.Stdout)))
				if err != nil {
					t.Fatalf("stdout %q: %v", r.Stdout, err)
				}
				// The group SIGKILL is delivered before DefaultExec returns; a
				// zombie awaiting its reaper still answers signal 0, so ask ps.
				if out, _ := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output(); len(out) > 0 && !strings.HasPrefix(strings.TrimSpace(string(out)), "Z") {
					_ = syscall.Kill(pid, syscall.SIGKILL)
					t.Errorf("background sleep %d survived the timeout (stat %q)", pid, out)
				}
			} else if string(r.Stdout) != tc.stdout {
				t.Errorf("stdout %q, want %q", r.Stdout, tc.stdout)
			}
			if string(r.Stderr) != tc.stderr || r.Code != tc.code {
				t.Errorf("stderr %q code %d, want %q %d", r.Stderr, r.Code, tc.stderr, tc.code)
			}
			switch {
			case tc.startErr:
				if r.Err == nil {
					t.Error("Err nil, want the start error")
				}
			case tc.err != nil:
				if !errors.Is(r.Err, tc.err) {
					t.Errorf("Err %v, want %v", r.Err, tc.err)
				}
			case r.Err != nil:
				t.Errorf("Err %v, want nil", r.Err)
			}
		})
	}
}
