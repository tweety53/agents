// Package land is the landing code `/flow` and `/flow-interactive` share:
// the landing lock and the push of a branch onto its base.
//
// Lock is the landing lock — an exclusive flock(2) on
// `<git-common-dir>/flow-landing.lock`, the main checkout's
// `.git/flow-landing.lock` for every worktree of the repository. A landing
// holds it across its final fetch, re-sync and push, so two landings of one
// repository never interleave those; a sync done before the lock was taken
// is checked by the push itself, which a moved base rejects. The kernel
// releases the lock when its holder exits, a crashed one included. (The
// coordinator's landing grant is a different thing: a token one executor
// holds.)
//
// PushToBase pushes HEAD onto origin/<base>, fetches, and proves HEAD is an
// ancestor of the fetched origin/<base>. A push origin rejected as not a
// fast-forward is ErrRejected, so a caller can re-sync once; any other
// failure is an error naming the step.
//
// Landing.Run is the whole sequence both landings run — lock, sync, lint
// check, push, one re-sync and retry on a rejection — each caller supplying
// its own hooks.
package land

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// ErrRejected is a push origin refused as not a fast-forward: the base moved
// under the landing.
var ErrRejected = errors.New("push rejected")

// LockName is the landing lock's file, in the repository's common git dir.
const LockName = "flow-landing.lock"

// moved is git push's wording for a ref update refused because the remote
// ref is not an ancestor of what was pushed.
var moved = regexp.MustCompile(`\[rejected\]|non-fast-forward|fetch first`)

// runner runs one command to completion: nil is core.DefaultExec (core.Runner).
type runner = func(core.Call) core.Result

// Git runs git in wt with env (nil: the process's own), returning its
// trimmed combined output and an error naming the command on failure.
func Git(env []string, wt string, args ...string) (string, error) {
	return git(nil, env, wt, args...)
}

// git is core.GitCall of `git -C wt <args>` under env (nil: the process's
// own), git resolved over that environment's PATH, run through run.
func git(run runner, env []string, wt string, args ...string) (string, error) {
	e := core.Env{Getenv: os.Getenv, Exec: run}
	if env != nil {
		e.Environ = func() []string { return env }
		e.Getenv = func(k string) string {
			v := ""
			for _, kv := range env {
				if name, val, ok := strings.Cut(kv, "="); ok && name == k {
					v = val
				}
			}
			return v
		}
	}
	c := core.GitCall(e, nil, append([]string{"-C", wt}, args...)...)
	c.Combined = true
	r := core.Runner(e)(c)
	s := strings.TrimSpace(string(r.Stdout))
	if err := core.ResultErr(r); err != nil {
		return s, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, s)
	}
	return s, nil
}

// Lock blocks until it holds wt's repository's landing lock and returns its
// release. When another landing holds it, one line on stderr (nil: none)
// names the lock file and the holder's pid before it waits.
func Lock(run func(core.Call) core.Result, env []string, wt string, stderr io.Writer) (func(), error) {
	return lock(run, env, wt, stderr)
}

func lock(run runner, env []string, wt string, stderr io.Writer) (func(), error) {
	dir, err := git(run, env, wt, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, LockName), os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if stderr != nil {
			holder := "unknown holder"
			if b, _ := os.ReadFile(f.Name()); len(b) > 0 {
				holder = "held by pid " + strings.TrimSpace(string(b))
			}
			fmt.Fprintf(stderr, "waiting for the landing lock %s (%s)\n", f.Name(), holder)
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
			f.Close()
			return nil, fmt.Errorf("flock %s: %w", f.Name(), err)
		}
	}
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	}
	return func() { f.Close() }, nil
}

// PushToBase pushes wt's HEAD onto origin/<base> and proves it landed.
func PushToBase(env []string, wt, base string) error {
	return pushToBase(core.DefaultExec, env, wt, base)
}

func pushToBase(run runner, env []string, wt, base string) error {
	if out, err := git(run, env, wt, "push", "origin", "HEAD:"+base); err != nil {
		if moved.MatchString(out) {
			return fmt.Errorf("%w: %s", ErrRejected, out)
		}
		return err
	}
	if _, err := git(run, env, wt, "fetch", "origin"); err != nil {
		return err
	}
	if _, err := git(run, env, wt, "merge-base", "--is-ancestor", "HEAD", "origin/"+base); err != nil {
		return fmt.Errorf("HEAD is not on origin/%s after the push: %w", base, err)
	}
	return nil
}

// pushBranch pushes wt's branch to its own name on origin. A landing run again
// may have rebased it, so the push is forced, but only over a tip the local
// branch once held: a fetch alone never makes another's commit overwritable.
func pushBranch(run runner, env []string, wt, branch string) error {
	out, err := git(run, env, wt, "push", "--force-with-lease", "--force-if-includes", "origin", branch)
	if err != nil && moved.MatchString(out) {
		return fmt.Errorf("%w: %s", ErrRejected, out)
	}
	return err
}

// LintGreen is the sha wt's green `lint` list last stamped
// (`git rev-parse --git-path flow-lint-green`), empty when none: both
// landings refuse, or re-lint, a HEAD it does not name.
func LintGreen(run func(core.Call) core.Result, env []string, wt string) string {
	return lintGreen(run, env, wt)
}

func lintGreen(run runner, env []string, wt string) string {
	p, err := git(run, env, wt, "rev-parse", "--path-format=absolute", "--git-path", "flow-lint-green")
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// ErrLock is a landing lock Run could not take.
var ErrLock = errors.New("landing lock")

// ErrStaleLint is a HEAD the worktree's flow-lint-green stamp does not name,
// with no Landing.Lint to run the list on it.
var ErrStaleLint = errors.New("stale lint stamp")

// Landing is one push of a worktree's HEAD onto origin/<Base>, the sequence
// both landings run: under the landing lock, Sync, the lint check, BeforePush
// and PushToBase; a rejected push re-syncs, re-checks lint and pushes once
// more. Every hook may be nil.
type Landing struct {
	Env  []string
	Wt   string
	Base string
	// Branch, when set, is wt's own branch, pushed to origin under its name
	// instead of HEAD onto origin/<Base>, which then stays as it is.
	Branch string
	Stderr io.Writer // the lock's waiting line
	// Sync brings HEAD onto origin/<Base>; it runs first and again after a
	// rejection. nil: `git fetch origin` and `git rebase origin/<Base>`.
	Sync func(retry bool) error
	// Check runs after each Sync, on the synced HEAD (the scratch check).
	Check func(head string) error
	// Lint runs the lint list on a HEAD flow-lint-green does not name;
	// nil refuses that HEAD with ErrStaleLint. Skipped when NeedLint answers
	// false; its error stops the landing.
	Lint     func() error
	NeedLint func() (bool, error)
	// BeforePush runs before each push attempt.
	BeforePush func(retry bool) error
	// Exec runs every git command; nil is core.DefaultExec.
	Exec runner
}

// Landed is what a successful Run pushed: HEAD, the origin/<Base> it was
// synced onto, and whether the one retry was needed.
type Landed struct {
	Head, Base string
	Retried    bool
}

// Run lands l. A second rejection is returned wrapping ErrRejected with
// Retried set; the other errors are the hooks' own or name the git step.
func (l Landing) Run() (Landed, error) {
	run := l.Exec
	release, err := lock(run, l.Env, l.Wt, l.Stderr)
	if err != nil {
		return Landed{}, fmt.Errorf("%w: %w", ErrLock, err)
	}
	defer release()
	var got Landed
	for {
		if err := l.sync(run, got.Retried); err != nil {
			return got, err
		}
		if got.Base, err = git(run, l.Env, l.Wt, "rev-parse", "origin/"+l.Base); err != nil {
			return got, err
		}
		if got.Head, err = git(run, l.Env, l.Wt, "rev-parse", "HEAD"); err != nil {
			return got, err
		}
		if l.Check != nil {
			if err := l.Check(got.Head); err != nil {
				return got, err
			}
		}
		need := true
		if l.NeedLint != nil {
			var err error
			if need, err = l.NeedLint(); err != nil {
				return got, err
			}
		}
		if need && lintGreen(run, l.Env, l.Wt) != got.Head {
			if l.Lint == nil {
				return got, fmt.Errorf("%w: HEAD %s is not the commit a green lint list stamped (flow-lint-green holds %q)", ErrStaleLint, got.Head, lintGreen(run, l.Env, l.Wt))
			}
			if err := l.Lint(); err != nil {
				return got, err
			}
		}
		if l.BeforePush != nil {
			if err := l.BeforePush(got.Retried); err != nil {
				return got, err
			}
		}
		if l.Branch != "" {
			err = pushBranch(run, l.Env, l.Wt, l.Branch)
		} else {
			err = pushToBase(run, l.Env, l.Wt, l.Base)
		}
		if err == nil || got.Retried || !errors.Is(err, ErrRejected) {
			return got, err
		}
		if l.Stderr != nil {
			fmt.Fprintln(l.Stderr, err)
		}
		got.Retried = true
	}
}

func (l Landing) sync(run runner, retry bool) error {
	if l.Sync != nil {
		return l.Sync(retry)
	}
	return rebase(run, l.Env, l.Wt, l.Base)
}

// Rebase is Landing's default Sync: `git fetch origin`, then `git rebase
// origin/<base>`, a failing rebase left in place to be resolved.
func Rebase(run func(core.Call) core.Result, env []string, wt, base string) error {
	return rebase(run, env, wt, base)
}

func rebase(run runner, env []string, wt, base string) error {
	if _, err := git(run, env, wt, "fetch", "origin"); err != nil {
		return err
	}
	if _, err := git(run, env, wt, "rebase", "origin/"+base); err != nil {
		return fmt.Errorf("%w: %w", ErrConflict, err)
	}
	return nil
}

// ErrConflict is a failing `git rebase` in Rebase, left in place.
var ErrConflict = errors.New("rebase stopped")
