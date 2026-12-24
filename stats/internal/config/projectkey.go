// The project-key resolution every flow CLI call, guard and flowd use to
// address a project's records from a worktree and from its main checkout alike,
// and the state root they share. Nothing here talks HTTP.
package config

import (
	"crypto/sha1" // reproduces the change-record format's own key-derivation formula verbatim (`shasum`'s default algorithm) -- not a security use.
	"encoding/hex"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/tweety53/agents/stats/internal/records"
)

// DefaultStateRoot is records.DefaultStateRoot, the root of every
// project's state directory.
const DefaultStateRoot = records.DefaultStateRoot

// StateRoot returns the root of every project's state directory:
// FLOW_STATE_DIR when getenv answers it (a test's own isolated root),
// DefaultStateRoot otherwise. The caller hands in its environment, so a
// parallel test's root is its own.
func StateRoot(getenv func(string) string) string {
	if v := getenv("FLOW_STATE_DIR"); v != "" {
		return v
	}
	return DefaultStateRoot
}

// ProjectKey resolves the project key and main checkout path of the repository
// containing dir, as the change-record format does: <basename>-<shasum, 8 hex>.
// It uses --git-common-dir, never --show-toplevel, so a worktree keys its main
// checkout, and resolves symlinks like `pwd -P`, so both spell the path alike.
// A path that cannot be resolved is used unresolved rather than failing.
func ProjectKey(dir string) (key, mainCheckout string, err error) {
	return ProjectKeyFrom(dir, gitCommonDir)
}

// gitCommonDir is `git -C absDir rev-parse --git-common-dir`'s stdout.
func gitCommonDir(absDir string) (string, error) {
	out, err := exec.Command("git", "-C", absDir, "rev-parse", "--git-common-dir").Output()
	return string(out), err
}

// ProjectKeyFrom is ProjectKey with commonDir answering `git -C <absDir>
// rev-parse --git-common-dir` (its stdout), so a caller routing git
// through its own runner keys the project the same way.
func ProjectKeyFrom(dir string, commonDir func(absDir string) (string, error)) (key, mainCheckout string, err error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", "", fmt.Errorf("fallback: resolve %q: %w", dir, err)
	}

	out, err := commonDir(absDir)
	if err != nil {
		return "", "", fmt.Errorf("fallback: git rev-parse --git-common-dir in %s: %w", absDir, err)
	}

	common := strings.TrimSpace(out)
	if !filepath.IsAbs(common) {
		common = filepath.Join(absDir, common)
	}
	mainCheckout = filepath.Clean(filepath.Dir(common))
	if resolved, evalErr := filepath.EvalSymlinks(mainCheckout); evalErr == nil {
		mainCheckout = resolved
	}

	return CheckoutKey(mainCheckout), mainCheckout, nil
}

// CheckoutKey is the project key of the main checkout at mainCheckout:
// its basename, a dash and the first 8 hex digits of the path's SHA-1.
func CheckoutKey(mainCheckout string) string {
	sum := sha1.Sum([]byte(mainCheckout))
	return filepath.Base(mainCheckout) + "-" + hex.EncodeToString(sum[:])[:8]
}
