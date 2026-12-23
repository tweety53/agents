package plans

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// rdDiff changes two files, so the trivial skip does not apply.
const rdDiff = "diff --git a/api/auth/login.go b/api/auth/login.go\n+cache\n+cache2\n" +
	"diff --git a/web/login.tsx b/web/login.tsx\n+hint\n-old\n"

// rdFixture is a session worktree, a request brief and a panel diff of two files.
func rdFixture(t *testing.T) (wt string, args []string) {
	t.Helper()
	return rdFixtureDiff(t, rdDiff)
}

// rdFixtureDiff is rdFixture with the given diff.
func rdFixtureDiff(t *testing.T, diffText string) (wt string, args []string) {
	t.Helper()
	wt = t.TempDir()
	d := t.TempDir()
	brief, diff := filepath.Join(d, "brief.md"), filepath.Join(d, "final.diff")
	guardtest.WriteFile(t, brief, "Request 7: cache the login lookup.\n")
	guardtest.WriteFile(t, diff, diffText)
	return wt, []string{wt, "3", brief, diff}
}

// rdReview is a decider answer asking for the review.
var rdReview = pjStructured(`{"review":true,"reason":"core"}`)

// TestReviewDecidePrintsPrimary: the decider is held to the schema and shown the request and the
// diff, no pairs; the primary slot is printed without one.
func TestReviewDecidePrintsPrimary(t *testing.T) {
	t.Parallel()
	_, args := rdFixture(t)
	stub := newPJStub(t, rdReview)
	r := runGuard("review-decide", args, pjEnv(t, pjPolicy(dgpvPolicy), stub))
	if r.Rc != 0 || r.Out != "panel-3-primary" {
		t.Fatalf("rc=%d out=%q err=%q", r.Rc, r.Out, r.Err)
	}
	in := stub.stdin(t)
	for _, want := range []string{"## The request\n\nRequest 7: cache the login lookup.", "+cache"} {
		if !strings.Contains(in, want) {
			t.Errorf("digest lacks %q", want)
		}
	}
	if strings.Contains(in, "## Allowed pairs") {
		t.Error("digest offers allowed pairs")
	}
	if argv := stub.argv(t); !slices.Contains(argv, "--json-schema") {
		t.Errorf("argv %q lacks the schema", argv)
	}
}

// TestReviewDecideSkip: a no-review answer prints the skip.
func TestReviewDecideSkip(t *testing.T) {
	t.Parallel()
	_, args := rdFixture(t)
	stub := newPJStub(t, pjStructured(`{"review":false,"reason":"a comment typo"}`))
	r := runGuard("review-decide", args, pjEnv(t, pjPolicy(dgpvPolicy), stub))
	if r.Rc != 0 || r.Out != "review-decide: skip — a comment typo" {
		t.Fatalf("rc=%d out=%q err=%q", r.Rc, r.Out, r.Err)
	}
}

// TestReviewDecideUnusableReviews: an unusable answer is never a skip; primary is printed and
// stderr names the cause.
func TestReviewDecideUnusableReviews(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		answer core.Result
		cause  string
	}{
		"command fails":        {core.Result{Code: 3}, "exit 3"},
		"no structured_output": {pjJSON("no idea", ""), "no structured_output"},
		"wrong type":           {pjStructured(`"text"`), "does not match the schema"},
		"no verdict":           {pjStructured(`{"reason":"x"}`), "lacks review"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, args := rdFixture(t)
			r := runGuard("review-decide", args, pjEnv(t, pjPolicy(dgpvPolicy), newPJStub(t, c.answer)))
			if r.Rc != 0 || !strings.HasSuffix(r.Out, "\npanel-3-primary") || !strings.Contains(r.Out, c.cause) {
				t.Errorf("rc=%d out %q err %q, want primary naming the cause", r.Rc, r.Out, r.Err)
			}
		})
	}
}

// TestReviewDecideUsage: a missing diff or a wrong argument count is a usage error.
func TestReviewDecideUsage(t *testing.T) {
	t.Parallel()
	_, args := rdFixture(t)
	if err := os.Remove(args[3]); err != nil {
		t.Fatal(err)
	}
	stub := newPJStub(t, rdReview)
	if r := runGuard("review-decide", args, pjEnv(t, pjPolicy(dgpvPolicy), stub)); r.Rc != 2 || stub.ran() {
		t.Errorf("no diff: rc=%d ran=%v", r.Rc, stub.ran())
	}
	if r := runGuard("review-decide", args[:3], pjEnv(t, pjPolicy(dgpvPolicy), stub)); r.Rc != 2 {
		t.Errorf("three args: rc=%d", r.Rc)
	}
}

// TestReviewDecideTrivialSkipsWithoutAsking: one file with at most three changed lines is skipped
// before the decider runs.
func TestReviewDecideTrivialSkipsWithoutAsking(t *testing.T) {
	t.Parallel()
	_, args := rdFixtureDiff(t, "diff --git a/web/a.tsx b/web/a.tsx\n--- a/web/a.tsx\n+++ b/web/a.tsx\n@@ -1 +1 @@\n-Sav\n+Save\n")
	stub := newPJStub(t, rdReview)
	r := runGuard("review-decide", args, pjEnv(t, pjPolicy(dgpvPolicy), stub))
	if r.Rc != 0 || stub.ran() || !strings.HasPrefix(r.Out, "review-decide: skip — trivial diff") {
		t.Fatalf("rc=%d ran=%v out=%q", r.Rc, stub.ran(), r.Out)
	}
}

// TestReviewDecideSizeRuleExceptions: deletions, renames, binary, mode-only and omitted files,
// risky paths and a second file are never trivial, so the decider is asked.
func TestReviewDecideSizeRuleExceptions(t *testing.T) {
	t.Parallel()
	for name, diff := range map[string]string{
		"deleted":   "diff --git a/web/a_test.go b/web/a_test.go\ndeleted file mode 100644\n",
		"rename":    "diff --git a/web/a.go b/web/b.go\nsimilarity index 100%\nrename from web/a.go\nrename to web/b.go\n",
		"binary":    "diff --git a/web/a.png b/web/a.png\nBinary files a/web/a.png and b/web/a.png differ\n",
		"mode":      "diff --git a/web/a.sh b/web/a.sh\nold mode 100644\nnew mode 100755\n",
		"omitted":   "diff --git a/web/a.go b/web/a.go\n@@ -1 +1 @@\n+x\nweb/big.go: diff omitted (900 KB) — see git -C /wt diff -U0 --word-diff=porcelain base -- web/big.go\n",
		"ci":        "diff --git a/.github/workflows/ci.yml b/.github/workflows/ci.yml\n+x\n",
		"lint":      "diff --git a/.golangci.yml b/.golangci.yml\n+x\n",
		"migration": "diff --git a/db/migrations/1.sql b/db/migrations/1.sql\n+x\n",
		"auth":      "diff --git a/api/auth/a.go b/api/auth/a.go\n+x\n",
		"deploy":    "diff --git a/deploy/app.yaml b/deploy/app.yaml\n+x\n",
		"two repos": "# worktree: /r1 — merge base a\ndiff --git a/web/a.go b/web/a.go\n+x\n+y\n" +
			"# worktree: /r2 — merge base b\ndiff --git a/web/b.go b/web/b.go\n+z\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, args := rdFixtureDiff(t, diff)
			stub := newPJStub(t, rdReview)
			r := runGuard("review-decide", args, pjEnv(t, pjPolicy(dgpvPolicy), stub))
			if r.Rc != 0 || !stub.ran() || r.Out != "panel-3-primary" {
				t.Fatalf("rc=%d out=%q err=%q", r.Rc, r.Out, r.Err)
			}
		})
	}
}

// TestReviewDecideHunkDashLinesCount: --- and +++ inside a hunk are changed lines, so four of them
// are not trivial.
func TestReviewDecideHunkDashLinesCount(t *testing.T) {
	t.Parallel()
	_, args := rdFixtureDiff(t, "diff --git a/web/a.go b/web/a.go\n--- a/web/a.go\n+++ b/web/a.go\n@@ -1 +1 @@\n--- x\n+++ y\n-a\n+b\n")
	stub := newPJStub(t, rdReview)
	r := runGuard("review-decide", args, pjEnv(t, pjPolicy(dgpvPolicy), stub))
	if r.Rc != 0 || r.Out != "panel-3-primary" {
		t.Fatalf("rc=%d out=%q err=%q", r.Rc, r.Out, r.Err)
	}
}
