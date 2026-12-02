package integrate

import (
	"io"
	"os"
	"os/exec"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// robRepo is a branch of two commits, c1 conflicting with a base that moved
// on origin/main and c2 clean, with backend the rebase backend it uses.
func robRepo(t *testing.T, backend string) (string, *ic) {
	t.Helper()
	w := t.TempDir()
	env := append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	g := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", w}, args...)...)
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(f, s string) {
		if err := os.WriteFile(w+"/"+f, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	g("init", "-q", "-b", "main")
	g("config", "rebase.backend", backend)
	write("f.txt", "base\n")
	g("add", "-A")
	g("commit", "-qm", "base")
	write("f.txt", "base side\n")
	g("commit", "-qam", "base moves")
	g("update-ref", "refs/remotes/origin/main", "HEAD")
	g("reset", "-q", "--hard", "HEAD~")
	g("checkout", "-q", "-b", "demo")
	write("f.txt", "change side\n")
	g("commit", "-qam", "c1")
	write("g.txt", "c2\n")
	g("add", "g.txt")
	g("commit", "-qm", "c2")
	return w, &ic{env: core.Env{Getenv: os.Getenv}, childEnv: env, stdout: io.Discard, stderr: io.Discard}
}

// TestRebaseOntoBaseRefusesARebaseInProgress: a conflict stops with rc 1 on
// either backend, and a re-run before `git rebase --continue` finishes —
// origin/<base> already an ancestor of the mid-rebase HEAD — stops again
// rather than reading CLEAN and landing without the unapplied picks.
func TestRebaseOntoBaseRefusesARebaseInProgress(t *testing.T) {
	for _, backend := range []string{"merge", "apply"} {
		t.Run(backend, func(t *testing.T) {
			w, c := robRepo(t, backend)
			if _, rc := c.rebaseOntoBase(w, "main"); rc != 1 {
				t.Fatalf("conflict: rc %d, want 1", rc)
			}
			if err := os.WriteFile(w+"/f.txt", []byte("resolved\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command("git", "-C", w, "add", "f.txt").CombinedOutput(); err != nil {
				t.Fatalf("git add: %v\n%s", err, out)
			}
			if _, rc := c.rebaseOntoBase(w, "main"); rc != 1 {
				t.Fatalf("re-run mid-rebase: rc %d, want 1", rc)
			}
		})
	}
}

// TestRebaseOntoBaseRefusedIsTwo: a rebase git refuses to start (a dirty
// tracked file) is rc 2, never a conflict.
func TestRebaseOntoBaseRefusedIsTwo(t *testing.T) {
	w, c := robRepo(t, "merge")
	if err := os.WriteFile(w+"/g.txt", []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, rc := c.rebaseOntoBase(w, "main"); rc != 2 {
		t.Fatalf("dirty tree: rc %d, want 2", rc)
	}
}
