package plans

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// rdPolicy gives the decider one pair and panel-reviewer two base pairs.
var rdPolicy = pjPolicy(dgpvPolicy, `"panel-reviewer":{"base":["opus/flow-low","opus/flow-medium"],"optin":[],"marked":[]}`)

// rdFixture is a session worktree whose project declares `## security paths` (security) or none, a
// request brief, a panel diff touching api/auth/login.go and its groups file.
func rdFixture(t *testing.T, security bool) (wt string, args []string) {
	t.Helper()
	wt = t.TempDir()
	project := "# Project\n"
	if security {
		project += "\n## security paths\n\napi/auth/**\n"
	}
	d := t.TempDir()
	files := map[string]string{
		filepath.Join(wt, ".flow", "project.md"): project,
		filepath.Join(d, "brief.md"):             "Request 7: cache the login lookup.\n",
		filepath.Join(d, "final.diff"):           "diff --git a/api/auth/login.go b/api/auth/login.go\n+cache\n",
		filepath.Join(d, "final.groups.md"):      "## api/auth\n\n- login.go +1 -0\n",
	}
	for p, body := range files {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return wt, []string{wt, "3", filepath.Join(d, "brief.md"), filepath.Join(d, "final.diff")}
}

func rdPick(t *testing.T, wt, id string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(wt, ".superpowers", "sdd", "pair-judge", "panel-3-"+id+".pick"))
	if err != nil {
		return ""
	}
	return string(b)
}

// TestReviewDecideWritesOnePickPerSlot: the decider is shown the catalog, the allowed pairs, the
// request, the diff groups and the diff; each slot it picks gets a pick file the hook records as
// `decider: slot <id>: <reason>`.
func TestReviewDecideWritesOnePickPerSlot(t *testing.T) {
	t.Parallel()
	wt, args := rdFixture(t, false)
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
	for _, want := range []string{"- `panel-reviewer`: opus/flow-low, opus/flow-medium", "Request 7: cache the login lookup.",
		"## api/auth", "+cache", "## Files matching `## security paths`\n\nnone"} {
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
	wt, args := rdFixture(t, false)
	stub := newPJStub(t, pjJSON(`{"panel":[],"reason":"a comment typo"}`, ""))
	r := runGuard("review-decide", args, pjEnv(t, rdPolicy, stub))
	if r.Rc != 0 || r.Out != "review-decide: skip — a comment typo" {
		t.Fatalf("rc=%d out=%q err=%q", r.Rc, r.Out, r.Err)
	}
	if rdPick(t, wt, "primary") != "" {
		t.Error("a skip wrote a pick")
	}
}

// TestReviewDecideRefusesAndFallsBack: an answer breaking a rule is asked again with the cause; a
// second unusable answer falls back to primary, plus security on a path match, on panel-reviewer's
// first base pair.
func TestReviewDecideRefusesAndFallsBack(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		security bool
		panel    string
		cause    string
		fallback []string
	}{
		"three":       {false, `{"slots":["primary"],"pair":"opus/flow-low"},{"slots":["principles"],"pair":"opus/flow-low"},{"slots":["performance"],"pair":"opus/flow-low"}`, "the panel holds 3 reviewers, at most two", []string{"primary"}},
		"no primary":  {false, `{"slots":["performance"],"pair":"opus/flow-low"}`, "the panel lacks primary", []string{"primary"}},
		"mutation":    {false, `{"slots":["primary"],"pair":"opus/flow-low"},{"slots":["mutation"],"pair":"opus/flow-low"}`, "mutation is not run per request", []string{"primary"}},
		"bundle":      {false, `{"slots":["primary","principles"],"pair":"opus/flow-low"}`, "panel entry 1 holds 2 slots, want one", []string{"primary"}},
		"bad pair":    {false, `{"slots":["primary"],"pair":"opus/flow-high"}`, "slot primary's pair opus/flow-high is not one of", []string{"primary"}},
		"no security": {true, `{"slots":["primary"],"pair":"opus/flow-low"}`, "api/auth/login.go matches `## security paths` and the panel lacks security", []string{"primary", "security"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wt, args := rdFixture(t, c.security)
			stub := newPJStub(t, pjJSON(`{"panel":[`+c.panel+`]}`, ""))
			r := runGuard("review-decide", args, pjEnv(t, rdPolicy, stub))
			if r.Rc != 0 {
				t.Fatalf("rc=%d err=%q", r.Rc, r.Err)
			}
			if !strings.Contains(stub.stdin(t), c.cause) {
				t.Errorf("the second ask does not name %q", c.cause)
			}
			for _, id := range c.fallback {
				if got := rdPick(t, wt, id); !strings.HasPrefix(got, "opus low fallback slot "+id+": ") || !strings.Contains(got, c.cause) {
					t.Errorf("%s pick %q, want the fallback naming the cause", id, got)
				}
			}
		})
	}
}

// TestReviewDecideKeepsASecuritySlot: on a path match primary plus security is usable as answered.
func TestReviewDecideKeepsASecuritySlot(t *testing.T) {
	t.Parallel()
	wt, args := rdFixture(t, true)
	stub := newPJStub(t, pjJSON(`{"panel":[{"slots":["primary"],"pair":"opus/flow-low","reason":"a"},{"slots":["security"],"pair":"opus/flow-medium","reason":"login path"}]}`, ""))
	if r := runGuard("review-decide", args, pjEnv(t, rdPolicy, stub)); r.Rc != 0 {
		t.Fatalf("rc=%d err=%q", r.Rc, r.Err)
	}
	if got := rdPick(t, wt, "security"); got != "opus medium decider slot security: login path\n" {
		t.Errorf("security pick %q", got)
	}
	if !strings.Contains(stub.stdin(t), "## Files matching `## security paths`\n\n- api/auth/login.go") {
		t.Error("digest does not name the matching file")
	}
}

// TestReviewDecideUsage: a missing groups file or a wrong argument count is a usage error.
func TestReviewDecideUsage(t *testing.T) {
	t.Parallel()
	_, args := rdFixture(t, false)
	if err := os.Remove(strings.TrimSuffix(args[3], ".diff") + ".groups.md"); err != nil {
		t.Fatal(err)
	}
	stub := newPJStub(t, pjJSON(`{"panel":[]}`, ""))
	if r := runGuard("review-decide", args, pjEnv(t, rdPolicy, stub)); r.Rc != 2 || stub.ran() {
		t.Errorf("no groups file: rc=%d ran=%v", r.Rc, stub.ran())
	}
	if r := runGuard("review-decide", args[:3], pjEnv(t, rdPolicy, stub)); r.Rc != 2 {
		t.Errorf("three args: rc=%d", r.Rc)
	}
}
