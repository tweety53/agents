package land

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// gitFake answers `git -C <wt> <args>` by "<wt> <args>": each call takes
// the next of its results, the last one repeating; an unknown call exits 1.
type gitFake struct {
	mu    sync.Mutex
	res   map[string][]core.Result
	calls []string
}

func ok(out string) core.Result { return core.Result{Stdout: []byte(out + "\n")} }

func fail(out string) core.Result { return core.Result{Stdout: []byte(out + "\n"), Code: 1} }

func (f *gitFake) on(key string, rs ...core.Result) *gitFake {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.res == nil {
		f.res = map[string][]core.Result{}
	}
	f.res[key] = rs
	return f
}

func (f *gitFake) run(c core.Call) core.Result {
	if filepath.Base(c.Name) != "git" || len(c.Args) < 2 || c.Args[0] != "-C" || !c.Combined {
		return core.Result{Code: 127}
	}
	key := c.Args[1] + " " + strings.Join(c.Args[2:], " ")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, key)
	rs := f.res[key]
	if len(rs) == 0 {
		return fail("unexpected " + key)
	}
	r := rs[0]
	if len(rs) > 1 {
		f.res[key] = rs[1:]
	}
	return r
}

func (f *gitFake) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == key {
			n++
		}
	}
	return n
}

const commonDir = "rev-parse --path-format=absolute --git-common-dir"

// signal is a writer that closes its channel on the first write.
type signal struct {
	once sync.Once
	ch   chan struct{}
	buf  strings.Builder
}

func (s *signal) Write(p []byte) (int, error) {
	s.buf.Write(p)
	s.once.Do(func() { close(s.ch) })
	return len(p), nil
}

// TestLockIsExclusiveAcrossWorktrees: a second landing in any worktree of
// the repository waits until the first releases the lock, and says so on
// stderr, naming the lock file in the common git dir and its holder's pid.
func TestLockIsExclusiveAcrossWorktrees(t *testing.T) {
	common := t.TempDir()
	f := (&gitFake{}).on("main "+commonDir, ok(common)).on("linked "+commonDir, ok(common))
	release, err := lock(f.run, nil, "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	waiting := &signal{ch: make(chan struct{})}
	got := make(chan struct{})
	go func() {
		defer close(got)
		r, err := lock(f.run, nil, "linked", waiting)
		if err != nil {
			t.Error(err)
			return
		}
		r()
	}()
	<-waiting.ch // the second landing announced its wait before blocking
	select {
	case <-got:
		t.Fatal("a second worktree took the lock while the first held it")
	default:
	}
	release()
	<-got
	lockFile := filepath.Join(common, LockName)
	if want := "waiting for the landing lock " + lockFile + " (held by pid " + strconv.Itoa(os.Getpid()) + ")"; !strings.Contains(waiting.buf.String(), want) {
		t.Errorf("stderr = %q, want %q", waiting.buf.String(), want)
	}
}

func TestPushToBase(t *testing.T) {
	const push, fetch, anc = "wt push origin HEAD:main", "wt fetch origin", "wt merge-base --is-ancestor HEAD origin/main"
	for _, c := range []struct {
		name         string
		push, anc    core.Result
		ok, rejected bool
	}{
		{"landed", ok(""), ok(""), true, false},
		{"moved base", fail(" ! [rejected]        HEAD -> main (fetch first)"), ok(""), false, true},
		{"non-fast-forward", fail("error: failed to push (non-fast-forward)"), ok(""), false, true},
		{"other failure", fail("fatal: 'gone.git' does not appear to be a git repository"), ok(""), false, false},
		{"not on base after push", ok(""), fail(""), false, false},
	} {
		f := (&gitFake{}).on(push, c.push).on(fetch, ok("")).on(anc, c.anc)
		err := pushToBase(f.run, nil, "wt", "main")
		if (err == nil) != c.ok || errors.Is(err, ErrRejected) != c.rejected {
			t.Errorf("%s: err = %v, want ok %v rejected %v", c.name, err, c.ok, c.rejected)
		}
	}
}

// TestLintGreenReadsTheWorktreesOwnStamp: the stamp is the file git names
// as the worktree's own flow-lint-green path.
func TestLintGreenReadsTheWorktreesOwnStamp(t *testing.T) {
	dir := t.TempDir()
	stamp := filepath.Join(dir, "flow-lint-green")
	const path = "wt rev-parse --path-format=absolute --git-path flow-lint-green"
	f := (&gitFake{}).on(path, ok(stamp))
	if got := lintGreen(f.run, nil, "wt"); got != "" {
		t.Fatalf("lintGreen with no stamp = %q, want empty", got)
	}
	if err := os.WriteFile(stamp, []byte("abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := lintGreen(f.run, nil, "wt"); got != "abc" {
		t.Fatalf("lintGreen = %q, want abc", got)
	}
	if got := lintGreen((&gitFake{}).run, nil, "wt"); got != "" {
		t.Fatalf("lintGreen when git fails = %q, want empty", got)
	}
}

// landingFake is a repository for Landing.Run: the lock in a temp common
// dir, every sync step green, origin/main at base and HEAD at head, and a
// stamp file naming stamp ("" for none).
func landingFake(t *testing.T, stamp string) *gitFake {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "flow-lint-green")
	if stamp != "" {
		if err := os.WriteFile(p, []byte(stamp+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return (&gitFake{}).
		on("wt "+commonDir, ok(dir)).
		on("wt fetch origin", ok("")).
		on("wt rebase origin/main", ok("")).
		on("wt rev-parse origin/main", ok("base1"), ok("base2")).
		on("wt rev-parse HEAD", ok("head1"), ok("head2")).
		on("wt rev-parse --path-format=absolute --git-path flow-lint-green", ok(p)).
		on("wt merge-base --is-ancestor HEAD origin/main", ok(""))
}

// TestRunRetriesOnceOnRejection: a push the moved base rejects is
// re-synced, re-linted and pushed once more; a second rejection is
// returned as ErrRejected.
func TestRunRetriesOnceOnRejection(t *testing.T) {
	const push = "wt push origin HEAD:main"
	rejected := fail(" ! [rejected] HEAD -> main (fetch first)")

	f := landingFake(t, "").on(push, rejected, ok(""))
	lints := 0
	l := Landing{Wt: "wt", Base: "main", Exec: f.run, Lint: func() error { lints++; return nil }}
	got, err := l.Run()
	if err != nil || !got.Retried || got.Head != "head2" || got.Base != "base2" || lints != 2 {
		t.Fatalf("Run = %+v, %v, lints %d; want the re-synced head landed, linted twice", got, err, lints)
	}
	if n := f.count("wt rebase origin/main"); n != 2 {
		t.Errorf("rebases = %d, want 2", n)
	}

	f = landingFake(t, "").on(push, rejected)
	l.Exec = f.run
	got, err = l.Run()
	if !errors.Is(err, ErrRejected) || !got.Retried || f.count(push) != 2 {
		t.Errorf("Run = %+v, %v after %d pushes; want the second rejection", got, err, f.count(push))
	}
}

// TestRunRefusesAStaleStampWithoutLint: no Lint hook refuses a HEAD the
// stamp does not name and pushes nothing; a stamp naming HEAD lands.
func TestRunRefusesAStaleStampWithoutLint(t *testing.T) {
	const push = "wt push origin HEAD:main"
	f := landingFake(t, "other").on(push, ok(""))
	if _, err := (Landing{Wt: "wt", Base: "main", Exec: f.run}).Run(); !errors.Is(err, ErrStaleLint) || f.count(push) != 0 {
		t.Fatalf("err = %v after %d pushes, want ErrStaleLint and no push", err, f.count(push))
	}
	f = landingFake(t, "head1").on(push, ok(""))
	if got, err := (Landing{Wt: "wt", Base: "main", Exec: f.run}).Run(); err != nil || got.Head != "head1" || f.count(push) != 1 {
		t.Errorf("Run = %+v, %v; want the stamped HEAD landed", got, err)
	}
}

// TestRunLockFailureIsErrLock: a lock Run cannot take is ErrLock, its text
// naming the phrase once.
func TestRunLockFailureIsErrLock(t *testing.T) {
	f := landingFake(t, "")
	dir := strings.TrimSpace(string(f.res["wt "+commonDir][0].Stdout))
	if err := os.Mkdir(filepath.Join(dir, LockName), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := Landing{Wt: "wt", Base: "main", Exec: f.run}.Run()
	if !errors.Is(err, ErrLock) || strings.Count(err.Error(), "landing lock") != 1 {
		t.Errorf("err = %v, want ErrLock naming the lock once", err)
	}
}

// TestGitErrorNamesTheCommand: a failing git call's error names the
// command, its exit and its output; a command that never ran names why.
func TestGitErrorNamesTheCommand(t *testing.T) {
	f := (&gitFake{}).on("wt status", fail("boom"))
	if _, err := git(f.run, nil, "wt", "status"); err == nil || err.Error() != "git status: exit status 1: boom" {
		t.Errorf("err = %v", err)
	}
	notRun := func(core.Call) core.Result { return core.Result{Code: 126, Err: errors.New("no git")} }
	if _, err := git(notRun, nil, "wt", "status"); err == nil || !strings.Contains(err.Error(), "no git") {
		t.Errorf("err = %v", err)
	}
}
