package selfreview

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/records"
)

// changeWorktree is a /flow change's worktree in miniature: a directory
// holding the change's directory, with git answers canned by the caller.
func changeWorktree(t *testing.T) string {
	t.Helper()
	wt := t.TempDir()
	if err := os.MkdirAll(filepath.Join(wt, "spectre/changes/demo"), 0o755); err != nil {
		t.Fatal(err)
	}
	return wt
}

// TestBundleReadsChangeFilesFromTheWorktree pins the disk read: every file
// of an uncommitted, gitignored change directory is served under its
// repository-relative label.
func TestBundleReadsChangeFilesFromTheWorktree(t *testing.T) {
	t.Parallel()
	wt := changeWorktree(t)
	files := map[string]string{
		"tasks.md":               "# demo tasks\n",
		"narrative.md":           "# demo narrative\n",
		"visual-verification.md": "# demo visual\n",
		"live-verification.md":   "# demo live\n",
	}
	writeChangeDir(t, wt, "demo", map[string]string{"design.md": "# demo design\n"})
	writeChangeDir(t, wt, "demo", files)

	bundle, err := Bundle("demo", records.Run{Change: "demo"}, "", false, false, "", "", []string{wt}, nil, gitAt(wt, nil))
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}
	if strings.Contains(bundle, "design.md") || strings.Contains(bundle, "# demo design") {
		t.Errorf("bundle serves or names design.md, which is not a bundle source:\n%s", bundle)
	}
	for file, body := range files {
		if !strings.Contains(bundle, "## .flow/changes/demo/"+file+"\n\n"+body) {
			t.Errorf("bundle missing %s served from disk:\n%s", file, bundle)
		}
	}
	if strings.Contains(bundle, wt) {
		t.Errorf("bundle leaks the worktree path:\n%s", bundle)
	}
}

// TestBundleFinishRangeIsMergeBaseToHead pins the git-log source: the
// worktree's first-parent merge-base..HEAD, the base's own commit out of it,
// every commit of the change branch in.
func TestBundleFinishRangeIsMergeBaseToHead(t *testing.T) {
	t.Parallel()
	wt := changeWorktree(t)
	g := gitAt(wt, map[string]string{
		"symbolic-ref --quiet --short refs/remotes/origin/HEAD": "origin/main\n",
		"merge-base HEAD origin/main":                           "base1\n",
		"log --first-parent --stat base1..HEAD":                 "commit second\n\n    fix(demo): second\n\ncommit first\n\n    feat(demo): first\n",
	})
	bundle, err := Bundle("demo", records.Run{Change: "demo"}, "", false, false, "", "", []string{wt}, nil, g)
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}
	gitLog := bundle[strings.Index(bundle, "## git log --stat"):]
	for _, sha := range []string{"first", "second"} {
		if !strings.Contains(gitLog, "commit "+sha) {
			t.Errorf("git log missing the change's commit %s:\n%s", sha, gitLog)
		}
	}
	if strings.Contains(gitLog, "commit base1") {
		t.Errorf("git log carries the merge base:\n%s", gitLog)
	}
}

// TestBundleFinishRangeUsesLandBaseAfterLand pins the post-land range: HEAD
// equals the base, so the recorded flowLandBase is the lower bound.
func TestBundleFinishRangeUsesLandBaseAfterLand(t *testing.T) {
	t.Parallel()
	wt := changeWorktree(t)
	g := gitAt(wt, map[string]string{
		"symbolic-ref --quiet --short refs/remotes/origin/HEAD": "origin/main\n",
		"config --get branch.spectre/demo.flowLandBase":         "land0\n",
		"log --first-parent --stat land0..HEAD":                 "commit second\n\ncommit first\n",
	})

	bundle, err := Bundle("demo", records.Run{Change: "demo"}, "", false, false, "", "", []string{wt}, nil, g)
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}
	gitLog := bundle[strings.Index(bundle, "## git log --stat"):]
	for _, sha := range []string{"first", "second"} {
		if !strings.Contains(gitLog, "commit "+sha) {
			t.Errorf("git log missing the change's commit %s:\n%s", sha, gitLog)
		}
	}
	for _, c := range g.calls {
		if strings.Contains(c, "merge-base") {
			t.Errorf("a recorded flowLandBase must bound the range, yet git ran %q", c)
		}
	}
}
