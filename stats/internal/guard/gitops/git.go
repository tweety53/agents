package gitops

import (
	"bytes"
	"errors"
	"fmt"
	"github.com/tweety53/agents/stats/internal/guard/core"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// The contract below moved here from the header of the deleted
// scripts/check-base-behind.sh shim (KAN-1058).
//
// flow-guard check-base-behind — compare each worktree's recorded base with the branch
// origin tracks, before a stale base turns into failures (kan-1007: a feature
// base behind develop was papered over by merging develop into the change
// branches, and integrate's reshape folded KAN-1010 into the squash).
//
// Usage: flow-guard check-base-behind <worktree>...
//
// Per worktree: the recorded base is `branch.<current branch>.flowBase`; the
// tracked branch is the branch `refs/remotes/origin/HEAD` names. Once a base is
// recorded, the guard runs `git fetch -q origin`, once per repository, unless a fetch of it
// succeeded within the last 60s (resolve-base-branch's WHY THE FETCH IS SKIPPED); a failing fetch is
// ignored and the refs already on hand are compared. sync-base-behind, which pushes the base, always
// fetches.
//
// Prints to stdout, one block per worktree in argument order:
//   BASE-CURRENT: <wt> — no recorded base
//   BASE-CURRENT: <wt> — <base> is the tracked branch
//   BASE-CURRENT: <wt> — origin/<base> holds every commit of origin/<tracked>
//   BASE-BEHIND: <wt> — origin/<base> lacks <n> commits of origin/<tracked>; sync the base, never merge <tracked> into the change branch (kan-1007):
//     flow-guard sync-base-behind <wt>
// which does the whole sync itself — merge-tree, commit-tree, the push of the base, sync-onto-base —
// so no raw `git push` is ever typed (kan-1156; gitops/git.go).
//
// Exit 0 no BASE-BEHIND, 1 at least one, 2 cannot answer (no argument, a path
// that is not a git worktree, no origin/HEAD, a failing rev-list or
// merge-base) — stdout empty, the cause on stderr.
//
// Go, in flow-guard (stats/internal/guard/gitops/git.go).

// checkBaseBehind is `flow-guard check-base-behind`: the comment above is the contract. Each worktree's recorded base is compared with the
// branch origin/HEAD names (kan-1007).
func init() { core.Registry["check-base-behind"] = checkBaseBehind }

func checkBaseBehind(args []string, env core.Env, stdout, stderr io.Writer) int {
	return baseBehind(args, env, stdout, stderr, false)
}

// baseBehind is check-base-behind; force fetches even after a recent fetch.
func baseBehind(args []string, env core.Env, stdout, stderr io.Writer, force bool) int {
	const prog = "check-base-behind"
	if len(args) == 0 {
		fmt.Fprintf(stderr, "%s: usage: flow-guard check-base-behind <worktree>...\n", prog)
		core.Reason(env, "usage")
		return 2
	}
	git := core.EnvGit(env)
	var out strings.Builder
	rc := 0
	fetched := map[string]bool{}
	for _, wt := range args {
		if _, ok := core.Capture(git("-C", wt, "rev-parse", "--is-inside-work-tree")); !ok {
			fmt.Fprintf(stderr, "%s: not a git worktree: %s\n", prog, wt)
			core.Reason(env, "not-a-worktree")
			return 2
		}
		branch, _ := core.Capture(git("-C", wt, "symbolic-ref", "--short", "-q", "HEAD"))
		base := ""
		if branch != "" {
			base = RecordedBase(git, wt, branch)
		}
		if base == "" {
			fmt.Fprintf(&out, "BASE-CURRENT: %s — no recorded base\n", wt)
			continue
		}
		// Worktrees of one repository share their origin: fetch it once. A failed fetch compares the refs on hand.
		common, _ := core.Capture(git("-C", wt, "rev-parse", "--path-format=absolute", "--git-common-dir"))
		if !fetched[common] && (force || !fetchedRecently(git, wt)) {
			_ = git("-C", wt, "fetch", "-q", "origin").Run()
			fetched[common] = true
		}
		head, ok := core.Capture(git("-C", wt, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"))
		if !ok {
			fmt.Fprintf(stderr, "%s: %s has no origin/HEAD\n", prog, wt)
			core.Reason(env, "has-no-origin-head")
			return 2
		}
		tracked := strings.TrimPrefix(head, "origin/")
		if base == tracked {
			fmt.Fprintf(&out, "BASE-CURRENT: %s — %s is the tracked branch\n", wt, base)
			continue
		}
		count, ok := core.Capture(git("-C", wt, "rev-list", "--count", "origin/"+base+"..origin/"+tracked))
		n, err := strconv.Atoi(count)
		if !ok || err != nil {
			fmt.Fprintf(stderr, "%s: %s: git rev-list --count origin/%s..origin/%s failed\n", prog, wt, base, tracked)
			core.Reason(env, "rev-list-failed")
			return 2
		}
		if n == 0 {
			fmt.Fprintf(&out, "BASE-CURRENT: %s — origin/%s holds every commit of origin/%s\n", wt, base, tracked)
			continue
		}
		rc = 1
		core.Reason(env, "base-behind")
		fmt.Fprintf(&out, "BASE-BEHIND: %s — origin/%s lacks %d commits of origin/%s; sync the base, never merge %s into the change branch (kan-1007):\n", wt, base, n, tracked, tracked)
		fmt.Fprintf(&out, "  flow-guard sync-base-behind %s\n", wt)
	}
	io.WriteString(stdout, out.String())
	return rc
}

// The contract below moved here from the header of the deleted
// scripts/check-base-moved.sh shim (KAN-1058).
//
// check-base-moved — report how far the base branch has moved under a
// change, and whether the movement overlaps the change's own touched paths.
//
// Arguments: <worktree> <base-ref> <recorded-merge-base|->
//
// Prints ONE verdict line to stdout:
//   CLEAR:  <worktree> — <ref> has not moved since the recorded merge base
//   CLEAR:  <worktree> — the <n> commits <ref> gained since the recorded
//           merge base are all already carried by this branch — nothing to
//           rebase; merge base now <sha>
//   MOVED:  <worktree> — <n> commits on <ref> since the recorded merge base;
//           no overlap with this change's paths
//   MOVED:  <worktree> — <n> commits on <ref> since the recorded merge base;
//           overlaps: <paths>
//   REFUSE: <reason>
//
// Exit 0 whenever a verdict was reached; exit 2 when the tree cannot be read.
// The VERDICT carries the answer, not the exit status — see
// CheckFinishPreflight's header (gitops/git.go) for why this repository separates them
// (design.md: verdict-protocol-matches-siblings). This guard performs no
// fetch of its own: flow-guard resolve-base-branch fetched the worktree when the
// caller resolved the base ref.
//
// Base-ref resolution is shared with CheckFinishPreflight via
// stats/internal/guard/gitops/git.go (design.md: base-moved-is-a-guard), so
// the two guards can never disagree about which ref answers a question about
// the base.
//
// THE CHANGE'S OWN PATHS INCLUDE THE INDEX AND THE WORKING TREE (design.md:
// touched-paths-include-index-and-worktree). Run 1 — the only run this guard
// serves — is reached with work staged and uncommitted by design, so a
// comparison limited to committed history would report "no overlap" for a
// change that does conflict.
//
// Every git invocation whose failure would otherwise be read as an answer is
// captured into a variable and checked on its own line, never piped straight
// into `sort`/`comm`/`wc` — the reasoning CheckFinishPreflight's signal
// (d) comment recorded at d71a2327 (now stats/internal/guard/gitops/git.go's (d)),
// cited rather than restated here. A failing
// invocation is exit 2 with a named message, never a CLEAR.
//
// HOW TO HAND-VERIFY A MOVED VERDICT (KAN-446). Recount the commits yourself
// with `git rev-list <recorded-merge-base>..<ref>`, `<ref>` being the one the
// verdict line names (EFFECTIVE_REF — not always the bare argument), and
// intersect the verdict's `overlaps:` paths with the change's own touched
// paths — which include the index and the working tree, exactly as this guard
// counts them. A stale recorded merge base — one recorded before a rebase
// this pipeline performed — is the known structural cause of a movement that
// is not real. A CLEAR naming carried movement recounts instead with
// `git rev-list <recorded-merge-base>..<ref> ^HEAD` — zero means every commit
// the base gained is already reachable from the branch, the benign cause
// KAN-535 records. That CLEAR also means the recorded merge base is stale —
// most often a rebase an earlier, stopped run made (KAN-924) — so it names
// `git merge-base HEAD <ref>`, the branch's actual fork point, as
// `merge base now <sha>`: the caller's `<rebased-merge-base>` for that
// worktree for the rest of the run.

// CheckBaseMoved is check-base-moved, run in process and printed by CheckFinishPreflight after a RUN1, never a subcommand of its own: the comment above is the contract -- one CLEAR/MOVED/REFUSE verdict line on stdout, exit 0
// whenever a verdict was reached, exit 2 when the tree cannot be read. The
// reasoning for each step, moved here from the bash body it replaced
// (d71a2327), sits beside the code it explains.
func CheckBaseMoved(args []string, env core.Env, stdout, stderr io.Writer) int {
	arg := func(i int) string {
		if i < len(args) {
			return args[i]
		}
		return ""
	}
	worktree, baseRef, recorded := arg(0), arg(1), arg(2)
	if worktree == "" || baseRef == "" || recorded == "" {
		fmt.Fprint(stderr, baseRefUsage("flow-guard check-base-moved"))
		core.Reason(env, "usage")
		return 2
	}
	v := baseMoved(env, worktree, baseRef, recorded, stderr)
	if v.line != "" {
		fmt.Fprintln(stdout, v.line)
	}
	return v.code
}

// bmVerdict is one check-base-moved answer. code is the guard's exit code:
// 0 a verdict was reached, 2 the tree cannot be read (the cause already on
// stderr, line and kind empty). line is the verdict line the guard prints,
// without its newline; kind is its CLEAR/MOVED/REFUSE token; ref is the base
// ref the answer was about, once resolved; overlap is the full sorted overlap
// a MOVED line names -- the line itself cuts it at 10 paths.
type bmVerdict struct {
	code       int
	line, kind string
	ref        string
	overlap    []string
	// mergeBase is the merge base a CLEAR leaves the branch on: the
	// recorded one, or the fork point when the branch already carries the
	// base's new commits.
	mergeBase string
}

// baseMoved is check-base-moved's whole answer for an in-process caller.
func baseMoved(env core.Env, worktree, baseRef, recorded string, stderr io.Writer) bmVerdict {
	cannot := bmVerdict{code: 2}
	verdict := func(kind, ref string, overlap []string, format string, a ...any) bmVerdict {
		return bmVerdict{line: kind + ": " + fmt.Sprintf(format, a...), kind: kind, ref: ref, overlap: overlap}
	}
	if !core.IsDir(core.Abs(env, worktree)) {
		fmt.Fprintf(stderr, "check-base-moved: %s is not a directory — cannot determine anything\n", worktree)
		return cannot
	}
	// The bash exported LC_ALL=C for its whole run; git inherits it here too.
	git := core.EnvGit(env, "LC_ALL=C")
	if git("-C", worktree, "rev-parse", "--git-dir").Run() != nil {
		fmt.Fprintf(stderr, "check-base-moved: %s is not a git worktree — cannot determine anything\n", worktree)
		return cannot
	}

	// No recorded merge base: an honest unknown, never an inferred verdict.
	if recorded == "-" {
		return verdict("REFUSE", "", nil, "no merge base recorded for %s — cannot tell whether the base has moved", worktree)
	}

	// Every ref this guard did not choose itself is passed after
	// --end-of-options, so a value beginning with `-` is read as a ref and
	// rejected rather than parsed as a git option.
	recordedSHA, ok := core.Capture(git("-C", worktree, "rev-parse", "--verify", "--end-of-options", recorded+"^{commit}"))
	if !ok {
		return verdict("REFUSE", "", nil, "recorded merge base '%s' does not resolve in %s", recorded, worktree)
	}

	ref := ResolveRemoteBase(git, worktree, baseRef)
	if git("-C", worktree, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}").Run() != nil {
		return verdict("REFUSE", ref, nil, "base ref '%s' does not resolve in %s — cannot tell whether the base has moved", ref, worktree)
	}

	// Every git invocation whose failure would otherwise be read as an
	// answer is captured and checked on its own, never folded into a
	// sort/intersect — the reasoning check-finish-preflight's signal (d)
	// comment records. A failing invocation is exit 2 with a named message,
	// never a CLEAR. The argv shapes are the bash's exactly: a test stub
	// picks each call out by position.
	rng := recordedSHA + ".." + ref
	count, ok := core.Capture(git("-C", worktree, "rev-list", "--count", "--end-of-options", rng))
	if !ok {
		fmt.Fprintf(stderr, "check-base-moved: cannot count commits between %s and %s in %s\n", recordedSHA, ref, worktree)
		return cannot
	}
	if count == "0" {
		v := verdict("CLEAR", ref, nil, "%s — %s has not moved since the recorded merge base", worktree, ref)
		v.mergeBase = recorded
		return v
	}

	// Movement entirely satisfied by commits this branch already carries
	// (KAN-535) — the same commit objects landed upstream by another route
	// while the change was in flight — needs no rebase: rebasing over it
	// replays nothing, so it reads as CLEAR even though the base moved.
	// `^HEAD` rides after --end-of-options as rev syntax (`^rev` is a rev,
	// not an option).
	uncarried, ok := core.Capture(git("-C", worktree, "rev-list", "--count", "--end-of-options", rng, "^HEAD"))
	if !ok {
		fmt.Fprintf(stderr, "check-base-moved: cannot count uncarried commits between %s and %s in %s\n", recordedSHA, ref, worktree)
		return cannot
	}
	if uncarried == "0" {
		// The recorded merge base is stale here -- most often a rebase an
		// earlier, stopped run made (KAN-924) -- so the line names the
		// branch's actual fork point, which the run carries forward as this
		// worktree's <rebased-merge-base> (skills/flow/land.md). A
		// reshape from the stale one would fold base commits into the change.
		fork, ok := core.Capture(git("-C", worktree, "merge-base", "--end-of-options", "HEAD", ref))
		if !ok {
			fmt.Fprintf(stderr, "check-base-moved: cannot find the merge base of HEAD and %s in %s\n", ref, worktree)
			return cannot
		}
		v := verdict("CLEAR", ref, nil, "%s — the %s commits %s gained since the recorded merge base are all already carried by this branch — nothing to rebase; merge base now %s", worktree, count, ref, fork)
		v.mergeBase = fork
		return v
	}

	moved, ok := core.Capture(git("-C", worktree, "diff", "--no-renames", "--name-only", "--end-of-options", rng))
	if !ok {
		fmt.Fprintf(stderr, "check-base-moved: cannot list paths changed on %s in %s\n", ref, worktree)
		return cannot
	}

	// The change's own paths (design.md: touched-paths-include-index-and-worktree):
	// the union of what HEAD carries since the recorded merge base, what is
	// staged, and what is unstaged. Run 1 — the only run this guard serves —
	// is reached with work staged and uncommitted by design, so committed
	// history alone would report "no overlap" for a change that conflicts.
	// Three captures, each checked before any is used, so a partial failure
	// can never read as an empty — and therefore clean — set.
	committed, ok := core.Capture(git("-C", worktree, "diff", "--no-renames", "--name-only", "--end-of-options", recordedSHA+"..HEAD"))
	if !ok {
		fmt.Fprintf(stderr, "check-base-moved: cannot list this change's committed paths in %s\n", worktree)
		return cannot
	}
	staged, ok := core.Capture(git("-C", worktree, "diff", "--no-renames", "--name-only", "--cached"))
	if !ok {
		fmt.Fprintf(stderr, "check-base-moved: cannot list this change's staged paths in %s\n", worktree)
		return cannot
	}
	unstaged, ok := core.Capture(git("-C", worktree, "diff", "--no-renames", "--name-only"))
	if !ok {
		fmt.Fprintf(stderr, "check-base-moved: cannot list this change's unstaged paths in %s\n", worktree)
		return cannot
	}

	// `sort -u` and `comm -12` under the bash's LC_ALL=C: byte order, which
	// is what sort.Strings gives, so the listed paths keep its order.
	change := map[string]bool{}
	for _, p := range strings.Split(committed+"\n"+staged+"\n"+unstaged, "\n") {
		change[p] = true
	}
	seen := map[string]bool{}
	var overlap []string
	for _, p := range strings.Split(moved, "\n") {
		if p != "" && change[p] && !seen[p] {
			seen[p] = true
			overlap = append(overlap, p)
		}
	}
	sort.Strings(overlap)

	if len(overlap) == 0 {
		return verdict("MOVED", ref, nil, "%s — %s commits on %s since the recorded merge base; no overlap with this change's paths", worktree, count, ref)
	}
	shown := strings.Join(overlap, ", ")
	if len(overlap) > 10 {
		shown = fmt.Sprintf("%s (+%d more)", strings.Join(overlap[:10], ", "), len(overlap)-10)
	}
	return verdict("MOVED", ref, overlap, "%s — %s commits on %s since the recorded merge base; overlaps: %s", worktree, count, ref, shown)
}

// rbOutcome is one rebaseOntoTip answer. kind is "rebased"; "conflict" --
// the rebase stopped part-way and is left in progress for in-place
// resolution; or "refused" -- git would not start it and no rebase is in
// progress. sha is the tip the rebase ran onto; unmerged is a conflict's
// unmerged paths.
type rbOutcome struct {
	kind     string
	sha      string
	unmerged []string
}

// rebaseOntoTip rebases wt onto ref's tip, resolved to a sha first so a fetch
// landing mid-run moves the ref and never the rebase. Every line git prints
// goes to stderr; the caller owns stdout. An error is a question it cannot
// answer: ref does not resolve, or the tree cannot be read after a failed
// rebase.
func rebaseOntoTip(env core.Env, wt, ref string, stderr io.Writer) (rbOutcome, error) {
	git := core.EnvGit(env)
	sha, ok := core.Capture(git("-C", wt, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}"))
	if !ok {
		return rbOutcome{}, fmt.Errorf("base ref '%s' does not resolve in %s", ref, wt)
	}
	o := rbOutcome{sha: sha}
	cmd := git("-C", wt, "rebase", sha)
	cmd.Stdout, cmd.Stderr = stderr, stderr
	if cmd.Run() == nil {
		o.kind = "rebased"
		return o, nil
	}
	if rebasing, err := inProgress(env, wt, "rebase-merge", "rebase-apply"); err != nil {
		return o, err
	} else if rebasing {
		paths, ok := core.Capture(git("-C", wt, "diff", "--no-renames", "--name-only", "--diff-filter=U"))
		if !ok {
			return o, fmt.Errorf("cannot list the unmerged paths in %s", wt)
		}
		o.kind = "conflict"
		for _, u := range strings.Split(paths, "\n") {
			if u != "" {
				o.unmerged = append(o.unmerged, u)
			}
		}
		return o, nil
	}
	o.kind = "refused"
	return o, nil
}

// inProgress reports whether any of markers (rebase-merge, MERGE_HEAD, …)
// exists at its --git-path in wt: a sequencer operation is in progress.
func inProgress(env core.Env, wt string, markers ...string) (bool, error) {
	for _, f := range markers {
		p, ok := core.Capture(core.EnvGit(env)("-C", wt, "rev-parse", "--git-path", f))
		if !ok {
			return false, fmt.Errorf("git rev-parse --git-path %s refused in %s", f, wt)
		}
		if !strings.HasPrefix(p, "/") {
			p = wt + "/" + p
		}
		if _, err := os.Stat(core.Abs(env, p)); err == nil {
			return true, nil
		}
	}
	return false, nil
}

// check-finish-preflight — decide whether /flow should integrate (run 1) or
// clean up (run 2), or refuse because it cannot tell. No longer a flow-guard
// subcommand: integrate-change prepare calls CheckFinishPreflight in process
// with <worktree> <base-ref> <recorded-merge-base|->.
//
// Prints ONE verdict line to stdout, and after a RUN1 a second, check-base-moved's
// own CLEAR / MOVED / REFUSE line about the same worktree:
//   RUN1: <reason>    integrate — the branch has not reached the base branch
//   RUN2: <reason>    clean up  — the branch is merged and nothing is outstanding
//   REFUSE: <reason>  stop and ask the operator
//
// Exit 0 whenever a verdict was reached; exit 2 when the tree cannot be read.
// The VERDICT carries the answer, not the exit status: an exit-code-only
// protocol makes "cannot determine" indistinguishable from "violation", which
// is the exact confusion this script exists to remove. Exit 2 keeps the
// meaning this repository's other guards give it.
//
// WHY SIGNAL ORDER IS THE WHOLE FIX. A branch with no commits of its own is an
// ancestor of EVERY branch, so `merge-base --is-ancestor` answers "merged" on a
// branch whose work is staged and never committed — the normal IN_PROGRESS
// state, since /flow's implement phase may not commit before a PR exists. Run 2 would then
// archive the change and `git worktree remove --force` the worktree holding all
// of it. Comparing HEAD with the merge base RECORDED IN THE CHANGE RECORD catches
// it; counting commits ahead of the base branch does NOT, because a genuinely
// merged branch is also zero ahead once its commit joins the base branch.
//
// Base-branch resolution is owned by flow-guard resolve-base-branch, not by this
// script — the caller resolves it and passes it in. That guard already
// carries a hard-won assertion against HEAD@{upstream}; a second copy here
// could drift from it.
//
// What THIS script owns (KAN-88, design.md:
// preflight-resolves-remote-tracking): the base ref it was HANDED may name a
// local branch that has fallen behind its remote-tracking counterpart — the
// caller composes `origin/$BASE`, but a caller that regresses to a bare name
// must not silently feed a stale local branch into the RUN1/RUN2 decision.
// EFFECTIVE_REF (resolveRemoteBase in stats/internal/guard/gitops/git.go)
// substitutes `refs/remotes/origin/<base-ref>` for BASE_REF when it resolves
// (design.md: remote-lookup-is-a-preference-not-a-rewrite — a preference, not
// a rewrite: `origin/main` looks up `origin/origin/main`, finds nothing, and
// passes through unchanged); every verdict line names EFFECTIVE_REF rather
// than the raw argument, so each names the ref the test actually ran against.
//
// HOW TO HAND-VERIFY A REFUSE VERDICT (KAN-446). Re-derive the refused signal
// by hand: which of the branch states or the worktree's uncommitted entries
// fired — fix the cause, never the verdict.

// CheckFinishPreflight is check-finish-preflight, run in process by
// integrate-change prepare (records.RetiredGuards), never a subcommand of its own: the comment above is the contract -- one RUN1/RUN2/REFUSE verdict line on
// stdout, exit 0 whenever a verdict was reached, exit 2 when the tree cannot
// be read. The reasoning for each step, moved here from the bash body it
// replaced (d71a2327), sits beside the code it explains.
func CheckFinishPreflight(args []string, env core.Env, stdout, stderr io.Writer) int {
	arg := func(i int) string {
		if i < len(args) {
			return args[i]
		}
		return ""
	}
	worktree, baseRef, recorded := arg(0), arg(1), arg(2)
	if worktree == "" || baseRef == "" || recorded == "" {
		fmt.Fprint(stderr, baseRefUsage("flow-guard check-finish-preflight"))
		core.Reason(env, "usage")
		return 2
	}
	p, rc := FinishPreflight(env, worktree, baseRef, recorded, stderr)
	if rc != 0 {
		return rc
	}
	fmt.Fprintln(stdout, p.Line)
	if p.MovedLine != "" {
		fmt.Fprintln(stdout, p.MovedLine)
	}
	return 0
}

// Preflight is FinishPreflight's answer. Kind is RUN1, RUN2 or REFUSE and
// Line its verdict line. After a RUN1, Moved is check-base-moved's CLEAR,
// MOVED or REFUSE about the same worktree, MovedLine its line, and after a
// CLEAR MergeBase is the merge base the branch now forks from.
type Preflight struct {
	Kind, Line       string
	Moved, MovedLine string
	MergeBase        string
}

// FinishPreflight is CheckFinishPreflight's decision as a value: rc 0 when a
// verdict was reached, 2 when the tree cannot be read (the cause on stderr).
func FinishPreflight(env core.Env, worktree, baseRef, recorded string, stderr io.Writer) (Preflight, int) {
	refuse := func(format string, a ...any) (Preflight, int) {
		return Preflight{Kind: "REFUSE", Line: "REFUSE: " + fmt.Sprintf(format, a...)}, 0
	}
	if !core.IsDir(core.Abs(env, worktree)) {
		fmt.Fprintf(stderr, "check-finish-preflight: %s is not a directory — cannot determine anything\n", worktree)
		core.Reason(env, "not-a-directory")
		return Preflight{}, 2
	}
	git := core.EnvGit(env)
	if git("-C", worktree, "rev-parse", "--git-dir").Run() != nil {
		fmt.Fprintf(stderr, "check-finish-preflight: %s is not a git worktree — cannot determine anything\n", worktree)
		core.Reason(env, "not-a-worktree")
		return Preflight{}, 2
	}

	// (a) No recorded merge base: an honest unknown, never an inferred verdict.
	if recorded == "-" {
		return refuse("no merge base recorded for %s — cannot tell an unmerged branch from a merged one", worktree)
	}

	// Every ref this guard did not choose itself arrives from a change record
	// and is passed after --end-of-options, so a value beginning with `-` is
	// read as a ref and rejected rather than parsed as a git option.
	headSHA, ok := core.Capture(git("-C", worktree, "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}"))
	if !ok {
		fmt.Fprintf(stderr, "check-finish-preflight: cannot resolve HEAD in %s\n", worktree)
		core.Reason(env, "head-unresolved")
		return Preflight{}, 2
	}
	recordedSHA, ok := core.Capture(git("-C", worktree, "rev-parse", "--verify", "--end-of-options", recorded+"^{commit}"))
	if !ok {
		return refuse("recorded merge base '%s' does not resolve in %s", recorded, worktree)
	}

	// (b) HEAD is still the merge base: the branch has no commits of its own.
	//     This MUST be tested before the ancestor test. It reads only HEAD and
	//     the recorded merge base, so it is deliberately answered BEFORE the
	//     base ref is resolved below — an unresolvable base ref must not hide
	//     this shape, which is the one this guard exists to catch.
	if headSHA == recordedSHA {
		return runOne(env, stderr, worktree, baseRef, recorded, "RUN1: HEAD is still the recorded merge base — the branch has no commits of its own")
	}

	// Resolve the effective base ref (KAN-88) before testing whether it
	// resolves, so the substitution — not the raw argument — is what gets
	// tested and named. A base ref that does not resolve would make the
	// ancestor test below fail for an environmental reason and read as "not
	// merged" — a RUN1 verdict reached by accident — so it is named instead.
	ref := ResolveRemoteBase(git, worktree, baseRef)
	if git("-C", worktree, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}").Run() != nil {
		return refuse("base ref '%s' does not resolve in %s — cannot test whether HEAD reached it", ref, worktree)
	}

	// (c) The ancestor test. Only exit 1 means "not an ancestor"; anything
	//     else is git failing to answer, which must not be read as a RUN1
	//     verdict. git's stderr is discarded so no chatter can prefix the
	//     verdict line for a caller that merges the two streams.
	if rc := core.ExitCode(git("-C", worktree, "merge-base", "--is-ancestor", "--end-of-options", headSHA, ref).Run()); rc == 1 {
		return runOne(env, stderr, worktree, baseRef, recorded, fmt.Sprintf("RUN1: HEAD is not an ancestor of %s — not merged", ref))
	} else if rc != 0 {
		fmt.Fprintf(stderr, "check-finish-preflight: merge-base failed in %s (exit %d) — cannot determine anything\n", worktree, rc)
		core.Reason(env, "merge-base-failed")
		return Preflight{}, 2
	}

	// (d) Merged by ancestry, so nothing should be outstanding. Tracked
	//     changes and untracked-unignored files both count; ignored files do
	//     not, because they are disclosed separately at removal time rather
	//     than gating. An unreadable status (a held index lock, a transient
	//     I/O error, a worktree that became unreadable mid-run) is the same
	//     class of failure as an unreadable worktree — exit 2, named — never a
	//     silent 0 that falls through to RUN2, the destructive verdict.
	status, ok := core.Capture(git("-C", worktree, "status", "--porcelain", "--untracked-files=normal"))
	if !ok {
		fmt.Fprintf(stderr, "check-finish-preflight: cannot read the worktree status in %s — cannot determine anything\n", worktree)
		core.Reason(env, "cannot-read-the-worktree-status")
		return Preflight{}, 2
	}
	if status != "" {
		return refuse("%s contains HEAD, but %s has %d uncommitted entries — a merged change should have nothing left to commit",
			ref, worktree, strings.Count(status, "\n")+1)
	}

	return Preflight{Kind: "RUN2", Line: fmt.Sprintf("RUN2: HEAD is an ancestor of %s, differs from the recorded merge base, and the worktree is clean", ref)}, 0
}

// runOne prints a RUN1 verdict and, on the line after it, check-base-moved's
// answer about the same worktree (CLEAR, MOVED or REFUSE, its own grammar): the
// base only matters to a branch that is about to integrate, so one call answers
// both. The base-moved answer is read first, so a tree it cannot read is exit 2
// with nothing on stdout, never a RUN1 without its companion line.
func runOne(env core.Env, stderr io.Writer, worktree, baseRef, recorded, run1 string) (Preflight, int) {
	bm := baseMoved(env, worktree, baseRef, recorded, stderr)
	if bm.code != 0 {
		core.Reason(env, "base-moved-unreadable")
		return Preflight{}, bm.code
	}
	p := Preflight{Kind: "RUN1", Line: run1, Moved: bm.kind, MovedLine: bm.line}
	if bm.kind == "CLEAR" {
		p.MergeBase = bm.mergeBase
	}
	return p, 0
}

// gitops/git.go is the Go home of scripts/lib/resolve-remote-base.sh at d71a2327
// (KAN-88 half 1 hardening, design.md: preflight-resolves-remote-tracking),
// shared by check-base-moved and check-finish-preflight so the two guards can
// never disagree about which ref answers a question about the base, plus the
// plumbing both run git through and the usage message both print.

// baseRefUsage is the usage both guards print, verbatim from their heredocs.
func baseRefUsage(script string) string {
	return "usage: " + script + " <worktree> <base-ref> <recorded-merge-base|->\n" +
		"  <base-ref>  the base branch name, bare (main) or remote-tracking\n" +
		"              (origin/main). The guard prefers refs/remotes/origin/<base-ref>\n" +
		"              when it resolves, so a bare name is never tested against a\n" +
		"              stale local branch.\n"
}

// resolveRemoteBase is resolve_remote_base <worktree> <base-ref>:
// `origin/<base-ref>` when `refs/remotes/origin/<base-ref>` resolves to a
// commit in <worktree>, and <base-ref> unchanged otherwise.
//
// THE LOOKUP IS A PREFERENCE, NOT A REWRITE (design.md:
// remote-lookup-is-a-preference-not-a-rewrite). The correct caller already
// composes `origin/$BASE` itself; feeding that back in must be a no-op.
// `origin/main` looks up `refs/remotes/origin/origin/main`, finds nothing,
// and passes through unchanged — so the contract's own call site, and every
// caller handed a repository with no `origin` remote, keep their behaviour.
//
// Never fails the caller: an unreadable worktree, or a ref that does not
// resolve either way, still yields a value. The caller's own next step
// already refuses a ref that does not resolve, by name — this function only
// ever narrows which name that check tests.
//
// `--end-of-options` on the `rev-parse` so a ref beginning with `-` is read
// as a ref rather than parsed as a git option, matching every other ref
// resolution in this repository's guards. The fixed `refs/remotes/origin/`
// prefix means no input can make the flag observable; a source test pins it.
func ResolveRemoteBase(git func(...string) *exec.Cmd, worktree, baseRef string) string {
	if git("-C", worktree, "rev-parse", "--verify", "--end-of-options",
		"refs/remotes/origin/"+baseRef+"^{commit}").Run() == nil {
		return "origin/" + baseRef
	}
	return baseRef
}

// flow-guard sync-base-behind — the whole base sync check-base-behind prints the commands for, run
// by the guard so no raw `git push` is ever typed (kan-1156: the permission classifier denied that
// push and /flow stalled after /clear).
//
// Usage: flow-guard sync-base-behind <worktree>...
//
// Runs check-base-behind over the worktrees; for each BASE-BEHIND block it merges origin/<tracked>
// into origin/<base> with no checkout (merge-tree, commit-tree), pushes that merge fast-forward to
// <base> — never an empty commit, so never a delete — fetches, and runs sync-onto-base <wt>
// origin/<base> <merge-base>. Every line of those guards is echoed on stdout, then one
// `BASE-SYNCED: <wt> — <base> now holds origin/<tracked>` per worktree.
//
// Exit 0 nothing behind, or every behind base synced; 1 a conflict (merge-tree or sync-onto-base's
// CONFLICT, the latter left mid-rebase as its contract says); 2 anything else, the cause on stderr.
//
// Go, in flow-guard (stats/internal/guard/gitops/git.go).
func init() { core.Registry["sync-base-behind"] = syncBaseBehind }

var sbbBlock = regexp.MustCompile(`(?m)^BASE-BEHIND: (.+) — origin/(\S+) lacks [0-9]+ commits of origin/(\S+);`)

func syncBaseBehind(args []string, env core.Env, stdout, stderr io.Writer) int {
	const prog = "sync-base-behind: "
	if len(args) == 0 {
		fmt.Fprintln(stderr, prog+"usage: flow-guard sync-base-behind <worktree>...")
		core.Reason(env, "usage")
		return 2
	}
	var check bytes.Buffer
	rc := baseBehind(args, env, &check, stderr, true)
	if rc == 0 {
		io.WriteString(stdout, check.String())
		return 0
	}
	if rc != 1 {
		return rc
	}
	git := core.EnvGit(env)
	blocks := sbbBlock.FindAllStringSubmatch(check.String(), -1)
	for _, b := range blocks {
		wt, base, tracked := b[1], b[2], b[3]
		fmt.Fprintf(stdout, "BASE-BEHIND: %s — origin/%s lacks commits of origin/%s\n", wt, base, tracked)
		mb, ok := core.Capture(git("-C", wt, "merge-base", "HEAD", "origin/"+base))
		if !ok {
			fmt.Fprintf(stderr, "%sgit merge-base HEAD origin/%s failed in %s\n", prog, base, wt)
			core.Reason(env, "merge-base-failed")
			return 2
		}
		tree, ok := core.Capture(git("-C", wt, "merge-tree", "--write-tree", "origin/"+base, "origin/"+tracked))
		if !ok {
			fmt.Fprintf(stdout, "BASE-CONFLICT: %s — origin/%s and origin/%s do not merge cleanly; the run resolves it (**Base conflict**, skills/flow/implement.md)\n", wt, base, tracked)
			core.Reason(env, "base-merge-conflict")
			return 1
		}
		merge, ok := core.Capture(git("-C", wt, "commit-tree", tree, "-p", "origin/"+base, "-p", "origin/"+tracked, "-m", "Merge "+tracked+" into "+base))
		if !ok || merge == "" {
			fmt.Fprintf(stderr, "%scommit-tree failed in %s\n", prog, wt)
			core.Reason(env, "commit-tree-failed")
			return 2
		}
		if out, err := git("-C", wt, "push", "origin", merge+":refs/heads/"+base).CombinedOutput(); err != nil {
			fmt.Fprintf(stderr, "%spush of %s to %s failed: %s\n", prog, merge, base, strings.TrimSpace(string(out)))
			core.Reason(env, "push-failed")
			return 2
		}
		_ = git("-C", wt, "fetch", "-q", "origin").Run()
		if _, rc := SyncOntoBase(env, wt, "origin/"+base, mb, false, stdout, stderr); rc != 0 {
			return rc
		}
		fmt.Fprintf(stdout, "BASE-SYNCED: %s — %s now holds origin/%s\n", wt, base, tracked)
	}
	return 0
}

// The contract below moved here from the header of the deleted
// scripts/sync-onto-base.sh shim (KAN-1058).
//
// flow-guard sync-onto-base — sync a finishing worktree onto its base's tip, in a
// guard instead of a hand-typed recipe (KAN-860); its conflict handling is
// **Conflict** in skills/flow/land.md.
//
// Usage:
//
//   flow-guard sync-onto-base <worktree> <base-ref> <merge-base>
//   flow-guard sync-onto-base --resume <worktree> <base-ref> <onto>
//
// <base-ref> is the base branch, bare (main) or remote-tracking
// (origin/main), resolved exactly as flow-guard check-base-moved resolves it; the
// caller has already fetched (flow-guard resolve-base-branch), and this guard fetches
// nothing. Every flow-guard check-base-moved line it reaches is echoed on stdout.
//
// The first form runs flow-guard check-base-moved against <merge-base>:
//   CLEAR  -> `CLEAN: <worktree> — nothing to rebase`, exit 0.
//   MOVED  -> the worktree is rebased onto the base's tip — resolved to a
//             sha first, so a fetch landing mid-run cannot move it.
//             flow-guard check-base-moved then re-runs against
//             that sha; while it answers MOVED (the base moved during the
//             rebase) the rebase runs again, at most 3 rebases in all. Then
//             `REBASED: <worktree> — onto <sha>`, exit 0.
//   A rebase that stops on a conflict prints
//             `CONFLICT: <worktree> — onto <sha>; unmerged: <paths>` and exits
//             1, the worktree left mid-rebase exactly as git left it —
//             resolve in place, then --resume. Each
//             unmerged path that is a PNG under a `*-snapshots/` directory
//             follows as `RECAPTURE: <path>`, in the
//             CONFLICT line's order — resolved by a targeted recapture
//             (skills/flow/land.md), never a stop.
//
// --resume runs once an in-place resolution has finished the rebase: it
// refuses while a rebase is still in progress and unless <onto> — the sha the
// CONFLICT line named — is an ancestor of HEAD, and runs the same re-check
// loop.
//
// Exit 0 CLEAN or REBASED; 1 CONFLICT; 2 everything else — a REFUSE verdict,
// a question it cannot answer, a rebase git refused to start (nothing
// changed), or a base still moving after 3 rebases. Exit 2 means stop and
// ask.
//
// The guard is Go, in this file, over the shared
// baseMoved verdict and rebaseOntoTip core.

// syncOntoBase implements the contract above -- a finishing worktree synced
// onto its base's tip, every
// check-base-moved line echoed on stdout, then one of CLEAN / REBASED (exit
// 0) or CONFLICT (exit 1, left mid-rebase); exit 2 on a REFUSE, a
// question it cannot answer.
func init() {
	core.Registry["sync-onto-base"] = syncOntoBase
}

const (
	sobPrefix = "sync-onto-base: "
	// sobMaxRebases caps the re-check loop: a base still moving after this
	// many rebases is a question for the operator, not another rebase.
	sobMaxRebases = 3
)

func syncOntoBase(args []string, env core.Env, stdout, stderr io.Writer) int {
	refuse := func(id, format string, a ...any) int {
		core.Reason(env, id)
		fmt.Fprintf(stderr, sobPrefix+format+"\n", a...)
		return 2
	}
	resume := len(args) > 0 && args[0] == "--resume"
	if resume {
		args = args[1:]
	}
	if len(args) != 3 || args[0] == "" || args[1] == "" || args[2] == "" {
		return refuse("usage", "usage: flow-guard sync-onto-base [--resume] <worktree> <base-ref> <merge-base|onto>")
	}
	_, rc := SyncOntoBase(env, args[0], args[1], args[2], resume, stdout, stderr)
	return rc
}

// SyncOntoBase is sync-onto-base as a call: onto is the sha a REBASED names,
// empty on CLEAN; rc is the guard's exit code. Its lines go to stdout as the
// guard prints them.
func SyncOntoBase(env core.Env, wt, baseRef, base string, resume bool, stdout, stderr io.Writer) (onto string, rc int) {
	refuse := func(id, format string, a ...any) (string, int) {
		core.Reason(env, id)
		fmt.Fprintf(stderr, sobPrefix+format+"\n", a...)
		return "", 2
	}

	// check echoes one check-base-moved answer; ok is false when the caller
	// must exit 2 (a REFUSE, or the tree could not be read).
	check := func(recorded string) (v bmVerdict, ok bool) {
		v = baseMoved(env, wt, baseRef, recorded, stderr)
		if v.line != "" {
			fmt.Fprintln(stdout, v.line)
		}
		return v, v.code == 0 && v.kind != "REFUSE"
	}

	var v bmVerdict
	var ok bool
	if resume {
		if core.EnvGit(env)("-C", wt, "merge-base", "--is-ancestor", "--end-of-options", base, "HEAD").Run() != nil {
			return refuse("not-an-ancestor-of-head", "%s is not an ancestor of HEAD in %s — the rebase it resumes did not finish onto it", base, wt)
		}
		if busy, err := inProgress(env, wt, "rebase-merge", "rebase-apply", "MERGE_HEAD", "CHERRY_PICK_HEAD"); err != nil {
			return refuse("cannot-read-rebase-state", "%v", err)
		} else if busy {
			return refuse("resume-refused", "resume refused — a rebase/merge/cherry-pick is still in progress in: %s", wt)
		}
		if v, ok = check(base); !ok {
			core.Reason(env, "base-check-failed")
			return "", 2
		}
	} else {
		if v, ok = check(base); !ok {
			core.Reason(env, "base-check-failed")
			return "", 2
		}
		if v.kind == "CLEAR" {
			fmt.Fprintf(stdout, "CLEAN: %s — nothing to rebase\n", wt)
			return "", 0
		}
	}

	// Rebase while the base is MOVED, re-checking against each new tip.
	onto = base
	for n := 0; v.kind == "MOVED"; n++ {
		if n == sobMaxRebases {
			return refuse("moved-again-after-rebases", "%s moved again after %d rebases of %s — stop and ask", v.ref, n, wt)
		}
		o, err := rebaseOntoTip(env, wt, v.ref, stderr)
		if err != nil {
			return refuse("rebase-failed", "%v", err)
		}
		switch o.kind {
		case "conflict":
			fmt.Fprintf(stdout, "CONFLICT: %s — onto %s; unmerged: %s\n", wt, o.sha, strings.Join(o.unmerged, ", "))
			for _, u := range o.unmerged {
				if sobRecapture(u) {
					fmt.Fprintf(stdout, "RECAPTURE: %s\n", u)
				}
			}
			core.Reason(env, "rebase-conflict")
			return "", 1
		case "refused":
			return refuse("rebase-refused", "git refused to rebase %s onto %s — nothing changed", wt, o.sha)
		}
		onto = o.sha
		if v, ok = check(onto); !ok {
			core.Reason(env, "base-check-failed")
			return "", 2
		}
	}

	fmt.Fprintf(stdout, "REBASED: %s — onto %s\n", wt, onto)
	return onto, 0
}

// sobRecapture reports whether an unmerged path is a captured screenshot
// baseline -- a PNG under a Playwright `*-snapshots/` directory: a conflict the caller resolves by a targeted recapture,
// never by merging bytes or stopping to ask.
func sobRecapture(p string) bool {
	if !strings.EqualFold(filepath.Ext(p), ".png") {
		return false
	}
	for _, dir := range strings.Split(filepath.Dir(p), "/") {
		if strings.HasSuffix(dir, "-snapshots") {
			return true
		}
	}
	return false
}

// snapshotTreeState and checkTreeRestored are the post-guard sanity check
// KAN-448 part 1 mechanizes, for the guards that mutate the working tree
// (break-and-prove): snapshot
// `git status --porcelain=v2 --untracked-files=normal` and `git stash list`
// before the first mutation, and check afterwards that the tree still matches
// the snapshot — any NEW stash entry or status line is residue the guard
// names and fails on, instead of leaving a conductor to retry blind (KAN-423's
// incident). They were scripts/lib/post-mutation-check.sh's
// snapshot_tree_state and check_tree_restored until that library was deleted
// (KAN-873); TestPostMutationCheck pins the output, stderr and status the
// library printed at 9cd35da8.
//
// Only NEW entries are drift: a stash entry the snapshot recorded and that is
// still present afterwards is expected, and a deleted entry is not residue.

const postMutationCheckSentinel = "--- post-mutation-check: stash section ---"

// snapshotTreeState is snapshot_tree_state: every `git status
// --porcelain=v2` line, the sentinel, then every `git stash list` line, git's
// own stderr passed through to stderr. The status is the stash list's exit
// code, the bash function's own return.
func SnapshotTreeState(worktree string, stderr io.Writer) (string, int) {
	status, _ := Exec("", nil, stderr, "-C", worktree, "status", "--porcelain=v2", "--untracked-files=normal")
	stash, rc := Exec("", nil, stderr, "-C", worktree, "stash", "list")
	return status + postMutationCheckSentinel + "\n" + stash, rc
}

// checkTreeRestored is check_tree_restored: one finding per new stash entry
// (`new stash entry: ...`), then per unexpected status line (`unexpected
// status line: ...`), against snapshot. The status is 0 when there is none,
// 1 on any drift, 2 when git itself failed on the recompute.
func CheckTreeRestored(worktree, snapshot string, stderr io.Writer) ([]string, int) {
	var snapStatus, snapStash []string
	inStash := false
	for _, line := range strings.Split(snapshot, "\n") {
		switch {
		case line == "":
		case line == postMutationCheckSentinel:
			inStash = true
		case inStash:
			snapStash = append(snapStash, line)
		default:
			snapStatus = append(snapStatus, line)
		}
	}
	nowStatus, rc := Exec("", nil, stderr, "-C", worktree, "status", "--porcelain=v2", "--untracked-files=normal")
	if rc != 0 {
		return nil, 2
	}
	nowStash, rc := Exec("", nil, stderr, "-C", worktree, "stash", "list")
	if rc != 0 {
		return nil, 2
	}
	var findings []string
	for _, line := range strings.Split(nowStash, "\n") {
		if line != "" && !slices.Contains(snapStash, line) {
			findings = append(findings, "new stash entry: "+line)
		}
	}
	for _, line := range strings.Split(nowStatus, "\n") {
		if line != "" && !slices.Contains(snapStatus, line) {
			findings = append(findings, "unexpected status line: "+line)
		}
	}
	if len(findings) > 0 {
		return findings, 1
	}
	return nil, 0
}

// Exec runs git args from dir: stdout returned (and copied to out when it
// is non-nil), stderr to errw, and the `$?` bash would see — git's exit
// status, 128+n when signal n killed it (WaitExitCode, the package's one
// mapping), 127 when git could not run.
func Exec(dir string, out, errw io.Writer, args ...string) (string, int) {
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Stderr = dir, errw
	var buf bytes.Buffer
	cmd.Stdout = &buf
	if out != nil {
		cmd.Stdout = io.MultiWriter(&buf, out)
	}
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return buf.String(), 0
	case errors.As(err, &ee):
		return buf.String(), core.WaitExitCode(ee.ProcessState)
	default:
		return buf.String(), 127
	}
}

// flow-guard ignore-scratch — keep a session's `.superpowers/` scratch out of
// a worktree's commits (kan-1081 self-review, F2: a project that did not
// ignore the directory tracked its edit scripts, and nothing in worktree
// creation changed that).
//
// Usage: flow-guard ignore-scratch <worktree>
//
// When `git -C <worktree> check-ignore -q --no-index .superpowers/` already
// passes, nothing is written. Otherwise, in order:
//  1. a non-empty index (`git diff --cached --quiet` fails) is refused —
//     the commit below commits the index, so a pre-staged path would ride
//     along;
//  2. `.superpowers/` is appended on its own line to `<worktree>/.gitignore`
//     (created when absent; a newline first when the file does not end in
//     one);
//  3. `git add .gitignore`, then `git rm -r -q --cached --ignore-unmatch
//     .superpowers` — every tracked path under it untracked, the files kept
//     on disk;
//  4. `git commit -q -m "chore: ignore .superpowers/ scratch" -m "Flow-Key:
//     flow.kickoff"` — the index, never a pathspec, since a pathspec commit
//     re-reads the scratch from disk;
//  5. one line on stdout: `ignore-scratch: committed <sha12> — .superpowers/
//     ignored and untracked`.
//
// Exit codes: 0 already ignored, or committed; 1 a git step failed or the
// index was not clean (stderr names which; nothing committed); 2 usage (not
// exactly one argument, or <worktree> is not a directory).
func ignoreScratch(args []string, env core.Env, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: flow-guard ignore-scratch <worktree>")
		core.Reason(env, "usage")
		return 2
	}
	wt := args[0]
	if !filepath.IsAbs(wt) && env.Dir != "" {
		wt = filepath.Join(env.Dir, wt)
	}
	if fi, err := os.Stat(wt); err != nil || !fi.IsDir() {
		fmt.Fprintf(stderr, "ignore-scratch: %s is not a directory\n", args[0])
		core.Reason(env, "not-a-directory")
		return 2
	}
	git := core.EnvGit(env)
	run := func(a ...string) (string, bool) {
		out, err := git(append([]string{"-C", wt}, a...)...).CombinedOutput()
		return strings.TrimSpace(string(out)), err == nil
	}
	if _, ok := run("check-ignore", "-q", "--no-index", ".superpowers/"); ok {
		return 0
	}
	fail := func(step, out string) int {
		fmt.Fprintf(stderr, "ignore-scratch: %s failed in %s: %s\n", step, wt, out)
		core.Reason(env, "git-step-failed")
		return 1
	}
	if _, ok := run("diff", "--cached", "--quiet"); !ok {
		fmt.Fprintf(stderr, "ignore-scratch: the staged index in %s is not empty — commit or unstage it first; nothing committed\n", wt)
		core.Reason(env, "staged-index-not-empty")
		return 1
	}
	p := filepath.Join(wt, ".gitignore")
	b, err := os.ReadFile(p)
	if err != nil && !os.IsNotExist(err) {
		return fail("read .gitignore", err.Error())
	}
	if len(b) > 0 && b[len(b)-1] != '\n' {
		b = append(b, '\n')
	}
	if err := os.WriteFile(p, append(b, ".superpowers/\n"...), 0o644); err != nil {
		return fail("write .gitignore", err.Error())
	}
	for _, step := range [][]string{
		{"add", ".gitignore"},
		{"rm", "-r", "-q", "--cached", "--ignore-unmatch", ".superpowers"},
		{"commit", "-q", "-m", "chore: ignore .superpowers/ scratch", "-m", "Flow-Key: flow.kickoff"},
	} {
		if out, ok := run(step...); !ok {
			return fail("git "+strings.Join(step[:1], " "), out)
		}
	}
	sha, ok := run("rev-parse", "--short=12", "HEAD")
	if !ok {
		return fail("git rev-parse", sha)
	}
	fmt.Fprintf(stdout, "ignore-scratch: committed %s — .superpowers/ ignored and untracked\n", sha)
	return 0
}
