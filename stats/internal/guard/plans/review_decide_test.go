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

// rdFixture is a session worktree, a request brief and a panel diff.
func rdFixture(t *testing.T) (wt string, args []string) {
	t.Helper()
	wt = t.TempDir()
	d := t.TempDir()
	brief, diff := filepath.Join(d, "brief.md"), filepath.Join(d, "final.diff")
	guardtest.WriteFile(t, brief, "Request 7: cache the login lookup.\n")
	guardtest.WriteFile(t, diff, "diff --git a/api/auth/login.go b/api/auth/login.go\n+cache\n")
	return wt, []string{wt, "3", brief, diff}
}

func rdPick(t *testing.T, wt, id string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(wt, ".flow", "sdd", "pair-judge", "panel-3-"+id+".pick"))
	if err != nil {
		return ""
	}
	return string(b)
}

// TestReviewDecideWritesOnePickPerSlot: the decider is shown the catalog, the allowed pairs, the
// request and the diff; each slot it picks gets a pick file the hook records as
// `decider: slot <id>: <reason>`.
func TestReviewDecideWritesOnePickPerSlot(t *testing.T) {
	t.Parallel()
	wt, args := rdFixture(t)
	stub := newPJStub(t, pjJSON(`{"panel":[{"slots":["primary"],"pair":"opus/flow-medium","reason":"core"},`+
		`{"slots":["performance"],"pair":"opus/flow-low","reason":"adds a cache"}]}`, ""))
	r := runGuard("review-decide", args, pjEnv(t, rdPolicy, stub))
	if r.Rc != 0 {
		t.Fatalf("rc=%d err=%q", r.Rc, r.Err)
	}
	if got := rdPick(t, wt, "primary"); got != "opus medium decider slot primary: core\n" {
		t.Errorf("primary pick %q", got)
	}
	if got := rdPick(t, wt, "performance"); got != "opus low decider slot performance: adds a cache\n" {
		t.Errorf("performance pick %q", got)
	}
	if r.Out != "panel-3-primary opus/flow-medium\npanel-3-performance opus/flow-low" {
		t.Errorf("stdout %q", r.Out)
	}
	in := stub.stdin(t)
	for _, want := range []string{"## Allowed pairs\n\nopus/flow-low\nopus/flow-medium\n\n## The request", "Request 7: cache the login lookup.", "+cache"} {
		if !strings.Contains(in, want) {
			t.Errorf("digest lacks %q", want)
		}
	}
	if argv := strings.Join(stub.argv(t), " "); !strings.Contains(argv, "## The review catalog") || !strings.Contains(argv, "at most two") {
		t.Error("system prompt lacks the catalog or the two-reviewer cap")
	}
}

// TestReviewDecideSkip: an empty panel writes no pick and prints the skip.
func TestReviewDecideSkip(t *testing.T) {
	t.Parallel()
	wt, args := rdFixture(t)
	stub := newPJStub(t, pjJSON(`{"panel":[],"reason":"a comment typo"}`, ""))
	r := runGuard("review-decide", args, pjEnv(t, rdPolicy, stub))
	if r.Rc != 0 || r.Out != "review-decide: skip — a comment typo" {
		t.Fatalf("rc=%d out=%q err=%q", r.Rc, r.Out, r.Err)
	}
	if rdPick(t, wt, "primary") != "" {
		t.Error("a skip wrote a pick")
	}
}

// TestReviewDecideRefusesAndFallsBack: an answer breaking a rule is never asked again; it falls
// back to primary on panel-reviewer's first base pair, the pick
// naming the cause.
func TestReviewDecideRefusesAndFallsBack(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		panel string
		cause string
	}{
		"three":      {`{"slots":["primary"],"pair":"opus/flow-low"},{"slots":["principles"],"pair":"opus/flow-low"},{"slots":["performance"],"pair":"opus/flow-low"}`, "the panel holds 3 reviewers, at most two"},
		"no primary": {`{"slots":["performance"],"pair":"opus/flow-low"}`, "the panel lacks primary"},
		"mutation":   {`{"slots":["primary"],"pair":"opus/flow-low"},{"slots":["mutation"],"pair":"opus/flow-low"}`, "mutation is not run per request"},
		"bundle":     {`{"slots":["primary","principles"],"pair":"opus/flow-low"}`, "panel entry 1 holds 2 slots, want one"},
		"bad pair":   {`{"slots":["primary"],"pair":"opus/flow-high"}`, "slot primary's pair \"opus/flow-high\" is not one of"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wt, args := rdFixture(t)
			stub := newPJStub(t, pjJSON(`{"panel":[`+c.panel+`]}`, ""))
			r := runGuard("review-decide", args, pjEnv(t, rdPolicy, stub))
			if r.Rc != 0 {
				t.Fatalf("rc=%d err=%q", r.Rc, r.Err)
			}
			if strings.Contains(stub.stdin(t), "unusable") {
				t.Error("the decider was asked a second time")
			}
			if got := rdPick(t, wt, "primary"); !strings.HasPrefix(got, "opus low fallback slot primary: ") || !strings.Contains(got, c.cause) {
				t.Errorf("primary pick %q, want the fallback naming the cause", got)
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
