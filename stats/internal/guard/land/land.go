// Package land is the landing code `/flow` and `/flow-interactive` share:
// the landing grant and the push of a branch onto its base.
//
// Grant is the landing grant — an exclusive flock(2) on
// `<git-common-dir>/flow-landing-grant.lock`, the main checkout's
// `.git/flow-landing-grant.lock` for every worktree of the repository. Two
// landings of one repository never interleave their fetch, rebase and push;
// the kernel releases the lock when its holder exits, a crashed one included.
//
// PushToBase pushes HEAD onto origin/<base>, fetches, and proves HEAD is an
// ancestor of the fetched origin/<base>. A rejected push is ErrRejected, so
// a caller can re-sync once; any later failure is an error naming the step.
package land

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// ErrRejected is a push origin refused: the base moved under the landing.
var ErrRejected = errors.New("push rejected")

// LockName is the landing grant's file, in the repository's common git dir.
const LockName = "flow-landing-grant.lock"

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

// Grant blocks until it holds wt's repository's landing grant and returns
// its release.
func Grant(env []string, wt string) (func(), error) {
	dir, err := Git(env, wt, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, LockName), os.O_CREATE|os.O_RDWR, 0o666)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, fmt.Errorf("flock %s: %w", f.Name(), err)
	}
	return func() { f.Close() }, nil
}

// PushToBase pushes wt's HEAD onto origin/<base> and proves it landed.
func PushToBase(env []string, wt, base string) error {
	if out, err := Git(env, wt, "push", "origin", "HEAD:"+base); err != nil {
		return fmt.Errorf("%w: %s", ErrRejected, out)
	}
	if _, err := Git(env, wt, "fetch", "origin"); err != nil {
		return err
	}
	if _, err := Git(env, wt, "merge-base", "--is-ancestor", "HEAD", "origin/"+base); err != nil {
		return fmt.Errorf("HEAD is not on origin/%s after the push: %w", base, err)
	}
	return nil
}
