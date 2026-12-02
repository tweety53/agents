package land

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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

// TestLockIsExclusiveAcrossWorktrees: a second landing in any worktree of
// the repository waits until the first releases the lock, and says so on
// stderr, naming the lock file and its holder's pid.
func TestLockIsExclusiveAcrossWorktrees(t *testing.T) {
	_, clone, linked := repo(t)
	release, err := Lock(nil, clone, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan struct{})
	var waited bytes.Buffer
	go func() {
		r, err := Lock(nil, linked, &waited)
		if err != nil {
			t.Error(err)
		} else {
			r()
		}
		close(got)
	}()
	select {
	case <-got:
		t.Fatal("a second worktree took the lock while the first held it")
	case <-time.After(200 * time.Millisecond):
	}
	release()
	<-got
	lock := filepath.Join(clone, ".git", LockName)
	if _, err := os.Stat(lock); err != nil {
		t.Errorf("the lock is not the main checkout's .git/%s: %v", LockName, err)
	}
	if want := "waiting for the landing lock " + lock + " (held by pid " + strconv.Itoa(os.Getpid()) + ")"; !strings.Contains(waited.String(), want) {
		t.Errorf("stderr = %q, want %q", waited.String(), want)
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

	// A push that fails for any other reason (here: no such remote
	// repository) is no moved base, so it is never ErrRejected.
	run(t, linked, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
	if err := PushToBase(nil, linked, "main"); err == nil || errors.Is(err, ErrRejected) {
		t.Errorf("err = %v, want a failure that is not ErrRejected", err)
	}
}

// TestLintGreenReadsTheWorktreesOwnStamp: a linked worktree's stamp is its
// own git dir's, not the main checkout's.
func TestLintGreenReadsTheWorktreesOwnStamp(t *testing.T) {
	_, clone, linked := repo(t)
	if got := LintGreen(nil, linked); got != "" {
		t.Fatalf("LintGreen with no stamp = %q, want empty", got)
	}
	p := run(t, linked, "rev-parse", "--path-format=absolute", "--git-path", "flow-lint-green")
	if err := os.WriteFile(strings.TrimSpace(p), []byte("abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := LintGreen(nil, linked); got != "abc" {
		t.Fatalf("LintGreen = %q, want abc", got)
	}
	if got := LintGreen(nil, clone); got != "" {
		t.Fatalf("LintGreen of the main checkout = %q, want empty", got)
	}
}
