package integrate

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// MainCheckoutDrift reads a main checkout's drift. Drift.Print writes
// `DRIFT-BRANCH: <path> — on <branch or (detached HEAD)>, not <default>` and/or
// `DRIFT-DIRTY: <path> — <n> entries`, else `DRIFT-CLEAN: <path> — <default>`.
// Behind the default branch is not drift (cleanup refreshes it); untracked files are.

// Drift is one main checkout's drift reading: Root its physical path,
// Branch its current branch (`(detached HEAD)` when detached), Default the
// branch origin/HEAD names, Entries its `git status --porcelain` count.
type Drift struct {
	Root, Branch, Default string
	Entries               int
}

// OffBranch is DRIFT-BRANCH, Dirty is DRIFT-DIRTY; Clean is neither.
func (d Drift) OffBranch() bool { return d.Branch != d.Default }
func (d Drift) Dirty() bool     { return d.Entries != 0 }
func (d Drift) Clean() bool     { return !d.OffBranch() && !d.Dirty() }

// Print writes the findings, then the verdict line, as the contract above
// names them.
func (d Drift) Print(w io.Writer) {
	if d.OffBranch() {
		fmt.Fprintf(w, "DRIFT-BRANCH: %s — on %s, not %s\n", d.Root, d.Branch, d.Default)
	}
	if d.Dirty() {
		fmt.Fprintf(w, "DRIFT-DIRTY: %s — %d entries\n", d.Root, d.Entries)
	}
	if d.Clean() {
		fmt.Fprintf(w, "DRIFT-CLEAN: %s — %s\n", d.Root, d.Default)
	}
}

// MainCheckoutDrift reads one main checkout's drift. An error, with nothing
// printed, is a checkout it cannot read (no directory, repository, resolvable
// origin/HEAD or status), never a verdict. git reads are silenced: the error
// names the whole refusal.
func MainCheckoutDrift(env core.Env, path string) (Drift, error) {
	die := func(format string, a ...any) (Drift, error) {
		return Drift{}, fmt.Errorf(format, a...)
	}
	// The verdict names the physical path: `..` is cleaned lexically, then every
	// symlink resolves. Search permission is checked, which a bare stat does not.
	root, err := filepath.EvalSymlinks(core.CleanAbs(env, path))
	if err != nil || !core.IsDir(root) || syscall.Access(root, 1) != nil {
		return die("%s is not a directory", path)
	}
	git := core.Git(env, 0)
	if git("-C", root, "rev-parse", "--git-dir").Code != 0 {
		return die("%s is not a git repository", root)
	}

	// The default branch is what refs/remotes/origin/HEAD names; with no such ref
	// the reading cannot answer rather than guessing `main`.
	def, ok := core.Trimmed(git("-C", root, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"))
	if !ok {
		return die("%s has no resolvable refs/remotes/origin/HEAD — the default branch cannot be named", root)
	}
	def = strings.TrimPrefix(def, "refs/remotes/origin/")
	// A symbolic ref can dangle -- `git update-ref -d` on the branch it
	// points at leaves the symref behind -- and a name that resolves to
	// nothing is not an answer. Verify the target before trusting it.
	if git("-C", root, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+def+"^{commit}").Code != 0 {
		return die("%s's refs/remotes/origin/HEAD dangles — %s does not resolve", root, def)
	}

	branch, ok := core.Trimmed(git("-C", root, "branch", "--show-current"))
	if !ok {
		return die("cannot read the current branch of %s", root)
	}
	if branch == "" {
		branch = "(detached HEAD)"
	}

	// One cheap read; untracked files count as drift, so the flag is pinned
	// against status.showUntrackedFiles.
	status, ok := core.Trimmed(git("-C", root, "status", "--porcelain", "--untracked-files=normal"))
	if !ok {
		return die("cannot read the status of %s", root)
	}
	entries := 0
	if status != "" {
		entries = strings.Count(status, "\n") + 1
	}

	return Drift{Root: root, Branch: branch, Default: def, Entries: entries}, nil
}
