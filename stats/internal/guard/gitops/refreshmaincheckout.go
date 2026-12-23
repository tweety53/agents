package gitops

import (
	"bytes"
	"fmt"
	"io"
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
// checked before anything moves; then `git merge --ff-only origin/<base>`;
// then, after a fast-forward, the `## post-land` command.
//
// POST-LAND. The `## post-land` section of the main checkout's committed
// .flow/project.md, read through project-get: the lines of its fences run
// as one `bash -e` script in the main checkout, with FLOW_POST_LAND_FROM and
// FLOW_POST_LAND_TO set to the old and new commit. No section: nothing runs.
//
// Exit codes:
//   0  REFRESH-DONE: <path> fast-forwarded <old> -> <new>
//      REFRESH-CURRENT: <path> already at <tip> (nothing to do)
//   1  REFRESH-REFUSED: <path> <reason> — nothing touched. Reasons: is
//      detached; is on <branch>, not <base>; has tracked changes (any
//      modified, staged or unmerged entry); has no origin/<base>; has <base>
//      commits origin/<base> lacks (local <base> is not an ancestor of
//      origin/<base>)
//   2  usage; or cannot answer — a git read or the merge fails outright
//      (an unborn HEAD), git's own message on stderr; or, after
//      REFRESH-DONE, `## post-land` cannot be read, or
//      POST-LAND-FAILED: <path> — exit <n> (the command's output on stderr)
//
// Untracked files are never touched; a fast-forward that would overwrite
// one fails in git itself, exit 2.

// RefreshMainCheckout is run 2's main-checkout refresh, called in process by
// integrate-change cleanup (no Registry key names it): the comment above is
// the contract -- 0 REFRESH-DONE or REFRESH-CURRENT, 1
// REFRESH-REFUSED with nothing touched, 2 usage or cannot answer, every
// verdict on stdout. A git read that fails outright -- an unborn HEAD -- is
// exit 2 with git's own message on stderr.
func RefreshMainCheckout(args []string, env core.Env, stdout, stderr io.Writer) int {
	if len(args) != 2 || !core.IsDir(core.CleanAbs(env, args[0])) {
		fmt.Fprintln(stderr, "usage: refresh-main-checkout <main-checkout> <base>")
		core.Reason(env, "usage")
		return 2
	}
	repo, base := args[0], args[1]
	git := core.Git(env, 0)
	// g is git -C <repo>, its stderr reaching the caller.
	g := func(a ...string) (string, bool) {
		r := git(append([]string{"-C", repo}, a...)...)
		stderr.Write(r.Stderr)
		return core.Trimmed(r)
	}
	refuse := func(reason string) int {
		fmt.Fprintf(stdout, "REFRESH-REFUSED: %s %s — nothing touched\n", repo, reason)
		core.Reason(env, "refresh-refused")
		return 1
	}

	// The bounded, credential-free fetch resolve-base-branch.sh runs: no
	// credential prompt, chatter swallowed, and a failed fetch is not this
	// guard's failure -- a stale origin/<base> only means a smaller step.
	git("-C", repo, "-c", "core.askpass=true", "fetch", "--quiet", "origin")

	cur, _ := core.Trimmed(git("-C", repo, "symbolic-ref", "-q", "--short", "HEAD"))
	if cur == "" {
		return refuse("is detached")
	}
	if cur != base {
		return refuse("is on " + cur + ", not " + base)
	}
	// Any tracked entry -- modified, staged or unmerged -- is work the
	// fast-forward could collide with; untracked files are git's own concern.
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
	remote, _ := core.Trimmed(git("-C", repo, "rev-parse", "-q", "--verify", "--short", "refs/remotes/origin/"+base))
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
	if git("-C", repo, "merge-base", "--is-ancestor", "HEAD", "refs/remotes/origin/"+base).Code != 0 {
		return refuse("has " + base + " commits origin/" + base + " lacks")
	}
	if status != "" {
		return refuse("has tracked changes")
	}
	if _, ok := g("merge", "--ff-only", "-q", "refs/remotes/origin/"+base); !ok {
		core.Reason(env, "fast-forward-failed")
		return 2
	}
	fmt.Fprintf(stdout, "REFRESH-DONE: %s fast-forwarded %s -> %s\n", repo, tip, remote)
	return postLand(env, repo, tip, remote, stdout, stderr)
}

// postLand runs the main checkout's `## post-land` command after a
// fast-forward from commit from to commit to, returning the guard's exit code.
func postLand(env core.Env, repo, from, to string, stdout, stderr io.Writer) int {
	var body, diag bytes.Buffer
	switch core.Nested("project-get", []string{repo, "post-land"}, env, &body, &diag) {
	case 0:
		stderr.Write(diag.Bytes())
	case 1: // no config or no section
		return 0
	default:
		stderr.Write(diag.Bytes())
		core.Reason(env, "post-land-unreadable")
		return 2
	}
	cmds := Fenced(body.String())
	if len(cmds) == 0 {
		return 0
	}
	r := core.Runner(env)(core.Call{
		Name:     "bash",
		Args:     []string{"-e", "-c", strings.Join(cmds, "\n")},
		Dir:      core.CleanAbs(env, repo),
		Env:      append(slices.Clip(core.ChildEnv(env)), "FLOW_POST_LAND_FROM="+from, "FLOW_POST_LAND_TO="+to),
		Combined: true,
	})
	if r.Code != 0 {
		stderr.Write(r.Stdout)
		fmt.Fprintf(stdout, "POST-LAND-FAILED: %s — exit %d\n", repo, r.Code)
		core.Reason(env, "post-land-failed")
		return 2
	}
	return 0
}
