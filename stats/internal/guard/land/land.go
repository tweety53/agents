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
// coordinator's landing grant in skills/flow-interactive/SKILL.md is a
// different thing: a token one executor holds across steps 5–7.)
//
// PushToBase pushes HEAD onto origin/<base>, fetches, and proves HEAD is an
// ancestor of the fetched origin/<base>. A push origin rejected as not a
// fast-forward is ErrRejected, so a caller can re-sync once; any other
// failure is an error naming the step.
package land

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

// ErrRejected is a push origin refused as not a fast-forward: the base moved
// under the landing.
var ErrRejected = errors.New("push rejected")

// LockName is the landing lock's file, in the repository's common git dir.
const LockName = "flow-landing.lock"

// moved is git push's wording for a ref update refused because the remote
// ref is not an ancestor of what was pushed.
var moved = regexp.MustCompile(`\[rejected\]|non-fast-forward|fetch first`)

// Git runs git in wt with env (nil: the process's own), returning its
// trimmed combined output and an error naming the command on failure.
func Git(env []string, wt string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", wt}, args...)...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil {
		return s, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, s)
	}
	return s, nil
}

// Lock blocks until it holds wt's repository's landing lock and returns its
// release. When another landing holds it, one line on stderr (nil: none)
// names the lock file and the holder's pid before it waits.
func Lock(env []string, wt string, stderr io.Writer) (func(), error) {
	dir, err := Git(env, wt, "rev-parse", "--path-format=absolute", "--git-common-dir")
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
	if out, err := Git(env, wt, "push", "origin", "HEAD:"+base); err != nil {
		if moved.MatchString(out) {
			return fmt.Errorf("%w: %s", ErrRejected, out)
		}
		return err
	}
	if _, err := Git(env, wt, "fetch", "origin"); err != nil {
		return err
	}
	if _, err := Git(env, wt, "merge-base", "--is-ancestor", "HEAD", "origin/"+base); err != nil {
		return fmt.Errorf("HEAD is not on origin/%s after the push: %w", base, err)
	}
	return nil
}

// LintGreen is the sha wt's green `## lint` list last stamped
// (`git rev-parse --git-path flow-lint-green`), empty when none: both
// landings refuse, or re-lint, a HEAD it does not name.
func LintGreen(env []string, wt string) string {
	p, err := Git(env, wt, "rev-parse", "--path-format=absolute", "--git-path", "flow-lint-green")
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
