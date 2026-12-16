package core

import (
	"path/filepath"
	"strings"
)

// ChangeBranchPrefix is the default git branch prefix for /flow changes.
const ChangeBranchPrefix = "flow/"

// ChangeBranch returns the canonical git branch name for a /flow change.
func ChangeBranch(name string) string { return ChangeBranchPrefix + name }

// TrimChangeBranch strips the flow/ prefix from branch.
func TrimChangeBranch(branch string) (name string, ok bool) {
	return strings.CutPrefix(branch, ChangeBranchPrefix)
}

// IsChangeBranch reports whether branch is flow/<name>.
func IsChangeBranch(branch, name string) bool { return branch == ChangeBranchPrefix+name }

// SDDDir returns the canonical per-worktree scratch directory (<wt>/.flow/sdd).
func SDDDir(wt string) string { return filepath.Join(wt, ".flow", "sdd") }
