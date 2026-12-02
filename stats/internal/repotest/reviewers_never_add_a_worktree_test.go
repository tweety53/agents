package repotest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestReviewersNeverAddAWorktree pins the ban on a review slot adding a git
// worktree (kan-1084 self-review, F3: a mutation slot's detached worktree
// outlived its dispatch and was removed by hand).
func TestReviewersNeverAddAWorktree(t *testing.T) {
	t.Parallel()
	read := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(repoRoot(t), rel))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	contract, lens, _ := strings.Cut(read("skills/flow/reviewers.md"), "### mutation")
	if !strings.Contains(contract, "`git worktree add`") {
		t.Errorf("the reviewers' contract does not forbid `git worktree add`")
	}
	for _, want := range []string{"never `git worktree add`", "`git show <base>:<path>`"} {
		if !strings.Contains(lens, want) {
			t.Errorf("the mutation lens lacks %q", want)
		}
	}
}
