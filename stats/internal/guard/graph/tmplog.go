package graph

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard check-tmp-log — refuse a worktree whose files still hold a graph
// check's temporary log line, marked with Marker (skills/flow/graph-check.md).
// It searches the whole repository from its top level, tracked files and
// untracked ones git does not ignore.
//
// Usage: flow-guard check-tmp-log <worktree>
//
//	0  no tracked file (working tree contents) holds the marker
//	1  at least one does; each `<file>:<line>:<text>` printed to stderr
//	2  cannot answer: not a git worktree, or git grep failed
func init() {
	core.Registry["check-tmp-log"] = checkTmpLog
}

// Marker tags every temporary log line a graph-checker adds. It is built from
// parts so no file of this repository holds it whole and the guard passes here.
const Marker = "RTS-" + "TMP"

func checkTmpLog(args []string, env core.Env, stdout, stderr io.Writer) int {
	if len(args) != 1 || args[0] == "" {
		fmt.Fprintln(stderr, "check-tmp-log: usage: flow-guard check-tmp-log <worktree>")
		core.Reason(env, "usage")
		return 2
	}
	wt := args[0]
	git := core.Git(env, time.Minute)
	top, ok := core.Trimmed(git("-C", wt, "rev-parse", "--show-toplevel"))
	if !ok || top == "" {
		fmt.Fprintf(stderr, "check-tmp-log: %s — cannot answer: not a git worktree\n", wt)
		core.Reason(env, "cannot-answer")
		return 2
	}
	r := git("-C", top, "grep", "--untracked", "-n", "-I", "-F", Marker)
	switch r.Code {
	case 1:
		fmt.Fprintf(stdout, "check-tmp-log: %s — no file holds %s\n", wt, Marker)
		return 0
	case 0:
		fmt.Fprintf(stderr, "check-tmp-log: %s — temporary log lines left; remove every %s line before commit:\n%s", wt, Marker, core.SanitizeDisplay(string(r.Stdout)))
		core.Reason(env, "tmp-log-left")
		return 1
	}
	fmt.Fprintf(stderr, "check-tmp-log: %s — cannot answer: git grep failed: %s%v\n", wt, strings.TrimSpace(string(r.Stderr)), r.Err)
	core.Reason(env, "cannot-answer")
	return 2
}
