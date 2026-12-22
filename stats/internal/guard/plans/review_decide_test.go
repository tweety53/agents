package plans

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// rdPolicy gives the decider one pair and panel-reviewer two base pairs.
var rdPolicy = pjPolicy(dgpvPolicy, `"panel-reviewer":{"base":["opus/flow-low","opus/flow-medium"],"optin":[],"marked":[]}`)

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

// TestReviewDecidePrintsPrimaryPair: the decider is shown the allowed pairs, the request and the
// diff, never the review catalog; primary is printed with the pair it picks.
func TestReviewDecidePrintsPrimaryPair(t *testing.T) {
	t.Parallel()
	_, args := rdFixture(t)
	stub := newPJStub(t, pjJSON(`{"panel":[{"slots":["primary"],"pair":"opus/flow-medium","reason":"core"}]}`, ""))
	r := runGuard("review-decide", args, pjEnv(t, rdPolicy, stub))
	if r.Rc != 0 {
		t.Fatalf("rc=%d err=%q", r.Rc, r.Err)
	}
	if r.Out != "panel-3-primary opus/flow-medium" {
		t.Errorf("stdout %q", r.Out)
	}
	in := stub.stdin(t)
	for _, want := range []string{"## Allowed pairs\n\nopus/flow-low\nopus/flow-medium\n\n## The request", "Request 7: cache the login lookup.", "+cache"} {
		if !strings.Contains(in, want) {
			t.Errorf("digest lacks %q", want)
		}
	}
	if system := stub.systemPrompt(t); !strings.Contains(system, "`primary`") || strings.Contains(system, "test-proof") {
		t.Error("system prompt lacks primary or offers test-proof")
	}
}

// TestReviewDecideSkip: an empty panel prints the skip.
func TestReviewDecideSkip(t *testing.T) {
	t.Parallel()
	_, args := rdFixture(t)
	stub := newPJStub(t, pjJSON(`{"panel":[],"reason":"a comment typo"}`, ""))
	r := runGuard("review-decide", args, pjEnv(t, rdPolicy, stub))
	if r.Rc != 0 || r.Out != "review-decide: skip — a comment typo" {
		t.Fatalf("rc=%d out=%q err=%q", r.Rc, r.Out, r.Err)
	}
}

// TestReviewDecideRefusesAndFallsBack: an answer breaking a rule is never asked again; it falls
// back to primary on panel-reviewer's first base pair, stderr
// naming the cause.
func TestReviewDecideRefusesAndFallsBack(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		panel string
		cause string
	}{
		"test-proof beside primary": {`{"slots":["primary"],"pair":"opus/flow-medium"},{"slots":["test-proof"],"pair":"opus/flow-low"}`, "the panel is not primary alone"},
		"no primary":                {`{"slots":["test-proof"],"pair":"opus/flow-low"}`, "the panel is not primary alone"},
		"bundle":                    {`{"slots":["primary","test-proof"],"pair":"opus/flow-low"}`, "the panel is not primary alone"},
		"bad pair":                  {`{"slots":["primary"],"pair":"opus/flow-high"}`, "slot primary's pair \"opus/flow-high\" is not one of"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, args := rdFixture(t)
			stub := newPJStub(t, pjJSON(`{"panel":[`+c.panel+`]}`, ""))
			r := runGuard("review-decide", args, pjEnv(t, rdPolicy, stub))
			if r.Rc != 0 {
				t.Fatalf("rc=%d err=%q", r.Rc, r.Err)
			}
			if strings.Contains(stub.stdin(t), "unusable") {
				t.Error("the decider was asked a second time")
			}
			if !strings.HasSuffix(r.Out, "\npanel-3-primary opus/flow-low") || !strings.Contains(r.Out, c.cause) {
				t.Errorf("out %q err %q, want the fallback naming the cause", r.Out, r.Err)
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
	stub := newPJStub(t, pjJSON(`{"panel":[]}`, ""))
	if r := runGuard("review-decide", args, pjEnv(t, rdPolicy, stub)); r.Rc != 2 || stub.ran() {
		t.Errorf("no diff: rc=%d ran=%v", r.Rc, stub.ran())
	}
	if r := runGuard("review-decide", args[:3], pjEnv(t, rdPolicy, stub)); r.Rc != 2 {
		t.Errorf("three args: rc=%d", r.Rc)
	}
}

// TestReviewDecideTrivialSkipsWithoutAsking: one file with at most three changed lines is skipped
// before the decider runs.
func TestReviewDecideTrivialSkipsWithoutAsking(t *testing.T) {
	t.Parallel()
	_, args := rdFixtureDiff(t, "diff --git a/web/a.tsx b/web/a.tsx\n--- a/web/a.tsx\n+++ b/web/a.tsx\n@@ -1 +1 @@\n-Sav\n+Save\n")
	stub := newPJStub(t, pjJSON(`{"panel":[{"slots":["primary"],"pair":"opus/flow-low"}]}`, ""))
	r := runGuard("review-decide", args, pjEnv(t, rdPolicy, stub))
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
			stub := newPJStub(t, pjJSON(`{"panel":[{"slots":["primary"],"pair":"opus/flow-low"}]}`, ""))
			r := runGuard("review-decide", args, pjEnv(t, rdPolicy, stub))
			if r.Rc != 0 || !stub.ran() || r.Out != "panel-3-primary opus/flow-low" {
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
	stub := newPJStub(t, pjJSON(`{"panel":[{"slots":["primary"],"pair":"opus/flow-low"}]}`, ""))
	r := runGuard("review-decide", args, pjEnv(t, rdPolicy, stub))
	if r.Rc != 0 || r.Out != "panel-3-primary opus/flow-low" {
		t.Fatalf("rc=%d out=%q err=%q", r.Rc, r.Out, r.Err)
	}
}
