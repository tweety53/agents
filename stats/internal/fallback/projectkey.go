// Package fallback holds the project-key resolution every flow CLI call,
// guard and flowd use to address a project's records from a worktree and
// from its main checkout alike, and the state root they share. Nothing
// here talks HTTP -- internal/client owns that.
package fallback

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
// parallel test's root is its own (decision getenv-explicit-param).
func StateRoot(getenv func(string) string) string {
	if v := getenv("FLOW_STATE_DIR"); v != "" {
		return v
	}
	return DefaultStateRoot
}

// JournalFilePath returns the path of a legacy journal for projectKey/name
// under the state root.
func JournalFilePath(root, projectKey, name string) string {
	return filepath.Join(root, projectKey, name+".journal")
}

// ProjectKey resolves the project key and the main checkout's absolute path
// for the git repository containing dir, using exactly the algorithm
// the change-record format specifies:
//
//	MAIN_CHECKOUT="$(cd "$(dirname "$(git rev-parse --git-common-dir)")" && pwd -P)"
//	PROJECT_KEY="$(basename "$MAIN_CHECKOUT")-$(printf '%s' "$MAIN_CHECKOUT" | shasum | cut -c1-8)"
//
// `--git-common-dir` (never `--show-toplevel`) is what makes this resolve
// to the *main* checkout from inside a worktree too -- show-toplevel would
// return the worktree's own root, giving a worktree and its main checkout
// two different records for the same change. git-common-dir's output is
// relative to dir when dir is itself the main checkout (git prints ".git"),
// and absolute when dir is a worktree (git prints the main repo's .git
// path directly) -- both cases are handled by joining a relative result
// onto dir before taking its parent.
//
// The result is then resolved through EvalSymlinks -- the Go-side
// equivalent of the contract's own `pwd -P` (physical, symlink-resolved)
// rather than a bare `pwd`. This matters in practice, not just in theory:
// git itself stores a worktree's gitdir pointer as an already-symlink-
// resolved absolute path, while the main checkout side of this function
// only ever gets as far as filepath.Abs on whatever path dir was called
// with. On a machine where the relevant directory is reached through a
// symlink (macOS's /var -> /private/var is the everyday example -- it is
// exactly what a t.TempDir() path crosses), the two sides would otherwise
// disagree on spelling for the identical directory, and two different
// project keys would result for one project. EvalSymlinks makes both
// sides agree on the same canonical spelling, exactly as `pwd -P` does for
// the shell recipe above. A path that cannot be resolved (already removed,
// or a permissions error) falls back to the unresolved, cleaned path
// rather than failing the whole call -- callers need a key even when this
// best-effort canonicalisation cannot run.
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
