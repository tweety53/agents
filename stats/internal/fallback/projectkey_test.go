package fallback

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// TestStateRootReadsTheGivenEnvironment pins that the state root is the
// caller's FLOW_STATE_DIR, read through the getenv it is handed (decision
// getenv-explicit-param), and DefaultStateRoot when that is empty.
func TestStateRootReadsTheGivenEnvironment(t *testing.T) {
	t.Parallel()
	if got := StateRoot(func(k string) string {
		if k == "FLOW_STATE_DIR" {
			return "/x"
		}
		return ""
	}); got != "/x" {
		t.Errorf("StateRoot with FLOW_STATE_DIR=/x = %q, want /x", got)
	}
	if got := StateRoot(func(string) string { return "" }); got != DefaultStateRoot {
		t.Errorf("StateRoot with no FLOW_STATE_DIR = %q, want %q", got, DefaultStateRoot)
	}
}

// TestProjectKeyFromJoinsARelativeCommonDir pins ProjectKeyFrom's reading
// of `git rev-parse --git-common-dir`: a relative answer (the main
// checkout's ".git") joins dir, an absolute one (a linked worktree's) is
// taken as is, and both key the main checkout; a failing git is an error.
func TestProjectKeyFromJoinsARelativeCommonDir(t *testing.T) {
	t.Parallel()
	main, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, answer := range map[string]string{"main checkout": ".git\n", "linked worktree": main + "/.git\n"} {
		dir := main
		if name == "linked worktree" {
			dir = t.TempDir()
		}
		key, got, err := ProjectKeyFrom(dir, func(abs string) (string, error) {
			if abs != dir {
				t.Errorf("%s: asked in %q, want %q", name, abs, dir)
			}
			return answer, nil
		})
		if err != nil || got != main || key != CheckoutKey(main) {
			t.Errorf("%s: = %q, %q, %v; want %q, %q", name, key, got, err, CheckoutKey(main), main)
		}
	}
	if _, _, err := ProjectKeyFrom(main, func(string) (string, error) { return "", errors.New("exit status 128") }); err == nil || !strings.Contains(err.Error(), "--git-common-dir") {
		t.Errorf("failing git: err = %v, want one naming --git-common-dir", err)
	}
}
