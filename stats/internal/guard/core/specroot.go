package core

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ChangeBranchPrefix is the default git branch prefix for /flow changes.
const ChangeBranchPrefix = "flow/"

// LegacyChangeBranchPrefix is the retired git branch prefix still recognized on read/cleanup.
const LegacyChangeBranchPrefix = "spectre/"

// ChangeBranch returns the canonical git branch name for a /flow change.
func ChangeBranch(name string) string { return ChangeBranchPrefix + name }

// TrimChangeBranch strips a flow/ or legacy spectre/ prefix from branch.
func TrimChangeBranch(branch string) (name string, ok bool) {
	if n, cut := strings.CutPrefix(branch, ChangeBranchPrefix); cut {
		return n, true
	}
	if n, cut := strings.CutPrefix(branch, LegacyChangeBranchPrefix); cut {
		return n, true
	}
	return "", false
}

// IsChangeBranch reports whether branch is flow/<name> or legacy spectre/<name>.
func IsChangeBranch(branch, name string) bool {
	return branch == ChangeBranchPrefix+name || branch == LegacyChangeBranchPrefix+name
}

// SDDDir returns the canonical per-worktree scratch directory (<wt>/.flow/sdd).
func SDDDir(wt string) string { return filepath.Join(wt, ".flow", "sdd") }

// SDDReadPath returns <wt>/.flow/sdd/<elem...> when it exists, else <wt>/.superpowers/sdd/<elem...>
// when that legacy path exists, else the canonical .flow/sdd path.
func SDDReadPath(wt string, elem ...string) string {
	canonical := filepath.Join(append([]string{wt, ".flow", "sdd"}, elem...)...)
	if _, err := os.Stat(canonical); err == nil {
		return canonical
	}
	legacy := filepath.Join(append([]string{wt, ".superpowers", "sdd"}, elem...)...)
	if _, err := os.Stat(legacy); err == nil {
		return legacy
	}
	return canonical
}

// SpecRootLeaf answers `.flow` when dir/.flow/changes/ exists (or no legacy root holds open
// changes), falling back to `spectre` or `openspec` only when a legacy tree holds an open change
// (any entry other than archive/).
func SpecRootLeaf(dir string, stderr io.Writer) string {
	hasFlow := IsDir(dir + "/.flow/changes")
	hasSpectre := IsDir(dir + "/spectre/changes")
	hasOpenspec := IsDir(dir + "/openspec/changes")
	if hasFlow {
		if hasSpectre && holdsOpenChange(dir+"/spectre/changes") {
			fmt.Fprintf(stderr, "spec-root: %s carries both .flow/changes/ and spectre/changes/ — using .flow/\n", dir)
		}
		return ".flow"
	}
	if hasSpectre && holdsOpenChange(dir+"/spectre/changes") {
		return "spectre"
	}
	if hasOpenspec && holdsOpenChange(dir+"/openspec/changes") {
		return "openspec"
	}
	if hasSpectre && !IsDir(dir+"/.flow") {
		return "spectre"
	}
	if hasOpenspec && !IsDir(dir+"/.flow") && !IsDir(dir+"/spectre") {
		return "openspec"
	}
	return ".flow"
}

// holdsOpenChange reports whether changes/ holds any entry but archive/.
func holdsOpenChange(changes string) bool {
	entries, _ := os.ReadDir(changes)
	for _, e := range entries {
		if e.Name() != "archive" {
			return true
		}
	}
	return false
}
