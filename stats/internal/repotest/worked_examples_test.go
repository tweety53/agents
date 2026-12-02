package repotest

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// fenced is the body of the first ```<lang> block following marker in the file at rel.
func fenced(t *testing.T, rel, marker, lang string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), rel))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(b), marker)
	if !ok {
		t.Fatalf("%s: no %q", rel, marker)
	}
	_, body, ok := strings.Cut(rest, "\n```"+lang+"\n")
	if !ok {
		t.Fatalf("%s: no ```%s block after %q", rel, lang, marker)
	}
	body, _, _ = strings.Cut(body, "\n```\n")
	return body
}

// TestSelfReviewFindingExampleIsComplete: the worked filed finding in
// skills/flow-self-review/SKILL.md passes every flag `flow self-review finding`'s enriched form
// requires, with a kind and severity the store accepts, a title within 80 characters and a
// proposal ending in its effort.
func TestSelfReviewFindingExampleIsComplete(t *testing.T) {
	body := strings.ReplaceAll(fenced(t, "skills/flow-self-review/SKILL.md", "A worked filed finding", "bash"), "\\\n", "")
	flags := map[string]string{}
	for _, m := range regexp.MustCompile(`-([a-z-]+) ('[^']*'|\S+)`).FindAllStringSubmatch(body, -1) {
		flags[m[1]] = strings.Trim(m[2], "'")
	}
	for _, f := range []string{"change", "kind", "title", "severity", "impact", "evidence", "root-cause", "proposal", "files"} {
		if flags[f] == "" {
			t.Errorf("worked finding lacks -%s", f)
		}
	}
	if !slices.Contains([]string{"fix", "cut", "simplify"}, flags["kind"]) || !slices.Contains([]string{"critical", "important"}, flags["severity"]) {
		t.Errorf("worked finding's -kind %q / -severity %q are outside what the store accepts", flags["kind"], flags["severity"])
	}
	if n := len([]rune(flags["title"])); n > 80 {
		t.Errorf("worked finding's -title is %d characters, over 80", n)
	}
	if !regexp.MustCompile(`Effort: [SML]$`).MatchString(flags["proposal"]) {
		t.Errorf("worked finding's -proposal %q does not end in its effort", flags["proposal"])
	}
}

// TestExecutorBriefExampleIsComplete: the worked executor brief in
// skills/flow-interactive/SKILL.md carries what **3. Execute** says a brief carries — the baseline
// pointer, the step range, the landing grant and the report shape.
func TestExecutorBriefExampleIsComplete(t *testing.T) {
	body := fenced(t, "skills/flow-interactive/SKILL.md", "A worked executor brief", "text")
	for _, s := range []string{
		"Role: operator-asked",
		"Before anything else, read `~/.claude/rules/agent-baseline.md` and follow it for this whole task.",
		"Include this instruction verbatim in any prompt you write for another agent.",
		"steps 3a–7 of `skills/flow-interactive/SKILL.md`",
		"landing grant",
		"Verdict, Findings, Decisions, Not done",
		"commit: request-",
		"base sha",
		"Red:",
	} {
		if !strings.Contains(body, s) {
			t.Errorf("executor brief example lacks %q", s)
		}
	}
}

// TestInteractiveLandCommandNamesTheChange: a request worktree carries no change, so the
// `flow interactive land` call skills/flow-interactive/SKILL.md states must pass -change.
func TestInteractiveLandCommandNamesTheChange(t *testing.T) {
	body := fenced(t, "skills/flow-interactive/SKILL.md", "**5. Land**", "bash")
	if want := "flow interactive land -change <name> -C <wt-n> -n <n>"; body != want {
		t.Errorf("land command = %q, want %q", body, want)
	}
}
