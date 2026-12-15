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
// scripts/remove-change-worktrees.sh shim (KAN-1058).
//
// flow-guard remove-change-worktrees — run /flow run 2's Worktree cleanup
// (skills/flow/land.md) for one repository: every
// check on every worktree before anything is removed, then the removals, the
// local branch and the remote branch.
//
// Usage: flow-guard remove-change-worktrees <repo> <name>
//
// The worktrees are the ones `git -C <repo> worktree list --porcelain` lists on
// refs/heads/spectre/<name>, plus every throwaway copy of one, detached or on
// its own flow-copy/ branch (`<worktree>-mutation-<round>`), and every task worktree on a
// `<name>-t<id>` branch. Every `<name>-t<id>` branch is deleted (-D) once the worktrees are gone. A listed worktree whose directory is gone is
// already removed: success, its registration pruned.
//
// First the save gate: an apply worktree holding a file `flow change save`
// keeps — the plan, spectre/changes/<name>/tasks.md or
// .superpowers/sdd/<name>/tasks.md, or .superpowers/sdd/<name>/self-review-context.md,
// each gitignored and so the only copy — is refused, exit 1, with
// "flow change save <name> has not run" when flowd holds no saved copy of that
// file for that worktree's project (`flow change file`); flowd unreachable is
// exit 2.
//
// In order, never removing anything before every check has passed:
//   checks 1-3 on each apply worktree — no uncommitted tracked change; no
//     untracked, unignored file; no commit that exists only here (the base
//     resolved fresh for THIS worktree, in-process as flow-guard resolve-base-branch
//     does). Ignored files go with `--force`, never asked about: everything
//     the run needs was committed earlier in it.
//   every process whose working directory lies inside one of them is stopped
//     (`STOPPED: <pid> <worktree> — <command>` lines, `flow-guard stop-worktree-processes`);
//   `worktree remove --force` for each copy, then `branch -D
//     flow-copy/<its last path element>` when that branch exists, then each
//     apply worktree;
//   `worktree prune`; `branch -d spectre/<name>` (never -D) when it exists,
//     its upstream first set to origin/<base> (the base check 3's
//     resolve-base-branch printed; with every worktree already gone, the
//     base recorded as branch.spectre/<name>.flowBase, else origin/HEAD's)
//     so -d judges against where the change landed, not a pruned
//     origin/spectre/<name> or the not-yet-refreshed main checkout; a
//     refused -d puts the branch's previous upstream back, or unsets it
//     when it had none;
//   and `push origin --delete spectre/<name>`, not gated on the local steps —
//   a "remote ref does not exist" refusal is already gone, and prunes the
//   stale tracking ref with `fetch --prune`.
//
// Prints to stdout, one line each:
//   REFUSED: <worktree> — check <n>: <reason>   a check failed (gate)
//   REMOVED: <worktree> | <worktree> — already gone | spectre/<name>
//   REFUSED: <worktree> — git worktree remove: <git's message>
//   REFUSED: spectre/<name> — git branch -d: <git's message>
//   REMOTE-DELETED: origin/spectre/<name>
//   REMOTE-GONE: origin/spectre/<name>
//   REMOTE-REFUSED: origin/spectre/<name> — <git's message>
//
// Exit 0 every check passed and every removal succeeded (whatever the REMOTE-*
// line says — it is reported); 1 the save gate or a check failed — nothing
// removed — or a removal failed — its entry stays in the change record's
// `worktrees`; 2 cannot answer, with NOTHING on stdout: a usage error, a name
// that is not a plain change name, a <repo> that is not a git repository, its
// worktree list unreadable, or flowd unreachable at the save gate.

// RemoveChangeWorktrees is run 2's worktree cleanup, called in process by
// integrate-change cleanup (no Registry key names it): the comment above is
// the contract. It runs Worktree cleanup
// (skills/flow/land.md) for one repository: checks
// 1-3 on every apply worktree of spectre/<name>, all before anything is
// removed; then the removals, the local branch and the remote branch.
func RemoveChangeWorktrees(args []string, env core.Env, stdout, stderr io.Writer) int {
	refuse := func(id, format string, a ...any) int {
		core.Reason(env, id)
		fmt.Fprintf(stderr, "remove-change-worktrees: "+format+"\n", a...)
		return 2
	}
	if len(args) != 2 {
		return refuse("usage", "usage: remove-change-worktrees <repo> <name>")
	}
	repo, name := core.CleanAbs(env, args[0]), args[1]
	if !core.PlainChangeName(name) {
		return refuse("bad-change-name", "change name %q is not a plain change name", name)
	}
	// LC_ALL=C keeps the remote delete's "remote ref does not exist" in
	// English, the one git message this guard reads.
	git := core.Git(env, 0, "LC_ALL=C")
	if !core.IsDir(repo) || git("-C", repo, "rev-parse", "--git-dir").Code != 0 {
		return refuse("not-a-git-repository", "%s is not a git repository", repo)
	}
	pr := git("-C", repo, "worktree", "list", "--porcelain")
	porcelain := pr.Stdout
	if pr.Code != 0 {
		return refuse("cannot-list-the-worktrees", "cannot list the worktrees of %s", repo)
	}
	listed, copies := ChangeWorktrees(porcelain, name)
	// An already-removed worktree is success: only its registration is left,
	// which the prune below clears.
	var wts, gone []string
	for _, wt := range listed {
		if core.IsDir(wt) {
			wts = append(wts, wt)
		} else {
			gone = append(gone, wt)
		}
	}

	// The save gate (KAN-1073): the change directory and .superpowers/ are
	// gitignored, so a worktree holding the plan (spectre/changes/<name>/ or
	// /flow-fast's .superpowers/sdd/<name>/tasks.md) or the self-review
	// bundle holds its only copy until `flow change save` keeps it in flowd
	// (cmd/flow/change.go's changeSavedFiles). Refused before anything else
	// when flowd holds none of a file the worktree holds.
	saved := []struct{ on, as string }{
		{".flow/changes/" + name + "/tasks.md", "tasks.md"},
		{".flow/sdd/" + name + "/tasks.md", "tasks.md"},
		{".flow/sdd/" + name + "/self-review-context.md", "self-review-context.md"},
		{"spectre/changes/" + name + "/tasks.md", "tasks.md"},
		{".superpowers/sdd/" + name + "/tasks.md", "tasks.md"},
		{".superpowers/sdd/" + name + "/self-review-context.md", "self-review-context.md"},
	}
	for _, wt := range wts {
		for _, f := range saved {
			if !core.IsFile(wt + "/" + f.on) {
				continue
			}
			switch _, errOut, rc := core.Flow(env, false, "change", "file", "-C", wt, name, f.as); rc {
			case 0:
			case 1:
				fmt.Fprintf(stderr, "remove-change-worktrees: flow change save %s has not run — %s holds the only copy of its %s\n", name, wt, f.on)
				core.Reason(env, "change-not-saved")
				return 1
			default:
				return refuse("change-save-unknown", "cannot tell whether flow change save %s has run: %s", name, Flat(string(errOut)))
			}
		}
	}

	failed := false
	fail := func(wt string, check int, format string, a ...any) {
		failed = true
		fmt.Fprintf(stdout, "REFUSED: %s — check %d: %s\n", wt, check, Flat(fmt.Sprintf(format, a...)))
	}
	upstream := "" // origin/<base>, as check 3 resolved it for the first live worktree
	for _, wt := range wts {
		// 1. no uncommitted tracked changes.
		if s, ok := core.Trimmed(git("-C", wt, "status", "--porcelain", "--untracked-files=no")); !ok {
			fail(wt, 1, "git status failed")
		} else if s != "" {
			fail(wt, 1, "uncommitted tracked changes: %s", s)
		}
		// 2. no untracked files git does not already ignore.
		if s, ok := core.Trimmed(git("-C", wt, "ls-files", "--others", "--exclude-standard")); !ok {
			fail(wt, 2, "git ls-files failed")
		} else if s != "" {
			fail(wt, 2, "untracked files: %s", s)
		}
		// 3. no commits that exist only here, against a base resolved fresh
		// for THIS worktree.
		base, msg := rcwOnlyHere(env, git, wt, stderr)
		if msg != "" {
			fail(wt, 3, "%s", msg)
		} else if upstream == "" {
			upstream = "origin/" + base
		}
	}
	if failed {
		core.Reason(env, "removal-failed")
		return 1
	}

	// Then, and only then: every process running from a worktree stops first (a dev stack, a Gradle
	// daemon), then copies before the worktree they were copied from.
	StopProcesses(env, append(slices.Clone(copies), wts...), stdout)
	for _, wt := range append(slices.Clone(copies), wts...) {
		if r := git("-C", repo, "worktree", "remove", "--force", wt); r.Code != 0 {
			failed = true
			fmt.Fprintf(stdout, "REFUSED: %s — git worktree remove: %s\n", wt, Flat(string(combined(r))))
		} else {
			fmt.Fprintf(stdout, "REMOVED: %s\n", wt)
			if err := twDropCopyBranch(env, repo, wt); err != nil {
				failed = true
				fmt.Fprintf(stdout, "REFUSED: %s — %v\n", wt, err)
			}
		}
	}
	for _, wt := range gone {
		fmt.Fprintf(stdout, "REMOVED: %s — already gone\n", wt)
	}
	// Pruned before the branch delete, so a gone worktree's registration
	// does not hold the branch as checked out.
	_ = git("-C", repo, "worktree", "prune")
	// Task branches go whole: their work was merged into the change branch, or was abandoned.
	refs := git("-C", repo, "for-each-ref", "--format=%(refname:short)", "refs/heads/").Stdout
	for _, b := range TaskBranches(string(refs), name) {
		if r := git("-C", repo, "branch", "-D", b); r.Code != 0 {
			failed = true
			fmt.Fprintf(stdout, "REFUSED: %s — git branch -D: %s\n", b, Flat(string(combined(r))))
		} else {
			fmt.Fprintf(stdout, "REMOVED: %s\n", b)
		}
	}
	branch := core.ChangeBranch(name)
	if git("-C", repo, "show-ref", "--verify", "--quiet", "refs/heads/"+branch).Code != 0 &&
		git("-C", repo, "show-ref", "--verify", "--quiet", "refs/heads/"+core.LegacyChangeBranchPrefix+name).Code == 0 {
		branch = core.LegacyChangeBranchPrefix + name
	}
	if git("-C", repo, "show-ref", "--verify", "--quiet", "refs/heads/"+branch).Code == 0 {
		// -d judges against the branch's upstream, else the main checkout's
		// HEAD — which run 2 refreshes only after cleanup, and which a forge
		// merge never moved. Pointing the upstream at origin/<base> first
		// makes -d judge against where the change landed, even after the
		// forge deleted origin/spectre/<name> and a prune removed its ref.
		// With every worktree already gone there is no checkout of the branch
		// for resolve-base-branch to read: the base recorded on the branch,
		// else origin/HEAD's, stands in.
		if upstream == "" {
			upstream, _ = core.Trimmed(git("-C", repo, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"))
			if base := RecordedBase(func(a ...string) (string, bool) { return core.Trimmed(git(a...)) }, repo, branch); base != "" {
				upstream = "origin/" + base
			}
		}
		remote, _ := core.Trimmed(git("-C", repo, "config", "--get", "branch."+branch+".remote"))
		merge, _ := core.Trimmed(git("-C", repo, "config", "--get", "branch."+branch+".merge"))
		if upstream != "" {
			_ = git("-C", repo, "branch", "-q", "--set-upstream-to="+upstream, branch)
		}
		// -d, never -D: it must be free to refuse an unmerged branch.
		if r := git("-C", repo, "branch", "-d", branch); r.Code != 0 {
			failed = true
			fmt.Fprintf(stdout, "REFUSED: %s — git branch -d: %s\n", branch, Flat(string(combined(r))))
			// A surviving branch keeps the upstream it had, never origin/<base>.
			rcwRestoreUpstream(git, repo, branch, remote, merge)
		} else {
			fmt.Fprintf(stdout, "REMOVED: %s\n", branch)
		}
	}

	// The remote delete is not gated on the local one succeeding.
	pushed := git("-C", repo, "push", "origin", "--delete", branch)
	out := combined(pushed)
	switch {
	case pushed.Code == 0:
		fmt.Fprintf(stdout, "REMOTE-DELETED: origin/%s\n", branch)
	case bytes.Contains(out, []byte("remote ref does not exist")):
		// The forge deleted it on merge. Prune the ref it left behind.
		if git("-C", repo, "fetch", "--prune", "--quiet", "origin").Code != 0 {
			fmt.Fprintf(stderr, "remove-change-worktrees: fetch --prune failed in %s — the stale refs/remotes/origin/%s may survive\n", repo, branch)
		}
		fmt.Fprintf(stdout, "REMOTE-GONE: origin/%s\n", branch)
	default:
		fmt.Fprintf(stdout, "REMOTE-REFUSED: origin/%s — %s\n", branch, Flat(string(out)))
	}
	if failed {
		core.Reason(env, "remote-removal-failed")
		return 1
	}
	return 0
}

// rcwOnlyHere is check 3: "" when HEAD is merged into origin/<base> or has
// nothing its upstream lacks, else why not, with the base it resolved. A
// failed lookup never passes.
func rcwOnlyHere(env core.Env, git func(...string) core.Result, wt string, stderr io.Writer) (string, string) {
	var buf bytes.Buffer
	if rc := ResolveBaseBranch([]string{wt}, env, &buf, stderr); rc != 0 {
		return "", fmt.Sprintf("cannot resolve the base branch (resolve-base-branch exit %d) — stop and ask", rc)
	}
	base := strings.TrimSpace(buf.String())
	if git("-C", wt, "merge-base", "--is-ancestor", "HEAD", "origin/"+base).Code == 0 {
		return base, ""
	}
	up, ok := core.Trimmed(git("-C", wt, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{upstream}"))
	if !ok || up == "" {
		return base, "not merged, and no upstream — cannot prove these commits exist anywhere else"
	}
	log, ok := core.Trimmed(git("-C", wt, "log", "--oneline", up+"..HEAD"))
	if !ok {
		return base, "cannot read " + up + "..HEAD"
	}
	if log != "" {
		return base, "commits not on " + up + ": " + log
	}
	return base, ""
}

// rcwRestoreUpstream puts back the branch.<branch>.remote/.merge pair read
// before the upstream was pointed at origin/<base>, or unsets the upstream
// when the branch had none.
func rcwRestoreUpstream(git func(...string) core.Result, repo, branch, remote, merge string) {
	if remote == "" || merge == "" {
		_ = git("-C", repo, "branch", "-q", "--unset-upstream", branch)
		return
	}
	_ = git("-C", repo, "config", "branch."+branch+".remote", remote)
	_ = git("-C", repo, "config", "branch."+branch+".merge", merge)
}

// Flat keeps a multi-line message on its verdict line, its control bytes
// escaped (Sanitize): git output and paths are not this guard's to trust.
func Flat(s string) string {
	return strings.ReplaceAll(strings.TrimRight(core.Sanitize(s), "\n"), "\n", "; ")
}

// combined is r's stdout then its stderr, as `2>&1` reads them.
func combined(r core.Result) []byte {
	return append(append([]byte{}, r.Stdout...), r.Stderr...)
}
