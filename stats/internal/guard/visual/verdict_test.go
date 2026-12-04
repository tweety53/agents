package visual

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

func TestVisualVerdictLifecycle(t *testing.T) {
	t.Parallel()
	repo := t.TempDir() + "/r"
	var g guardtest.FxGit
	g.CopyShape(repo, guardtest.RepoShape{Branch: "main", Commit: "base"})
	if g.Err != nil {
		t.Fatal(g.Err)
	}
	env := core.Env{Getenv: os.Getenv, Dir: repo}

	// Missing verdict fails check.
	if r := runGuard("visual-verdict", []string{repo, "check"}, env); r.Rc != 1 || !strings.Contains(r.Err, "MISSING") {
		t.Fatalf("missing verdict: rc=%d err=%q, want 1 and MISSING", r.Rc, r.Err)
	}

	// Recording fail exits 1 and check reports FAIL.
	if r := runGuard("visual-verdict", []string{repo, "fail", "home", "settings"}, env); r.Rc != 1 || !strings.Contains(r.Stdout, "VISUAL-VERDICT: FAIL") {
		t.Fatalf("record fail: rc=%d out=%q err=%q", r.Rc, r.Stdout, r.Err)
	}
	if r := runGuard("visual-verdict", []string{repo}, env); r.Rc != 1 || !strings.Contains(r.Err, "FAIL") || !strings.Contains(r.Err, "home") {
		t.Fatalf("check after fail: rc=%d err=%q, want 1 and FAIL home", r.Rc, r.Err)
	}

	// A later pass at the same HEAD replaces the FAIL: the fix may live in a sibling repo.
	if r := runGuard("visual-verdict", []string{repo, "pass"}, env); r.Rc != 0 || !strings.Contains(r.Stdout, "VISUAL-VERDICT: PASS") {
		t.Fatalf("record pass over FAIL: rc=%d out=%q err=%q", r.Rc, r.Stdout, r.Err)
	}
	if r := runGuard("visual-verdict", []string{repo, "check"}, env); r.Rc != 0 || !strings.Contains(r.Stdout, "VISUAL-VERDICT: PASS") {
		t.Fatalf("check after pass: rc=%d out=%q err=%q", r.Rc, r.Stdout, r.Err)
	}

	// Advancing HEAD makes the recorded PASS stale.
	g.Write(repo+"/new.txt", "hello")
	g.Git(repo, "add", "new.txt")
	g.Git(repo, "commit", "-q", "-m", "advance")
	if g.Err != nil {
		t.Fatal(g.Err)
	}
	if r := runGuard("visual-verdict", []string{repo, "check"}, env); r.Rc != 1 || !strings.Contains(r.Err, "STALE") {
		t.Fatalf("check after commit: rc=%d err=%q, want 1 and STALE", r.Rc, r.Err)
	}
}

func TestVisualVerdictErrorsAndNonGit(t *testing.T) {
	t.Parallel()
	// Non-git directory exits 2.
	nonGit := t.TempDir()
	env := core.Env{Getenv: os.Getenv, Dir: nonGit}
	if r := runGuard("visual-verdict", []string{nonGit, "check"}, env); r.Rc != 2 || !strings.Contains(r.Err, "HEAD") {
		t.Fatalf("non-git dir: rc=%d err=%q, want 2 naming HEAD", r.Rc, r.Err)
	}

	// Corrupt JSON in verdict stamp includes unmarshal error detail.
	repo := t.TempDir() + "/r"
	var g guardtest.FxGit
	g.CopyShape(repo, guardtest.RepoShape{Branch: "main", Commit: "base"})
	if g.Err != nil {
		t.Fatal(g.Err)
	}
	stamp := filepath.Join(repo, ".git", "flow-visual-verdict")
	guardtest.WriteFile(t, stamp, "{not-json")
	repoEnv := core.Env{Getenv: os.Getenv, Dir: repo}
	if r := runGuard("visual-verdict", []string{repo, "check"}, repoEnv); r.Rc != 1 || !strings.Contains(r.Err, "invalid character") {
		t.Fatalf("corrupt json: rc=%d err=%q, want 1 with json error", r.Rc, r.Err)
	}

	// Non-ENOENT read error (stamp path is a directory) reports read error detail.
	if err := os.Remove(stamp); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(stamp, 0o755); err != nil {
		t.Fatal(err)
	}
	if r := runGuard("visual-verdict", []string{repo, "check"}, repoEnv); r.Rc != 1 || !strings.Contains(r.Err, "directory") {
		t.Fatalf("dir at stamp path: rc=%d err=%q, want 1 naming directory error", r.Rc, r.Err)
	}
}

func TestVisualVerdictUsage(t *testing.T) {
	t.Parallel()
	env := core.Env{Getenv: os.Getenv, Dir: t.TempDir()}
	if r := runGuard("visual-verdict", nil, env); r.Rc != 2 || !strings.Contains(r.Err, "usage:") {
		t.Errorf("no args: rc=%d err=%q, want 2 and usage", r.Rc, r.Err)
	}
	// In a real repository, so the refusal is the usage check's and not git's.
	repo := t.TempDir() + "/r"
	var g guardtest.FxGit
	g.CopyShape(repo, guardtest.RepoShape{Branch: "main", Commit: "base"})
	if g.Err != nil {
		t.Fatal(g.Err)
	}
	if r := runGuard("visual-verdict", []string{repo, "fail"}, core.Env{Getenv: os.Getenv, Dir: repo}); r.Rc != 2 || !strings.Contains(r.Err, "<screen>") {
		t.Errorf("fail without screen: rc=%d err=%q, want 2 naming <screen>", r.Rc, r.Err)
	}
	if r := runGuard("visual-verdict", []string{t.TempDir(), "bogus"}, env); r.Rc != 2 {
		t.Errorf("unknown action: rc=%d, want 2", r.Rc)
	}
}
