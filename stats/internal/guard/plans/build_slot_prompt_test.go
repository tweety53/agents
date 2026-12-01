package plans

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// TestBuildSlotPrompt renders the primary slot from the repository's own templates: every
// placeholder filled, the body dedented, one REPORT FILE; a fix round carries the FIX-ROUND SCOPE
// blockquote; two joined ids, mutation without copies and an unfilled placeholder are usage errors.
func TestBuildSlotPrompt(t *testing.T) {
	t.Parallel()
	skill, _ := filepath.Abs("../../../../skills/flow")
	wt := t.TempDir()
	d := bspDiffDir(t)
	r := runGuard("build-slot-prompt", []string{skill, wt, "2", "primary",
		"-diff", d + "/fix-round-2.diff", "-artifacts", "/c/proposal.md,/c/design.md", "-standards", "",
		"-global-constraints", "none", "-repo", "gymie", "-fix-report", "/r/panel-fix-report-2.md", "-panel", "primary,principles,security"}, core.Env{})
	if r.Rc != 0 {
		t.Fatalf("rc %d: %s", r.Rc, r.Out)
	}
	path := filepath.Join(wt, ".superpowers/sdd/slot-prompt-2-primary-gymie.md")
	if strings.TrimSpace(r.Stdout) != path {
		t.Errorf("stdout %q, want %q", r.Stdout, path)
	}
	got, _ := os.ReadFile(path)
	s := string(got)
	for _, want := range []string{
		"Read " + skill + "/worker-brief.md in full first — its **Every dispatch** and **Review mode** paragraphs bind you",
		"SECTION: gymie",
		"PANEL SLOTS: primary, principles, security",
		"> **FIX-ROUND SCOPE:**",
		"`/r/panel-fix-report-2.md`",
		"## PASS primary\n\nYou are a Senior Code Reviewer",
		"**Diff file:** " + d + "/fix-round-2.diff",
		"**Change artifacts:** /c/proposal.md, /c/design.md",
		"Categorize by actual severity",
		"REPORT FILE: " + wt + "/.superpowers/sdd/panel-report-2-primary-gymie.md",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	if m := regexp.MustCompile(`\[[A-Z_]+\]`).FindString(s); m != "" {
		t.Errorf("placeholder %s left unfilled", m)
	}
	if strings.Contains(s, "<fix report>") || strings.Contains(s, "```") {
		t.Errorf("unfilled fix report or a fence left in the prompt")
	}
	if strings.Contains(s, "## PASS principles") {
		t.Errorf("a one-slot prompt carries a second PASS section")
	}
	if r := runGuard("build-slot-prompt", []string{skill, wt, "2", "principles+failure-modes", "-diff", d + "/fix-round-2.diff",
		"-standards", "", "-global-constraints", "none"}, core.Env{}); r.Rc != 2 || !strings.Contains(r.Err, "one slot") {
		t.Errorf("two joined ids: rc %d err %q, want 2 naming one slot", r.Rc, r.Err)
	}
	if r := runGuard("build-slot-prompt", []string{skill, wt, "0", "mutation", "-diff", d + "/x.diff"}, core.Env{}); r.Rc != 2 {
		t.Errorf("mutation without -copies: rc %d, want 2", r.Rc)
	}
	if r := runGuard("build-slot-prompt", []string{skill, wt, "0", "primary", "-diff", d + "/x.diff"}, core.Env{}); r.Rc != 2 {
		t.Errorf("primary without -artifacts: rc %d, want 2", r.Rc)
	}
}

// TestBuildSlotPromptUnread renders a role's same-round re-dispatch over the sections its report
// left unread: one SECTION line per section, and its brief and report named `…-unread`.
func TestBuildSlotPromptUnread(t *testing.T) {
	t.Parallel()
	skill, _ := filepath.Abs("../../../../skills/flow")
	wt := t.TempDir()
	d := bspDiffDir(t)
	r := runGuard("build-slot-prompt", []string{skill, wt, "1", "principles", "-diff", d + "/final-review.diff",
		"-standards", "", "-global-constraints", "none", "-unread", "gymie,gymie-frontend", "-panel", "primary,principles"}, core.Env{})
	if r.Rc != 0 {
		t.Fatalf("rc %d: %s", r.Rc, r.Out)
	}
	path := filepath.Join(wt, ".superpowers/sdd/slot-prompt-1-principles-unread.md")
	if strings.TrimSpace(r.Stdout) != path {
		t.Errorf("stdout %q, want %q", r.Stdout, path)
	}
	got, _ := os.ReadFile(path)
	s := string(got)
	for _, want := range []string{"SECTION: gymie\n", "SECTION: gymie-frontend\n",
		"REPORT FILE: " + wt + "/.superpowers/sdd/panel-report-1-principles-unread.md"} {
		if !strings.Contains(s, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	if r := runGuard("build-slot-prompt", []string{skill, wt, "1", "principles", "-diff", d + "/x.diff", "-standards", "",
		"-global-constraints", "none", "-unread", "a", "-repo", "b"}, core.Env{}); r.Rc != 2 {
		t.Errorf("-unread with -repo: rc %d, want 2", r.Rc)
	}
}

// TestBuildSlotPromptMutation renders the mutation slot's brief: the mutation-testing brief and the
// MUTATION ENTRY CONTEXT paragraph from the skill's own files, the throwaway copies it works in,
// and each named test listed by path beneath the paragraph.
func TestBuildSlotPromptMutation(t *testing.T) {
	t.Parallel()
	skill, _ := filepath.Abs("../../../../skills/flow")
	wt := t.TempDir()
	d := bspDiffDir(t)
	test := filepath.Join(t.TempDir(), "foo_test.go")
	if err := os.WriteFile(test, []byte("func TestFoo(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := runGuard("build-slot-prompt", []string{skill, wt, "1", "mutation", "-diff", d + "/final-review.diff",
		"-copies", "/w-mutation-1,/f-mutation-1", "-tests", test, "-panel", "primary,mutation"}, core.Env{})
	if r.Rc != 0 {
		t.Fatalf("rc %d: %s", r.Rc, r.Out)
	}
	got, _ := os.ReadFile(filepath.Join(wt, ".superpowers/sdd/slot-prompt-1-mutation.md"))
	s := string(got)
	for _, want := range []string{
		"## PASS mutation\n",
		"**Diff file:** " + d + "/final-review.diff",
		"MUTATION COPIES: /w-mutation-1, /f-mutation-1",
		"Wherever the panel dispatches Mutation, the dispatch prompt carries a mutation-testing",
		"Never run `git worktree add`",
		"> **MUTATION ENTRY CONTEXT:**",
		"### " + test + "\n\nRead by path.",
		"REPORT FILE: " + wt + "/.superpowers/sdd/panel-report-1-mutation.md",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	if strings.Contains(s, "## The throwaway worktree") || strings.Contains(s, "### Principles") {
		t.Errorf("the mutation brief ran past its section")
	}
	if r := runGuard("build-slot-prompt", []string{skill, wt, "1", "mutation+primary", "-diff", d + "/x.diff", "-copies", "/w"}, core.Env{}); r.Rc != 2 {
		t.Errorf("mutation bundled: rc %d, want 2", r.Rc)
	}
}

// TestBuildSlotPromptMutationTestsNotInlined: a test file is named by path, never inlined, so the
// prompt stays small however large the file is.
func TestBuildSlotPromptMutationTestsNotInlined(t *testing.T) {
	t.Parallel()
	skill, _ := filepath.Abs("../../../../skills/flow")
	wt := t.TempDir()
	d := bspDiffDir(t)
	big := filepath.Join(t.TempDir(), "big_test.go")
	if err := os.WriteFile(big, []byte(strings.Repeat("x", 300_000)), 0o644); err != nil {
		t.Fatal(err)
	}
	r := runGuard("build-slot-prompt", []string{skill, wt, "1", "mutation", "-diff", d + "/final-review.diff",
		"-copies", "/w", "-tests", big, "-panel", "primary,mutation"}, core.Env{})
	if r.Rc != 0 {
		t.Fatalf("rc %d: %s", r.Rc, r.Out)
	}
	got, _ := os.ReadFile(filepath.Join(wt, ".superpowers/sdd/slot-prompt-1-mutation.md"))
	if len(got) >= 100000 || !strings.Contains(string(got), "### "+big+"\n\nRead by path.") {
		t.Errorf("prompt is %d bytes or lacks the by-path line", len(got))
	}
}

// bspDiffDir is a directory holding the <diff>.groups.md every slot prompt requires beside its diff.
func bspDiffDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	for _, n := range []string{"final-review", "fix-round-2", "x"} {
		if err := os.WriteFile(filepath.Join(d, n+".groups.md"), []byte("## x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, n+".diff"), []byte("# worktree: /w\ndiff --git a/x.go b/x.go\n+x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

// TestBuildSlotPromptRefusesWithoutDiffGroups: every slot, mutation included, needs its diff's groups file
// beside it; exit 2 names the guard that writes it and no prompt is written.
func TestBuildSlotPromptRefusesWithoutDiffGroups(t *testing.T) {
	t.Parallel()
	skill, _ := filepath.Abs("../../../../skills/flow")
	for _, id := range []string{"primary", "mutation"} {
		wt := t.TempDir()
		d := t.TempDir()
		// another diff's groups file beside it does not satisfy the check
		if err := os.WriteFile(filepath.Join(d, "late-fix.groups.md"), []byte("## x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		r := runGuard("build-slot-prompt", []string{skill, wt, "1", id, "-diff", d + "/final-review.diff",
			"-copies", "/w", "-artifacts", "/c/p.md", "-standards", "", "-global-constraints", "none", "-panel", id}, core.Env{})
		if r.Rc != 2 || !strings.Contains(r.Out, "flow-guard diff-groups <abs-worktree> <diff-file>") {
			t.Errorf("%s: rc %d: %s", id, r.Rc, r.Out)
		}
		if m, _ := filepath.Glob(filepath.Join(wt, ".superpowers/sdd/slot-prompt-*")); len(m) != 0 {
			t.Errorf("%s: wrote %v", id, m)
		}
	}
}

// TestBuildSlotPromptDiffIndex: the prompt carries a per-file line-range index of the diff; every
// listed range stays under the one-Read caps by lines and by bytes, a long-lined file splits into
// several ranges, a line over the byte budget is marked to be Grepped, the ranges cover each
// file's section of the diff exactly, and two repositories' same-named files stay apart.
func TestBuildSlotPromptDiffIndex(t *testing.T) {
	t.Parallel()
	skill, _ := filepath.Abs("../../../../skills/flow")
	wt, d := t.TempDir(), bspDiffDir(t)
	long := strings.Repeat("x", 900)
	var diff strings.Builder
	diff.WriteString("# worktree: /w\ndiff --git a/small.go b/small.go\n+a\n")
	diff.WriteString("diff --git a/big.go b/big.go\n")
	for i := 0; i < 200; i++ {
		diff.WriteString("+" + long + "\n")
	}
	diff.WriteString("diff --git a/many.go b/many.go\n")
	for i := 0; i < 2500; i++ {
		diff.WriteString("+y\n")
	}
	diff.WriteString("# worktree: /v — merge base abc\ndiff --git a/small.go b/small.go\n+" + strings.Repeat("z", 50000) + "\n")
	if err := os.WriteFile(d+"/x.diff", []byte(diff.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	r := runGuard("build-slot-prompt", []string{skill, wt, "1", "primary", "-diff", d + "/x.diff", "-artifacts", "/c/p.md",
		"-standards", "", "-global-constraints", "none"}, core.Env{})
	if r.Rc != 0 {
		t.Fatalf("rc %d: %s", r.Rc, r.Out)
	}
	got, _ := os.ReadFile(strings.TrimSpace(r.Stdout))
	lines := strings.Split(diff.String(), "\n")
	re := regexp.MustCompile(`(?m)^- (\S+): (.+)$`)
	seen := map[string]int{}
	for _, m := range re.FindAllStringSubmatch(string(got), -1) {
		for _, rg := range strings.Split(m[2], ", ") {
			var a, b int
			if _, err := fmt.Sscanf(rg, "%d-%d", &a, &b); err != nil {
				t.Fatalf("range %q: %v", rg, err)
			}
			over := len(strings.Join(lines[a-1:b], "\n")) > bspIndexMaxBytes
			if over != strings.HasSuffix(rg, "(one line over one Read: Grep it)") {
				t.Errorf("%s %s: over the byte budget %v, Grep mark disagrees", m[1], rg, over)
			}
			if b-a+1 > bspIndexMaxLines || over && a != b {
				t.Errorf("%s %s exceeds one Read", m[1], rg)
			}
			seen[m[1]] += b - a + 1
		}
	}
	if want := map[string]int{"/w/small.go": 2, "/w/big.go": 201, "/w/many.go": 2501, "/v/small.go": 2}; fmt.Sprint(seen) != fmt.Sprint(want) {
		t.Errorf("indexed lines per file %v, want %v", seen, want)
	}
	if big := regexp.MustCompile(`(?m)^- /w/big\.go: .*$`).FindString(string(got)); strings.Count(big, ",") < 3 {
		t.Errorf("long-lined big.go not split into several ranges:\n%s", got)
	}
}
