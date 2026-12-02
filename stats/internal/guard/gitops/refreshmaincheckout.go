package gitops

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// The contract below moved here from the header of the deleted
// scripts/refresh-main-checkout.sh shim (KAN-1058).
//
// flow-guard refresh-main-checkout — fast-forward a main checkout onto origin/<base>
// once a change has landed there, and only when nothing in it can be lost.
//
// WHY. /flow's last step brings the operator's main checkout forward so it
// shows the landed change. Nothing in the pipeline moves the local <base>
// ref any more — every change lands from its own apply worktree, as a push
// of its branch or a forge merge — so there is no stale index to repair,
// only a checkout behind its remote; the old reset path for a ref moved
// under the checkout is gone with the landing worktree that moved it.
//
// Usage:
//   flow-guard refresh-main-checkout <main-checkout> <base>
//
// In order: the bounded, credential-free fetch flow-guard resolve-base-branch runs
// (`-c core.askpass=true fetch --quiet origin`, its failure ignored — a
// stale origin/<base> only means a smaller step); then every refusal below,
// checked before anything moves; then the landed-copies discard; then
// `git merge --ff-only origin/<base>`.
//
// LANDED COPIES (KAN-926). Drift landed on origin/<base> from another
// worktree leaves the main checkout holding uncommitted copies of exactly
// what the fast-forward brings, and git's merge refuses to overwrite them.
// When every tracked change is such a copy — each changed path's worktree
// content, and its index content wherever staged, byte-identical to
// origin/<base>, with no unmerged entry — those paths alone are restored to
// HEAD (`git restore --source=HEAD --staged --worktree -- <paths>`) and the
// fast-forward writes the same bytes back: nothing is lost. Any path that
// differs refuses the whole set, every copy kept; so does any path with a
// `filter` attribute, whose clean filter compares only what it keeps; so
// does an untracked path origin/<base> adds, before anything is restored.
//
// Exit codes:
//   0  REFRESH-DISCARDED: <path> <n> tracked paths identical to origin/<base>
//      — before REFRESH-DONE, when landed copies were restored
//      REFRESH-DONE: <path> fast-forwarded <old> -> <new>
//      REFRESH-CURRENT: <path> already at <tip> (nothing to do)
//      FLOWD-RESTARTED: <path>/stats — after REFRESH-DONE, when <old>..<new>
//      moved a stats/ path and <path>/stats/Makefile and stats/cmd/flowd exist: `make -C
//      <path>/stats restart` ran
//   1  REFRESH-REFUSED: <path> <reason> — nothing touched. Reasons: is
//      detached; is on <branch>, not <base>; has tracked changes (any
//      modified, staged or unmerged entry not a landed copy above); has no
//      origin/<base>; has untracked <p> origin/<base> adds (only when
//      landed copies would be discarded); has <base>
//      commits origin/<base> lacks (local <base> is not an ancestor of
//      origin/<base>)
//   2  usage; or cannot answer — a git read or the merge fails outright
//      (an unborn HEAD), git's own message on stderr; or, after
//      REFRESH-DONE, FLOWD-RESTART-FAILED: make -C <path>/stats restart
//      exited <n> — run it by hand (make's output on stderr)
//
// Untracked files are never touched; a fast-forward that would overwrite
// one fails in git itself, exit 2.

// refreshMainCheckout is `flow-guard refresh-main-checkout`: the comment above is the contract -- 0 REFRESH-DONE or REFRESH-CURRENT, 1
// REFRESH-REFUSED with nothing touched, 2 usage or cannot answer, every
// verdict on stdout. A git read that fails outright -- an unborn HEAD -- is
// exit 2 with git's own message on stderr.
func init() {
	core.Registry["refresh-main-checkout"] = refreshMainCheckout
}

func refreshMainCheckout(args []string, env core.Env, stdout, stderr io.Writer) int {
	if len(args) != 2 || !core.IsDir(core.CleanAbs(env, args[0])) {
		fmt.Fprintln(stderr, "usage: flow-guard refresh-main-checkout <main-checkout> <base>")
		core.Reason(env, "usage")
		return 2
	}
	repo, base := args[0], args[1]
	git := core.EnvGit(env)
	// g is git -C <repo>, its stderr reaching the caller.
	g := func(a ...string) (string, bool) {
		cmd := git(append([]string{"-C", repo}, a...)...)
		cmd.Stderr = stderr
		return core.Capture(cmd)
	}
	refuse := func(reason string) int {
		fmt.Fprintf(stdout, "REFRESH-REFUSED: %s %s — nothing touched\n", repo, reason)
		core.Reason(env, "refresh-refused")
		return 1
	}

	// The bounded, credential-free fetch resolve-base-branch.sh runs: no
	// credential prompt, chatter swallowed, and a failed fetch is not this
	// guard's failure -- a stale origin/<base> only means a smaller step.
	_ = git("-C", repo, "-c", "core.askpass=true", "fetch", "--quiet", "origin").Run()

	cur, _ := core.Capture(git("-C", repo, "symbolic-ref", "-q", "--short", "HEAD"))
	if cur == "" {
		return refuse("is detached")
	}
	if cur != base {
		return refuse("is on " + cur + ", not " + base)
	}
	// Any tracked entry -- modified, staged or unmerged -- is work the
	// fast-forward could collide with, unless it is a landed copy (below);
	// untracked files are git's own concern.
	status, ok := g("status", "--porcelain", "--untracked-files=no")
	if !ok {
		core.Reason(env, "git-failed")
		return 2
	}
	tip, ok := g("rev-parse", "--short", "HEAD")
	if !ok {
		core.Reason(env, "git-failed")
		return 2
	}
	remote, _ := core.Capture(git("-C", repo, "rev-parse", "-q", "--verify", "--short", "refs/remotes/origin/"+base))
	if remote == "" {
		return refuse("has no origin/" + base)
	}
	if tip == remote {
		if status != "" {
			return refuse("has tracked changes")
		}
		fmt.Fprintf(stdout, "REFRESH-CURRENT: %s already at %s\n", repo, tip)
		return 0
	}
	if err := git("-C", repo, "merge-base", "--is-ancestor", "HEAD", "refs/remotes/origin/"+base).Run(); err != nil {
		return refuse("has " + base + " commits origin/" + base + " lacks")
	}
	if status != "" {
		paths := landedCopies(git, repo, "refs/remotes/origin/"+base)
		if paths == nil {
			return refuse("has tracked changes")
		}
		// Never discard ahead of a fast-forward git would then refuse: a
		// path origin adds that sits here untracked, outside the copies.
		added, _ := g("diff", "--name-only", "-z", "--no-renames", "--diff-filter=A", "HEAD", "refs/remotes/origin/"+base)
		for _, p := range strings.Split(added, "\x00") {
			if p != "" && !slices.Contains(paths, p) && rmcPresent(filepath.Join(core.CleanAbs(env, repo), p)) {
				return refuse("has untracked " + p + " origin/" + base + " adds")
			}
		}
		if _, ok := g(append([]string{"--literal-pathspecs", "restore", "--source=HEAD", "--staged", "--worktree", "--"}, paths...)...); !ok {
			core.Reason(env, "restore-failed")
			return 2
		}
		fmt.Fprintf(stdout, "REFRESH-DISCARDED: %s %d tracked paths identical to origin/%s\n", repo, len(paths), base)
	}
	if _, ok := g("merge", "--ff-only", "-q", "refs/remotes/origin/"+base); !ok {
		core.Reason(env, "fast-forward-failed")
		return 2
	}
	fmt.Fprintf(stdout, "REFRESH-DONE: %s fast-forwarded %s -> %s\n", repo, tip, remote)
	if restartFlowdIfStatsMoved(env, repo, tip, remote, stdout, stderr) != 0 {
		core.Reason(env, "flowd-restart-failed")
		return 2
	}
	return 0
}

// landedCopies returns the tracked paths a dirty main checkout holds when
// every one is byte-identical to ref -- its worktree copy, and its index
// copy wherever one is staged -- the copies a change landed from another
// worktree leaves behind (KAN-926); nil when any path differs, any entry is
// unmerged, or a read fails. An unstaged path's index copy is HEAD's, already
// committed, so restoring exactly these paths to HEAD loses nothing the
// fast-forward does not write back.
func landedCopies(git func(args ...string) *exec.Cmd, repo, ref string) []string {
	if u, ok := core.Capture(git("-C", repo, "ls-files", "--unmerged")); !ok || u != "" {
		return nil
	}
	names := func(cached ...string) ([]string, bool) {
		args := append([]string{"-C", repo, "diff", "--name-only", "-z", "--no-renames"}, cached...)
		out, ok := core.Capture(git(append(args, "HEAD")...))
		var ps []string
		for _, p := range strings.Split(out, "\x00") {
			if p != "" {
				ps = append(ps, p)
			}
		}
		return ps, ok
	}
	// same is `git diff --quiet ref -- paths`: worktree, or with --cached
	// the index, byte-identical to ref at every path.
	same := func(paths []string, cached ...string) bool {
		args := append([]string{"-C", repo, "--literal-pathspecs", "diff", "--quiet"}, cached...)
		return len(paths) == 0 || git(append(append(args, ref, "--"), paths...)...).Run() == nil
	}
	worktree, ok := names()
	staged, ok2 := names("--cached")
	if !ok || !ok2 || !same(staged, "--cached") {
		return nil
	}
	paths := append([]string{}, worktree...)
	for _, p := range staged {
		if !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 || !same(paths) {
		return nil
	}
	// A clean filter compares what it keeps, not the bytes on disk: a lossy
	// one (output stripping, secret scrubbing) would pass differing content
	// as identical, so any filtered path refuses.
	attrs, ok := core.Capture(git(append([]string{"-C", repo, "check-attr", "filter", "-z", "--"}, paths...)...))
	if !ok {
		return nil
	}
	f := strings.Split(attrs, "\x00")
	for i := 2; i < len(f); i += 3 {
		if f[i] != "unspecified" && f[i] != "unset" {
			return nil
		}
	}
	return paths
}

func rmcPresent(p string) bool { _, err := os.Lstat(p); return err == nil }

// restartFlowdIfStatsMoved restarts the live flowd -- `make -C <main>/stats
// restart`, which rebuilds and reinstalls the CLI too -- when old..new in the
// main checkout moved a stats/ path and both <main>/stats/Makefile and
// <main>/stats/cmd/flowd exist -- the latter so another project's stats/
// Makefile is never run. 0 nothing to do or restarted, 1 the
// restart failed, its output relayed.
func restartFlowdIfStatsMoved(env core.Env, main, old, new string, stdout, stderr io.Writer) int {
	diff, _ := core.Capture(core.EnvGit(env)("-C", main, "diff", "--no-renames", "--name-only", old, new))
	moved := false
	for _, p := range strings.Split(diff, "\n") {
		moved = moved || strings.HasPrefix(p, "stats/")
	}
	dir := main + "/stats"
	if _, err := os.Stat(dir + "/Makefile"); !moved || err != nil {
		return 0
	}
	if _, err := os.Stat(dir + "/cmd/flowd"); err != nil {
		return 0
	}
	mk, ok := core.LookPath(env, "make")
	if !ok {
		mk = "make"
	}
	if rc, out := core.RunCombined(env, "", mk, "-C", dir, "restart"); rc != 0 {
		fmt.Fprint(stderr, out)
		fmt.Fprintf(stdout, "FLOWD-RESTART-FAILED: make -C %s restart exited %d — run it by hand\n", dir, rc)
		core.Reason(env, "flowd-restart-failed")
		return 1
	}
	fmt.Fprintf(stdout, "FLOWD-RESTARTED: %s\n", dir)
	return 0
}
