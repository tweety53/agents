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
//
//	RUN1: <reason>    integrate — the branch has not reached the base branch
//	RUN2: <reason>    clean up  — the branch is merged and nothing is outstanding
//	REFUSE: <reason>  stop and ask the operator
//
// rc 0 whenever a verdict was reached; 2 when the tree cannot be read, so
// "cannot determine" never reads as a verdict.
//
// HEAD is compared with the recorded merge base before the ancestor test: a
// branch with no commits of its own is an ancestor of every branch, and reading
// it as merged would remove a worktree holding uncommitted work. The caller
// resolves <base-ref>; origin/<base-ref> is preferred when it resolves, and
// every verdict line that names the base names the ref actually tested.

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
	//     Tested before the ancestor test, and before the base ref is resolved,
	//     so an unresolvable base ref cannot hide this shape.
	if headSHA == recordedSHA {
		return Preflight{Kind: "RUN1", Line: "RUN1: HEAD is still the recorded merge base — the branch has no commits of its own"}, 0
	}

	// Resolve the effective base ref first, so the substitution is what gets
	// tested and named. An unresolved base would fail the ancestor test and read
	// as "not merged", a RUN1 reached by accident.
	ref := resolveRemoteBase(git, worktree, baseRef)
	if git("-C", worktree, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}").Code != 0 {
		return refuse("base ref '%s' does not resolve in %s — cannot test whether HEAD reached it", ref, worktree)
	}

	// (c) The ancestor test. Only exit 1 means "not an ancestor"; anything else
	//     is git failing to answer. git's stderr is discarded so nothing prefixes
	//     the verdict line for a caller that merges the streams.
	if rc := git("-C", worktree, "merge-base", "--is-ancestor", "--end-of-options", headSHA, ref).Code; rc == 1 {
		return Preflight{Kind: "RUN1", Line: fmt.Sprintf("RUN1: HEAD is not an ancestor of %s — not merged", ref)}, 0
	} else if rc != 0 {
		fmt.Fprintf(stderr, "check-finish-preflight: merge-base failed in %s (exit %d) — cannot determine anything\n", worktree, rc)
		core.Reason(env, "merge-base-failed")
		return Preflight{}, 2
	}

	// (d) Merged, so nothing should be outstanding: tracked and untracked-unignored
	//     files count, ignored ones are disclosed at removal. An unreadable status
	//     is exit 2, never a fall-through to RUN2, the destructive verdict.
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

// ResolveRemoteBase returns `origin/<base-ref>` when
// `refs/remotes/origin/<base-ref>` resolves to a commit in worktree, else
// baseRef unchanged, so an `origin/<base>` argument passes through. It never
// fails: the caller's own check refuses a ref that does not resolve.
// `--end-of-options` keeps a ref beginning with `-` from parsing as an option.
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

// flow-guard ignore-scratch — keep a session's `.flow/changes/` scratch out of a
// worktree's commits.
//
// Usage: flow-guard ignore-scratch <worktree>
//
// When `check-ignore --no-index` already passes for `.flow/changes/`, nothing is
// written. Otherwise a non-empty index is refused (the commit would carry it);
// else `.flow/changes/` is appended to `<worktree>/.gitignore`, the tracked paths
// under it are untracked (files kept on disk), and the index is committed, never
// a pathspec, which would re-read the scratch from disk. It prints
// `ignore-scratch: committed <sha12> — .flow/changes/ ignored and untracked`.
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
	if _, ok := run("check-ignore", "-q", "--no-index", ".flow/changes/"); ok {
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
	b = append(b, ".flow/changes/\n"...)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		return fail("write .gitignore", err.Error())
	}
	for _, step := range [][]string{
		{"add", ".gitignore"},
		{"rm", "-r", "-q", "--cached", "--ignore-unmatch", ".flow/changes"},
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
	fmt.Fprintf(stdout, "ignore-scratch: committed %s — .flow/changes/ ignored and untracked\n", sha)
	return 0
}
