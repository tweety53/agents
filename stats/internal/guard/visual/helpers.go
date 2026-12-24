package visual

import (
	"errors"
	"fmt"
	"io"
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

// visualSettings is root's `visual_verification` in the working tree, nil when
// the project declares none. An error's message can quote the file: print it
// through core.Sanitize.
func visualSettings(env core.Env, root string) (*core.VisualVerification, error) {
	p, err := core.LoadProject(env, root)
	if errors.Is(err, core.ErrProjectNotConfigured) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return p.VisualVerification, nil
}

// refuseSettings is guard name's exit 2 on settings the loader refused.
func refuseSettings(env core.Env, name string, err error, stderr io.Writer) int {
	fmt.Fprintf(stderr, "%s: %s\n", name, core.Sanitize(err.Error()))
	core.Reason(env, "project-settings-refused")
	return 2
}
