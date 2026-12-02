package integrate

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// MainCheckoutDrift names a main checkout's drift from its expected
// post-merge state, before integrate-change prepare's preflight reaches it.
// Drift.Print writes its findings, then at most one verdict line:
//   DRIFT-BRANCH: <path> — on <branch>, not <default>   not on the default branch
//   DRIFT-DIRTY: <path> — <n> entries                    tracked changes or untracked files present
//   DRIFT-CLEAN: <path> — <default>                      neither finding
//
// DRIFT-BRANCH and DRIFT-DIRTY are findings: either or both may print, in
// that order. DRIFT-CLEAN prints exactly when neither does. A detached HEAD
// is named `on (detached HEAD), not <default>` rather than left blank.
//
// It returns an error, and prints nothing, when the path is not a readable
// directory, is not a git repository, the repository has no resolvable
// `refs/remotes/origin/HEAD`, or `git status` fails there — an inability is
// never reported as a verdict.
//
// WHAT DRIFT MEANS. Every pipeline run works in a worktree, and the main
// checkout's expected state is the post-merge one: on the repository's
// default branch with nothing tracked modified, staged or unmerged — the
// only state from which a landing or a cleanup can proceed and in which
// the checkout reflects what actually landed. kan-574's archive run found
// two "reverse image of a landing" incidents — tracked content silently
// reverted to pre-merge state — and a main checkout left on an unrelated
// feature branch; both were discovered ad hoc, mid-run. This reading names
// both shapes before any work starts.
//
// WHY THE STATUS SHAPE IS THE CONTENT MARKER. `git status --porcelain`
// is the cheap read: one invocation, no object database walk. A checkout that is clean but BEHIND its default branch is
// ordinary not-pulled state, indistinguishable from benign by any local
// marker and never this reading's finding — the cleanup run's own refresh step
// owns bringing the checkout forward. Untracked files count as
// dirty: every pipeline run works in a worktree, so a stray file in a main
// checkout is residue, never state to tolerate.
//
// THE DEFAULT BRANCH is what `refs/remotes/origin/HEAD` points at — the
// repository's own answer, not a name invented here. A repository without
// one cannot answer, so it is an error rather than guessing `main`.
//
// THE VERDICT NAMES THE PHYSICAL PATH, resolved with `cd … && pwd -P`, so a
// caller that passed a symlinked path still sees the real checkout named —
// the same resolution `git worktree list` applies when it prints paths.
//
// HOW TO HAND-VERIFY A DRIFT VERDICT. Run the same reads by hand:
// `git -C <main-checkout> branch --show-current` against the branch
// `git -C <main-checkout> symbolic-ref refs/remotes/origin/HEAD` names with
// its `refs/remotes/origin/` prefix stripped, and
// `git -C <main-checkout> status --porcelain` — those,
// and only those, are the inputs the findings report. A main checkout
// mid-rebase or carrying an unrelated staged file is a typical structural
// cause — fix the cause, never the verdict.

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

// MainCheckoutDrift reads one main checkout's drift; an error is a checkout
// it cannot read, never a verdict. Every git read is silenced: the error
// names the whole of a refusal.
func MainCheckoutDrift(env core.Env, path string) (Drift, error) {
	die := func(format string, a ...any) (Drift, error) {
		return Drift{}, fmt.Errorf(format, a...)
	}
	// THE VERDICT NAMES THE PHYSICAL PATH: `cd "$1" && pwd -P` -- `cd`
	// cleans `..` lexically (its default -L), then every symlink resolves.
	// `cd` also needs search permission, which a bare stat does not test.
	root, err := filepath.EvalSymlinks(core.CleanAbs(env, path))
	if err != nil || !core.IsDir(root) || syscall.Access(root, 1) != nil {
		return die("%s is not a directory", path)
	}
	git := core.EnvGit(env)
	if git("-C", root, "rev-parse", "--git-dir").Run() != nil {
		return die("%s is not a git repository", root)
	}

	// THE DEFAULT BRANCH is what refs/remotes/origin/HEAD points at; with no
	// such ref the reading cannot answer rather than guessing `main`.
	def, ok := core.Capture(git("-C", root, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"))
	if !ok {
		return die("%s has no resolvable refs/remotes/origin/HEAD — the default branch cannot be named", root)
	}
	def = strings.TrimPrefix(def, "refs/remotes/origin/")
	// A symbolic ref can dangle -- `git update-ref -d` on the branch it
	// points at leaves the symref behind -- and a name that resolves to
	// nothing is not an answer. Verify the target before trusting it.
	if git("-C", root, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+def+"^{commit}").Run() != nil {
		return die("%s's refs/remotes/origin/HEAD dangles — %s does not resolve", root, def)
	}

	branch, ok := core.Capture(git("-C", root, "branch", "--show-current"))
	if !ok {
		return die("cannot read the current branch of %s", root)
	}
	if branch == "" {
		branch = "(detached HEAD)"
	}

	// WHY THE STATUS SHAPE IS THE CONTENT MARKER: one cheap read; untracked
	// files count as drift, so the flag is pinned against status.showUntrackedFiles.
	status, ok := core.Capture(git("-C", root, "status", "--porcelain", "--untracked-files=normal"))
	if !ok {
		return die("cannot read the status of %s", root)
	}
	entries := 0
	if status != "" {
		entries = strings.Count(status, "\n") + 1
	}

	return Drift{Root: root, Branch: branch, Default: def, Entries: entries}, nil
}
