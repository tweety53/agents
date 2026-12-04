package gitops

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

func TestReviewDiff(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var g guardtest.FxGit
	g.Git(dir, "init", "-q", "-b", "main")
	g.Git(dir, "config", "user.email", "t@t")
	g.Git(dir, "config", "user.name", "t")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.Git(dir, "add", "a.txt")
	g.Git(dir, "commit", "-q", "-m", "init")
	base := strings.TrimSpace(g.Git(dir, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.Git(dir, "commit", "-q", "-am", "change")

	outFile := filepath.Join(t.TempDir(), "sub", "final-review.diff")
	r := runGuard("review-diff", []string{outFile, dir + ":" + base}, core.Env{Dir: dir, Getenv: os.Getenv})
	if r.Rc != 0 {
		t.Fatalf("rc=%d err=%s", r.Rc, r.Err)
	}
	got, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	text := string(got)
	if !strings.Contains(text, "# worktree: "+dir+" — merge base "+base) || !strings.Contains(text, "+two") {
		t.Errorf("unexpected diff:\n%s", text)
	}

	if bad := runGuard("review-diff", []string{outFile}, core.Env{Dir: dir, Getenv: os.Getenv}); bad.Rc != 2 {
		t.Errorf("usage rc=%d, want 2", bad.Rc)
	}
}
