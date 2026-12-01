package gitops

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard resolve-base-branch [--fetch] <dir> — the single owner of base-branch resolution.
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
// is never read — on spectre/<name> it is the branch itself. A recorded base origin no longer
// carries (`ls-remote --exit-code` status 2) is refused by name; an unreachable remote never
// refuses.
//
// Every call to origin is bounded at rbbRemoteTimeout, its process group killed, and runs with
// `core.askpass=true`: a stalled host counts as unreachable, and a failed fetch still resolves
// the possibly stale origin/HEAD. A full fetch of origin younger than originFreshFor in any of
// the repository's worktrees stands in for this call's own; `--fetch` always fetches, for a
// caller about to push or rebase onto origin/<base>.
func init() {
	core.Registry["resolve-base-branch"] = ResolveBaseBranch
}

// rbbRemoteTimeout bounds each call resolve-base-branch makes to origin.
var rbbRemoteTimeout = 20 * time.Second

func ResolveBaseBranch(args []string, env core.Env, stdout, stderr io.Writer) int {
	// LC_ALL=C: the `HEAD branch:` line `remote show` prints is never translated.
	git := core.EnvGit(env, "LC_ALL=C")

	force := len(args) > 0 && args[0] == "--fetch"
	if force {
		args = args[1:]
	}
	dir := ""
	if len(args) > 0 {
		dir = args[0]
	}
	if dir == "" {
		fmt.Fprintln(stderr, "usage: flow-guard resolve-base-branch [--fetch] <dir>")
		core.Reason(env, "usage")
		return 2
	}
	if !core.IsDir(core.CleanAbs(env, dir)) {
		fmt.Fprintf(stderr, "resolve-base-branch: %s is not a directory\n", dir)
		core.Reason(env, "not-a-directory")
		return 2
	}
	if git("-C", dir, "rev-parse", "--git-dir").Run() != nil {
		fmt.Fprintf(stderr, "resolve-base-branch: %s is not a git worktree\n", dir)
		core.Reason(env, "not-a-worktree")
		return 2
	}
	if git("-C", dir, "remote", "get-url", "origin").Run() != nil {
		fmt.Fprintf(stderr, "resolve-base-branch: no 'origin' remote configured in %s\n", dir)
		core.Reason(env, "no-origin-remote")
		return 3
	}

	fetched := true
	if force || !fetchedRecently(git, dir) {
		_, fetched, _ = rbbRemote(git("-C", dir, "-c", "core.askpass=true", "fetch", "--quiet", "origin"))
	}

	// A missing origin/HEAD or an unreachable remote is ordinary: only the output is read.
	symref, _ := core.Capture(git("-C", dir, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"))
	base := rbbSed(symref, func(l string) (string, bool) {
		return strings.TrimPrefix(l, "origin/"), true
	})
	if base == "" {
		show, _, _ := rbbRemote(core.EnvGit(env, "LC_ALL=C", "GIT_TERMINAL_PROMPT=0")("-C", dir, "remote", "show", "origin"))
		base = rbbSed(show, func(l string) (string, bool) {
			return strings.CutPrefix(strings.TrimLeft(l, " "), "HEAD branch: ")
		})
	}

	// A failing `branch --show-current` is an unreadable HEAD ref (exit 2), never detached HEAD,
	// where the command succeeds and prints nothing (exit 1).
	cur, ok := core.Capture(git("-C", dir, "branch", "--show-current"))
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
	rec := RecordedBase(git, dir, cur)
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
	for i := 0; i < len(base); i++ {
		if !rbbNameByte(base[i], i > 0) {
			fmt.Fprintln(stderr, "resolve-base-branch: the resolved base branch name is invalid")
			core.Reason(env, "base-name-invalid")
			return 1
		}
	}

	// A fetch that just failed already answered "unreachable": no second blocking call.
	if rec != "" && fetched {
		if _, _, rc := rbbRemote(core.EnvGit(env, "LC_ALL=C", "GIT_TERMINAL_PROMPT=0")("-C", dir, "-c", "core.askpass=true", "ls-remote", "--exit-code", "--heads", "origin", "refs/heads/"+base)); rc == 2 {
			fmt.Fprintf(stderr, "resolve-base-branch: recorded base '%s' is not on origin — re-point the change (skills/flow/SKILL.md)\n", base)
			core.Reason(env, "recorded-base-gone")
			return 1
		}
	}

	fmt.Fprintln(stdout, base)
	return 0
}

// originFreshFor is how long a fetch of origin stands in for the next one.
var originFreshFor = 60 * time.Second

// fetchedRecently reports whether a fetch in any worktree of dir's
// repository left a non-empty FETCH_HEAD younger than originFreshFor: the
// repository's own FETCH_HEAD or a linked worktree's, since each worktree
// writes its own while origin's refs are shared. Empty is a failed fetch.
// Only a full fetch of origin counts (fullOriginFetch): a single-ref
// `git fetch origin <ref>` or another remote's fetch leaves origin's other
// refs as old as they were.
func fetchedRecently(git func(...string) *exec.Cmd, dir string) bool {
	common, ok := core.Capture(git("-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir"))
	if !ok {
		return false
	}
	heads, _ := filepath.Glob(filepath.Join(common, "worktrees", "*", "FETCH_HEAD"))
	var url string
	var branches []string
	for _, p := range append(heads, filepath.Join(common, "FETCH_HEAD")) {
		fi, err := os.Stat(p)
		if err != nil || fi.Size() == 0 {
			continue
		}
		if age := time.Since(fi.ModTime()); age < 0 || age >= originFreshFor {
			continue
		}
		body, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if url == "" {
			u, ok := core.Capture(git("-C", dir, "remote", "get-url", "origin"))
			refs, ok2 := core.Capture(git("-C", dir, "for-each-ref", "--format=%(refname:lstrip=3)", "refs/remotes/origin"))
			if !ok || !ok2 {
				return false
			}
			url = fetchURL(strings.TrimSpace(u))
			for _, b := range strings.Fields(refs) {
				if b != "HEAD" {
					branches = append(branches, b)
				}
			}
		}
		if fullOriginFetch(string(body), url, branches) {
			return true
		}
	}
	return false
}

// fullOriginFetch reports whether FETCH_HEAD body was written by a fetch of
// origin (every line's source is url) that listed each of origin's
// remote-tracking branches. A stale remote-tracking branch, deleted
// upstream and never pruned, makes it false: the guard then just fetches.
func fullOriginFetch(body, url string, branches []string) bool {
	listed := map[string]bool{}
	for _, line := range strings.Split(strings.TrimRight(body, "\n"), "\n") {
		f := strings.SplitN(line, "\t", 3)
		if len(f) != 3 {
			return false
		}
		desc, src, ok := strings.Cut(f[2], "' of ")
		if !ok || fetchURL(src) != url {
			return false
		}
		if b, ok := strings.CutPrefix(desc, "branch '"); ok {
			listed[b] = true
		}
	}
	for _, b := range branches {
		if !listed[b] {
			return false
		}
	}
	return len(listed) > 0
}

// fetchURL is url as git writes it into FETCH_HEAD: its user part dropped
// and a trailing "/" and ".git" stripped (git@host:x.git -> host:x).
func fetchURL(url string) string {
	if scheme, rest, ok := strings.Cut(url, "://"); ok {
		if at := strings.Index(rest, "@"); at >= 0 && at < strings.IndexAny(rest+"/", "/") {
			rest = rest[at+1:]
		}
		url = scheme + "://" + rest
	} else if at := strings.Index(url, "@"); at >= 0 && at < strings.IndexAny(url+":/", ":/") {
		url = url[at+1:]
	}
	url = strings.TrimRight(url, "/")
	return strings.TrimSuffix(url, ".git")
}

// recordedBase is the base kickoff-worktree.sh recorded on branch, or ""
// when none was: `git config branch.<branch>.flowBase`.
func RecordedBase(git func(...string) *exec.Cmd, dir, branch string) string {
	rec, _ := core.Capture(git("-C", dir, "config", "--get", "branch."+branch+".flowBase"))
	return strings.TrimRight(strings.ReplaceAll(rec, "\x00", ""), "\n")
}

// DefaultBase is the merge base of HEAD with the change's base, resolved
// offline — the base recorded on the current branch
// (branch.<cur>.flowBase, resolve-base-branch.sh's first answer), else
// origin/HEAD, else origin/main, else main — so close-task never fetches. On
// the default branch itself the base is HEAD.
func DefaultBase(git func(...string) *exec.Cmd, root string) (sha, label string, ok bool) {
	var candidates []string
	if cur, ok := core.Capture(git("-C", root, "branch", "--show-current")); ok && strings.TrimSpace(cur) != "" {
		if rec := RecordedBase(git, root, strings.TrimSpace(cur)); rec != "" {
			candidates = append(candidates, "origin/"+rec)
		}
	}
	if sym, ok := core.Capture(git("-C", root, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")); ok && sym != "" {
		candidates = append(candidates, sym)
	}
	candidates = append(candidates, "origin/main", "main")
	for _, c := range candidates {
		if mb, ok := core.Capture(git("-C", root, "merge-base", "HEAD", c)); ok && mb != "" {
			return mb, "merge-base(HEAD, " + c + ") " + mb[:min(12, len(mb))], true
		}
	}
	return "", "", false
}

// rbbRemote runs a git call that reaches origin, its process group killed
// once rbbRemoteTimeout elapses (rbbRunBounded), and returns its stdout as
// capture does, whether it succeeded, and its exit code. A call that timed
// out or never started reports failure and exit -1, as an unreachable
// remote does (kan-1132 self-review, F2).
func rbbRemote(cmd *exec.Cmd) (string, bool, int) {
	var out strings.Builder
	cmd.Stdout = &out
	if rbbRunBounded(cmd, rbbRemoteTimeout, nil) || cmd.ProcessState == nil {
		return "", false, -1
	}
	return strings.TrimRight(out.String(), "\n"), cmd.ProcessState.Success(), cmd.ProcessState.ExitCode()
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

// rbbRunBounded runs cmd, killing its whole process group (SIGTERM, then
// SIGKILL after 2s) once timeout elapses. The group kill is what reaches
// a test executor the harness forked; WaitDelay keeps an escaped
// descendant holding the capture pipe from hanging the wait.
func rbbRunBounded(cmd *exec.Cmd, timeout time.Duration, expire <-chan time.Time) (timedOut bool) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return false
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	if expire == nil {
		bound := time.NewTimer(timeout)
		defer bound.Stop()
		expire = bound.C
	}
	select {
	case <-done:
		return false
	case <-expire:
	}
	pid := cmd.Process.Pid
	if syscall.Kill(-pid, syscall.SIGTERM) != nil {
		_ = cmd.Process.Signal(syscall.SIGTERM)
	}
	select {
	case <-done:
		return true
	case <-time.After(2 * time.Second):
	}
	if syscall.Kill(-pid, syscall.SIGKILL) != nil {
		_ = cmd.Process.Kill()
	}
	<-done
	return true
}
