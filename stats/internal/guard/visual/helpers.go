package visual

import (
	"regexp"
	"strings"
)

// Helpers run-verify-list and visual-capture share; they lived in the
// retired visual guards' files.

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
