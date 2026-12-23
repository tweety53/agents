package visual

import (
	"regexp"
	"slices"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// Helpers the visual guards use; they lived in the retired visual guards'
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

// vvGitClean is core.GitCall without any inherited GIT_* variables.
func vvGitClean(env core.Env, args ...string) core.Call {
	c := core.GitCall(env, nil, args...)
	c.Env = slices.DeleteFunc(c.Env, func(kv string) bool { return strings.HasPrefix(kv, "GIT_") })
	return c
}

// vvRun runs c through env.Exec.
func vvRun(env core.Env, c core.Call) core.Result { return core.Runner(env)(c) }
