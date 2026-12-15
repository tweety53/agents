package gitops

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

func init() { core.Registry["changed-paths"] = changedPaths }

// flow-guard changed-paths <root> <glob>... [-- <cmd>...] — does the branch
// touch a path the globs name? A verify gate.
//
//	Exit 0  a glob (`**` spans `/`) matches a file changed against the
//	        merge-base with the branch's base — committed, uncommitted or
//	        untracked, a rename counted at both ends — or FLOW_VERIFY_FULL
//	        is set, or the answer cannot be found (no base, a git error): a
//	        warning on stderr, never a skip.
//	Exit 1  no glob matches any changed file (reason changed-paths-no-match).
//	Exit 2  usage.
//
// With `-- <cmd>...` the guard is the gate itself: it runs cmd in the
// current directory, streaming its output, and exits with cmd's code on
// every outcome but a clean no-match, where it exits 0 without running it —
// a usage error or a panic runs cmd too, so only a proven no-match skips.
//
// The base is the one RecordedBase finds for the current branch, else
// origin/HEAD.
func changedPaths(args []string, env core.Env, stdout, stderr io.Writer) (rc int) {
	if i := slices.Index(args, "--"); i >= 0 {
		cmd := args[i+1:]
		if len(cmd) == 0 {
			fmt.Fprintln(stderr, "usage: flow-guard changed-paths <root> <glob>... [-- <cmd>...]")
			core.Reason(env, "usage")
			return 2
		}
		defer func() {
			if p := recover(); p != nil {
				fmt.Fprintf(stderr, "changed-paths: %v — running\n", p)
				rc = cpRun(env, cmd, stdout, stderr)
			}
		}()
		if changedPaths(args[:i], env, stdout, stderr) == 1 {
			return 0
		}
		return cpRun(env, cmd, stdout, stderr)
	}
	if len(args) < 2 {
		fmt.Fprintln(stderr, "usage: flow-guard changed-paths <root> <glob>... [-- <cmd>...]")
		core.Reason(env, "usage")
		return 2
	}
	if env.Getenv != nil && env.Getenv("FLOW_VERIFY_FULL") != "" {
		return 0
	}
	files, err := changedFiles(env, args[0])
	if err != nil {
		fmt.Fprintf(stderr, "changed-paths: %v — running\n", err)
		return 0
	}
	for _, g := range args[1:] {
		re := core.GlobRegexp(g)
		for _, f := range files {
			if re.MatchString(core.BytesAsRunes(f)) {
				return 0
			}
		}
	}
	core.Reason(env, "changed-paths-no-match")
	return 1
}

// cpRun runs the gated command to its exit code. It streams on the real
// os/exec path; a test's env.Exec gets it as one Call.
func cpRun(env core.Env, cmd []string, stdout, stderr io.Writer) int {
	r := core.Stream(env, core.Call{Name: cmd[0], Args: cmd[1:], Dir: env.Dir, Stdin: os.Stdin}, stdout, stderr)
	if r.Err != nil {
		fmt.Fprintf(stderr, "changed-paths: %v\n", r.Err)
		return 127
	}
	return r.Code
}

// changedFiles lists the files changed against the merge-base with the
// branch's base: committed, uncommitted and untracked.
func changedFiles(env core.Env, root string) ([]string, error) {
	run := core.Git(env, 0)
	git := func(args ...string) (string, bool) {
		return core.Trimmed(run(append([]string{"-C", root}, args...)...))
	}
	base := ""
	if branch, ok := git("symbolic-ref", "--short", "HEAD"); ok && branch != "" {
		base = RecordedBase(func(a ...string) (string, bool) { return git(a[2:]...) }, root, branch)
	}
	if base == "" {
		base, _ = git("symbolic-ref", "--short", "refs/remotes/origin/HEAD")
	}
	if base == "" {
		return nil, fmt.Errorf("no base branch recorded and no origin/HEAD")
	}
	mb, ok := git("merge-base", "HEAD", base)
	if !ok || mb == "" {
		return nil, fmt.Errorf("no merge-base of HEAD and %s", base)
	}
	diff, ok := git("diff", "--name-only", "--no-renames", mb)
	if !ok {
		return nil, fmt.Errorf("git diff against %s failed", mb)
	}
	untracked, ok := git("ls-files", "--others", "--exclude-standard")
	if !ok {
		return nil, fmt.Errorf("git ls-files failed")
	}
	var files []string
	for _, l := range strings.Split(diff+"\n"+untracked, "\n") {
		if l != "" {
			files = append(files, l)
		}
	}
	return files, nil
}
