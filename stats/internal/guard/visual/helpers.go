package visual

import (
	"bytes"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// Helpers run-verify-list uses; they lived in the retired visual guards'
// files.

var vgFixSuffix = regexp.MustCompile(`^verify-(fix-)?[0-9]+(-|$)`)

// worktreeOn is the worktree `git worktree list --porcelain` output names on
// branch, "" when none is.
func worktreeOn(porcelain, branch string) string {
	var w string
	for _, l := range strings.Split(porcelain, "\n") {
		if strings.HasPrefix(l, "worktree ") {
			w = l[len("worktree "):]
		}
		if l == "branch refs/heads/"+branch {
			return w
		}
	}
	return ""
}

func siblingFrontend(canon string, siblings []string, bases map[string]string, matches func(string) bool) (root, base string) {
	for _, s := range siblings {
		if matches(s) {
			return s, bases[s]
		}
	}
	return canon, bases[canon]
}

// vvGitClean is core.GitCall without any inherited GIT_* variables.
func vvGitClean(env core.Env, args ...string) core.Call {
	c := core.GitCall(env, nil, args...)
	c.Env = slices.DeleteFunc(c.Env, func(kv string) bool { return strings.HasPrefix(kv, "GIT_") })
	return c
}

// vvRun runs c through env.Exec.
func vvRun(env core.Env, c core.Call) core.Result { return core.Runner(env)(c) }

// vvSibling runs sibling guard name as core.RunSibling builds it, with
// childEnv, streaming its stderr to stderr (core.Stream) and returning its
// stdout in the Result.
func vvSibling(env core.Env, childEnv []string, stderr io.Writer, name string, args ...string) core.Result {
	s := core.RunSibling(env, name, args...)
	if s.Err != nil {
		return core.Result{Code: 126, Err: s.Err}
	}
	var out bytes.Buffer
	r := core.Stream(env, core.Call{Name: s.Path, Args: s.Args[1:], Dir: s.Dir, Env: childEnv}, &out, stderr)
	r.Stdout = out.Bytes()
	return r
}
