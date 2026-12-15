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
	"strings"
)

// FinishPreflight decides whether /flow should integrate (run 1) or clean up
// (run 2), or refuse because it cannot tell; integrate-change prepare calls it
// with <worktree> <base-ref> <recorded-merge-base|->. Its verdict line:
//   RUN1: <reason>    integrate — the branch has not reached the base branch
//   RUN2: <reason>    clean up  — the branch is merged and nothing is outstanding
//   REFUSE: <reason>  stop and ask the operator
//
// rc 0 whenever a verdict was reached; 2 when the tree cannot be read, so
// "cannot determine" never reads as a verdict.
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

// Preflight is FinishPreflight's answer: Kind is RUN1, RUN2 or REFUSE and
// Line its verdict line.
type Preflight struct {
	Kind, Line string
}

func FinishPreflight(env core.Env, worktree, baseRef, recorded string, stderr io.Writer) (Preflight, int) {
	refuse := func(format string, a ...any) (Preflight, int) {
		return Preflight{Kind: "REFUSE", Line: "REFUSE: " + fmt.Sprintf(format, a...)}, 0
	}
	if !core.IsDir(core.Abs(env, worktree)) {
		fmt.Fprintf(stderr, "check-finish-preflight: %s is not a directory — cannot determine anything\n", worktree)
		core.Reason(env, "not-a-directory")
		return Preflight{}, 2
	}
	git := core.Git(env, 0)
	if git("-C", worktree, "rev-parse", "--git-dir").Code != 0 {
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
	headSHA, ok := core.Trimmed(git("-C", worktree, "rev-parse", "--verify", "--end-of-options", "HEAD^{commit}"))
	if !ok {
		fmt.Fprintf(stderr, "check-finish-preflight: cannot resolve HEAD in %s\n", worktree)
		core.Reason(env, "head-unresolved")
		return Preflight{}, 2
	}
	recordedSHA, ok := core.Trimmed(git("-C", worktree, "rev-parse", "--verify", "--end-of-options", recorded+"^{commit}"))
	if !ok {
		return refuse("recorded merge base '%s' does not resolve in %s", recorded, worktree)
	}

	// (b) HEAD is still the merge base: the branch has no commits of its own.
	//     This MUST be tested before the ancestor test. It reads only HEAD and
	//     the recorded merge base, so it is deliberately answered BEFORE the
	//     base ref is resolved below — an unresolvable base ref must not hide
	//     this shape, which is the one this guard exists to catch.
	if headSHA == recordedSHA {
		return Preflight{Kind: "RUN1", Line: "RUN1: HEAD is still the recorded merge base — the branch has no commits of its own"}, 0
	}

	// Resolve the effective base ref (KAN-88) before testing whether it
	// resolves, so the substitution — not the raw argument — is what gets
	// tested and named. A base ref that does not resolve would make the
	// ancestor test below fail for an environmental reason and read as "not
	// merged" — a RUN1 verdict reached by accident — so it is named instead.
	ref := resolveRemoteBase(git, worktree, baseRef)
	if git("-C", worktree, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}").Code != 0 {
		return refuse("base ref '%s' does not resolve in %s — cannot test whether HEAD reached it", ref, worktree)
	}

	// (c) The ancestor test. Only exit 1 means "not an ancestor"; anything
	//     else is git failing to answer, which must not be read as a RUN1
	//     verdict. git's stderr is discarded so no chatter can prefix the
	//     verdict line for a caller that merges the two streams.
	if rc := git("-C", worktree, "merge-base", "--is-ancestor", "--end-of-options", headSHA, ref).Code; rc == 1 {
		return Preflight{Kind: "RUN1", Line: fmt.Sprintf("RUN1: HEAD is not an ancestor of %s — not merged", ref)}, 0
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
	status, ok := core.Trimmed(git("-C", worktree, "status", "--porcelain", "--untracked-files=normal"))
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
func ResolveRemoteBase(env core.Env, worktree, baseRef string) string {
	return resolveRemoteBase(core.Git(env, 0), worktree, baseRef)
}

func resolveRemoteBase(git func(...string) core.Result, worktree, baseRef string) string {
	if git("-C", worktree, "rev-parse", "--verify", "--end-of-options",
		"refs/remotes/origin/"+baseRef+"^{commit}").Code == 0 {
		return "origin/" + baseRef
	}
	return baseRef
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
	git := core.Git(env, 0)
	run := func(a ...string) (string, bool) {
		r := git(append([]string{"-C", wt}, a...)...)
		return strings.TrimSpace(string(r.Stdout) + string(r.Stderr)), r.Code == 0
	}
	var missing []string
	for _, entry := range []string{".flow/sdd/", ".flow/changes/"} {
		if _, ok := run("check-ignore", "-q", "--no-index", entry); !ok {
			missing = append(missing, entry)
		}
	}
	if len(missing) == 0 {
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
	for _, entry := range missing {
		b = append(b, entry+"\n"...)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		return fail("write .gitignore", err.Error())
	}
	for _, step := range [][]string{
		{"add", ".gitignore"},
		{"rm", "-r", "-q", "--cached", "--ignore-unmatch", ".flow/sdd", ".flow/changes"},
		{"commit", "-q", "-m", "chore: ignore .flow/ scratch", "-m", "Flow-Key: flow.kickoff"},
	} {
		if out, ok := run(step...); !ok {
			return fail("git "+strings.Join(step[:1], " "), out)
		}
	}
	sha, ok := run("rev-parse", "--short=12", "HEAD")
	if !ok {
		return fail("git rev-parse", sha)
	}
	fmt.Fprintf(stdout, "ignore-scratch: committed %s — .flow/sdd/ and .flow/changes/ ignored and untracked\n", sha)
	return 0
}
