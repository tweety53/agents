package land

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// repo is a throwaway repository: a bare origin on main, a clone and a
// linked worktree of that clone on branch feat.
func repo(t *testing.T) (origin, clone, linked string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	origin, clone, linked = filepath.Join(root, "origin.git"), filepath.Join(root, "clone"), filepath.Join(root, "linked")
	run(t, root, "init", "-q", "--bare", "-b", "main", origin)
	run(t, root, "clone", "-q", origin, clone)
	commit(t, clone, "base")
	run(t, clone, "push", "-q", "origin", "HEAD:main")
	run(t, clone, "worktree", "add", "-q", "-b", "feat", linked)
	return origin, clone, linked
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func commit(t *testing.T, dir, msg string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, msg), []byte(msg), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "add", msg)
	run(t, dir, "commit", "-q", "-m", msg)
}

// TestGrantIsExclusiveAcrossWorktrees: a second landing in any worktree of
// the repository waits until the first releases the grant.
func TestGrantIsExclusiveAcrossWorktrees(t *testing.T) {
	_, clone, linked := repo(t)
	release, err := Grant(nil, clone)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan struct{})
	go func() {
		r, err := Grant(nil, linked)
		if err != nil {
			t.Error(err)
		} else {
			r()
		}
		close(got)
	}()
	select {
	case <-got:
		t.Fatal("a second worktree took the grant while the first held it")
	case <-time.After(200 * time.Millisecond):
	}
	release()
	<-got
	if _, err := os.Stat(filepath.Join(clone, ".git", LockName)); err != nil {
		t.Errorf("the grant is not the main checkout's .git/%s: %v", LockName, err)
	}
}

func TestPushToBase(t *testing.T) {
	origin, clone, linked := repo(t)
	commit(t, linked, "work")
	if err := PushToBase(nil, linked, "main"); err != nil {
		t.Fatal(err)
	}
	if got, want := run(t, origin, "rev-parse", "main"), run(t, linked, "rev-parse", "HEAD"); got != want {
		t.Errorf("origin/main = %s, want %s", got, want)
	}

	// The base moved under the branch: a non-fast-forward is ErrRejected.
	run(t, clone, "pull", "-q", "--ff-only")
	commit(t, clone, "moved")
	run(t, clone, "push", "-q", "origin", "HEAD:main")
	commit(t, linked, "more")
	if err := PushToBase(nil, linked, "main"); !errors.Is(err, ErrRejected) {
		t.Errorf("err = %v, want ErrRejected", err)
	}
}
