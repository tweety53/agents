package gitops

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard resolve-base-branch [--no-fetch] <dir> — the single owner of base-branch resolution.
//
// stdout carries the bare branch name and nothing else on success; every refusal writes its
// reason to stderr and leaves stdout empty, so an empty stdout is never read as a base.
//
//	Exit 0  resolved; the name is on stdout.
//	Exit 1  a named refusal: detached HEAD, no base resolved, base equal to the current branch,
//	        a name failing validation (first byte [A-Za-z0-9._], every byte [A-Za-z0-9._/-]),
//	        or a recorded base origin no longer carries.
//	Exit 2  cannot answer: no argument, <dir> absent or not a git worktree, HEAD's ref unreadable.
//	Exit 3  no 'origin' remote — kept apart from 2 so the finish contract tells them apart by code.
//
// A recorded base wins: `branch.<current>.flowBase`, written by kickoff-worktree's <base>, is
// the base ahead of origin/HEAD (then `git remote show origin`'s HEAD branch); HEAD@{upstream}
// is never read — on flow/<name> it is the branch itself. A recorded base origin no longer
// carries (`ls-remote --exit-code` status 2) is refused by name; an unreachable remote never
// refuses.
//
// Every call to origin is bounded at rbbRemoteTimeout (killed once it elapses) and runs with
// `core.askpass=true`: a stalled host counts as unreachable, and a failed fetch still resolves
// the possibly stale origin/HEAD. Each call fetches origin; `--no-fetch` skips that, for a
// caller that has just fetched.
func init() {
	core.Registry["resolve-base-branch"] = ResolveBaseBranch
}

// rbbRemoteTimeout bounds each call resolve-base-branch makes to origin.
var rbbRemoteTimeout = 20 * time.Second

func ResolveBaseBranch(args []string, env core.Env, stdout, stderr io.Writer) int {
	// LC_ALL=C: the `HEAD branch:` line `remote show` prints is never translated.
	git := core.Git(env, 0, "LC_ALL=C")
	fetch := core.Git(env, rbbRemoteTimeout, "LC_ALL=C")
	remote := core.Git(env, rbbRemoteTimeout, "LC_ALL=C", "GIT_TERMINAL_PROMPT=0")

	noFetch := len(args) > 0 && args[0] == "--no-fetch"
	if noFetch {
		args = args[1:]
	}
	dir := ""
	if len(args) > 0 {
		dir = args[0]
	}
	if dir == "" {
		fmt.Fprintln(stderr, "usage: flow-guard resolve-base-branch [--no-fetch] <dir>")
		core.Reason(env, "usage")
		return 2
	}
	if !core.IsDir(core.CleanAbs(env, dir)) {
		fmt.Fprintf(stderr, "resolve-base-branch: %s is not a directory\n", dir)
		core.Reason(env, "not-a-directory")
		return 2
	}
	if git("-C", dir, "rev-parse", "--git-dir").Code != 0 {
		fmt.Fprintf(stderr, "resolve-base-branch: %s is not a git worktree\n", dir)
		core.Reason(env, "not-a-worktree")
		return 2
	}
	if git("-C", dir, "remote", "get-url", "origin").Code != 0 {
		fmt.Fprintf(stderr, "resolve-base-branch: no 'origin' remote configured in %s\n", dir)
		core.Reason(env, "no-origin-remote")
		return 3
	}

	fetched := true
	if !noFetch {
		_, fetched, _ = rbbRemote(fetch("-C", dir, "-c", "core.askpass=true", "fetch", "--quiet", "origin"))
	}

	// A missing origin/HEAD or an unreachable remote is ordinary: only the output is read.
	symref, _ := core.Trimmed(git("-C", dir, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"))
	base := rbbSed(symref, func(l string) (string, bool) {
		return strings.TrimPrefix(l, "origin/"), true
	})
	if base == "" {
		show, _, _ := rbbRemote(remote("-C", dir, "remote", "show", "origin"))
		base = rbbSed(show, func(l string) (string, bool) {
			return strings.CutPrefix(strings.TrimLeft(l, " "), "HEAD branch: ")
		})
	}

	// A failing `branch --show-current` is an unreadable HEAD ref (exit 2), never detached HEAD,
	// where the command succeeds and prints nothing (exit 1).
	cur, ok := core.Trimmed(git("-C", dir, "branch", "--show-current"))
	if !ok {
		fmt.Fprintf(stderr, "resolve-base-branch: could not read the current branch in %s\n", dir)
		core.Reason(env, "cannot-read-current-branch")
		return 2
	}
	cur = strings.TrimRight(strings.ReplaceAll(cur, "\x00", ""), "\n")
	if cur == "" {
		fmt.Fprintf(stderr, "resolve-base-branch: HEAD is detached in %s\n", dir)
		core.Reason(env, "head-detached")
		return 1
	}
	rec := RecordedBase(func(a ...string) (string, bool) { return core.Trimmed(git(a...)) }, dir, cur)
	if rec != "" {
		base = rec
	}
	if base == "" {
		fmt.Fprintf(stderr, "resolve-base-branch: could not resolve a base branch in %s\n", dir)
		core.Reason(env, "could-not-resolve-a-base")
		return 1
	}
	if base == cur {
		fmt.Fprintf(stderr, "resolve-base-branch: base branch '%s' is the same as the current branch — refusing to compare a branch with itself\n", base)
		core.Reason(env, "base-is-current-branch")
		return 1
	}

	// The base flows into refs and git arguments: refused without echoing the untrusted value.
	if !ValidBase(base) {
		fmt.Fprintln(stderr, "resolve-base-branch: the resolved base branch name is invalid")
		core.Reason(env, "base-name-invalid")
		return 1
	}

	// A fetch that just failed already answered "unreachable": no second blocking call.
	if rec != "" && fetched {
		if _, _, rc := rbbRemote(remote("-C", dir, "-c", "core.askpass=true", "ls-remote", "--exit-code", "--heads", "origin", "refs/heads/"+base)); rc == 2 {
			fmt.Fprintf(stderr, "resolve-base-branch: recorded base '%s' is not on origin — point the change at a branch origin has with `git config branch.%s.flowBase <branch>` and re-run\n", base, cur)
			core.Reason(env, "recorded-base-gone")
			return 1
		}
	}

	fmt.Fprintln(stdout, base)
	return 0
}

// RecordedBase is the base kickoff-worktree recorded on branch, or ""
// when none was: `git config branch.<branch>.flowBase`, read through capture
// (`"$(git <args>)"` and whether it exited 0).
func RecordedBase(capture func(args ...string) (string, bool), dir, branch string) string {
	get := func(br string) string {
		rec, _ := capture("-C", dir, "config", "--get", "branch."+br+".flowBase")
		return strings.TrimRight(strings.ReplaceAll(rec, "\x00", ""), "\n")
	}
	if rec := get(branch); rec != "" {
		return rec
	}
	// A request branch `<session>-r<n>` inherits its session branch's base.
	if i := strings.LastIndex(branch, "-r"); i > 0 && rbbDigits(branch[i+2:]) {
		return get(branch[:i])
	}
	return ""
}

// rbbDigits reports whether s is a non-empty run of ASCII digits.
func rbbDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// rbbRemote reads a git call that reaches origin, bounded at
// rbbRemoteTimeout: its stdout as core.Trimmed gives it, whether it succeeded, and
// its exit code. A call that timed out or never started reports failure and
// exit -1, as an unreachable remote does (kan-1132 self-review, F2): its
// partial stdout is never parsed.
func rbbRemote(r core.Result) (string, bool, int) {
	if r.Err != nil {
		return "", false, -1
	}
	o, ok := core.Trimmed(r)
	return o, ok, r.Code
}

// ValidBase reports whether base may reach refs and git arguments: non-empty,
// first byte [A-Za-z0-9._], every byte [A-Za-z0-9._/-].
func ValidBase(base string) bool {
	for i := 0; i < len(base); i++ {
		if !rbbNameByte(base[i], i > 0) {
			return false
		}
	}
	return base != ""
}

// rbbNameByte is the C locale's [A-Za-z0-9._], plus `/` and `-` when rest.
func rbbNameByte(c byte, rest bool) bool {
	switch {
	case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '.', c == '_':
		return true
	case rest:
		return c == '/' || c == '-'
	}
	return false
}

// rbbSed runs a line edit over captured output as `sed` did per line --
// keep reports whether the line is printed (`sed -n …p`) -- and returns the
// result as `$(...)` captured it.
func rbbSed(out string, edit func(string) (string, bool)) string {
	if out == "" {
		return ""
	}
	var kept []string
	for _, l := range strings.Split(out, "\n") {
		if e, keep := edit(l); keep {
			kept = append(kept, e)
		}
	}
	return strings.TrimRight(strings.ReplaceAll(strings.Join(kept, "\n"), "\x00", ""), "\n")
}
