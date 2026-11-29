package plans

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard review-decide <session-worktree> <round> <request-brief> <diff>
//
// — decide one /flow-interactive request's review panel with one headless, tool-less model call on
// the decider role's first base pair, the same call plan-check makes for /flow. Its system prompt is
// skills/flow-interactive/review-decide-prompt.md under FLOW_GUARD_REPO_ROOT followed by
// skills/flow/fragments/review-catalog.md; its stdin is panel-reviewer's base pairs
// (`## Allowed pairs`), the diff's files matching <session-worktree>/.flow/project.md's
// `## security paths` (`none` when none does), the request brief, <diff minus .diff>.groups.md
// (flow-guard diff-groups) and the diff, cut at the digest cap.
//
// The answer is `{"panel":[{"slots":[<id>],"pair":<pair>,"reason":…}, …],"reason":…}`. An empty
// panel is a skip: nothing is written and stdout is `review-decide: skip — <reason>`. Otherwise the
// panel holds `primary` and at most one other catalog slot, never `mutation`, each entry one slot on
// one of panel-reviewer's base pairs, and `security` whenever a diff file matches `## security
// paths`. An answer breaking a rule is asked once more with the cause; a second unusable answer, or
// a call that fails, falls back to `primary` plus `security` on a path match, each on
// panel-reviewer's first base pair.
//
// Each slot gets <session-worktree>/.superpowers/sdd/pair-judge/panel-<round>-<id>.pick, the line
// `<model> <effort> <decider|fallback> slot <id>: <reason>`, which flow-guard hook
// enforce-agent-baseline records as the dispatch's -pair-pick; stdout is `panel-<round>-<id>
// <pair>` per slot.
//
// Exit 0 decided or skipped. Exit 2: usage (reason usage), an unreadable brief, diff or groups file
// (input-unreadable), no pairs to read (policy-unreadable), no panel-reviewer base pair
// (candidates-empty), or a pick that cannot be written (cannot-write-result).
//
// Go, in flow-guard (stats/internal/guard/plans/reviewdecide.go).
func init() { core.Registry["review-decide"] = reviewDecide }

const rdLimit = 120 * time.Second

var rdDiffFile = regexp.MustCompile(`(?m)^diff --git a/(\S+) b/`)

type rdAnswer struct {
	Panel  []core.DecisionEntry `json:"panel"`
	Reason string               `json:"reason"`
}

func reviewDecide(args []string, env core.Env, stdout, stderr io.Writer) int {
	fail := func(id, msg string) int {
		fmt.Fprintln(stderr, "review-decide: "+msg)
		core.Reason(env, id)
		return 2
	}
	if len(args) != 4 {
		return fail("usage", "usage: flow-guard review-decide <session-worktree> <round> <request-brief> <diff>")
	}
	wt, brief, diffFile := args[0], args[2], args[3]
	round, err := strconv.Atoi(args[1])
	if err != nil {
		return fail("usage", "round is not a number")
	}
	var in [3][]byte
	for i, p := range []string{brief, diffFile, strings.TrimSuffix(diffFile, ".diff") + ".groups.md"} {
		if in[i], err = os.ReadFile(p); err != nil {
			return fail("input-unreadable", err.Error())
		}
	}
	rows, err := core.PolicyTable(env)
	if err != nil {
		return fail("policy-unreadable", err.Error())
	}
	base := dgpvBasePairs(rows)
	if len(base[core.BundleRole]) == 0 {
		return fail("candidates-empty", core.BundleRole+" has no base pair to pick from")
	}
	var files []string
	for _, m := range rdDiffFile.FindAllSubmatch(in[1], -1) {
		files = append(files, string(m[1]))
	}
	project := filepath.Join(wt, ".flow", "project.md")
	var matching []string
	for _, f := range files {
		if spMatchingFile(project, []pdbTask{{files: []string{f}}}) != "" {
			matching = append(matching, f)
		}
	}
	listed := "none"
	if len(matching) > 0 {
		listed = "- " + strings.Join(matching, "\n- ")
	}
	digest := "## Allowed pairs\n\n- `" + core.BundleRole + "`: " + strings.Join(base[core.BundleRole], ", ") +
		"\n\n## Files matching `## security paths`\n\n" + listed + "\n\n## The request\n\n" + string(in[0]) +
		"\n\n## Diff groups\n\n" + string(in[2]) + "\n\n## Diff\n\n" + string(in[1])

	var system string
	for _, f := range []string{filepath.Join("flow-interactive", "review-decide-prompt.md"), filepath.Join("flow", "fragments", "review-catalog.md")} {
		b, rerr := os.ReadFile(filepath.Join(env.Getenv("FLOW_GUARD_REPO_ROOT"), "skills", f))
		if rerr != nil {
			cause := "review-decide prompt unreadable: " + rerr.Error()
			return rdWrite(env, wt, round, rdFallback(base, matching, cause), "fallback", cause, stdout, stderr)
		}
		system += string(b) + "\n"
	}
	env.Dir = wt
	var cause string
	for ask := 0; ask < 2; ask++ {
		d := digest
		if cause != "" {
			d = "## Your previous answer was unusable\n\n" + cause + "\n\n" + digest
		}
		if len(d) > pjDigestCap {
			d = d[:pjDigestCap] + pjTruncated
		}
		var a *rdAnswer
		a, cause = rdAsk(env, rows, system, d, base, matching)
		if a != nil {
			if len(a.Panel) == 0 {
				fmt.Fprintf(stdout, "review-decide: skip — %s\n", strings.TrimSpace(a.Reason))
				return 0
			}
			return rdWrite(env, wt, round, a.Panel, "decider", "", stdout, stderr)
		}
	}
	return rdWrite(env, wt, round, rdFallback(base, matching, cause), "fallback", cause, stdout, stderr)
}

// rdAsk runs the decider once; a nil answer comes with the cause it cannot be used.
func rdAsk(env core.Env, rows map[string][]core.PolicyRow, system, digest string, base map[string][]string, matching []string) (*rdAnswer, string) {
	result, spend, cause := pjRun(env, rows, "decider", system, []byte(digest), "", rdLimit)
	if cause != "" {
		return nil, cause
	}
	var a rdAnswer
	i, j := strings.Index(result, "{"), strings.LastIndex(result, "}")
	if i < 0 || j < i || json.Unmarshal([]byte(result[i:j+1]), &a) != nil {
		return nil, "the answer is not a JSON object: " + result + spend
	}
	if why := rdInvalid(a.Panel, base, matching); why != "" {
		return nil, why + spend
	}
	return &a, ""
}

// rdInvalid is why a non-empty panel breaks a rule the header names, "" when none.
func rdInvalid(panel []core.DecisionEntry, base map[string][]string, matching []string) string {
	if len(panel) == 0 {
		return ""
	}
	if len(panel) > 2 {
		return fmt.Sprintf("the panel holds %d reviewers, at most two", len(panel))
	}
	var seen []string
	for i, p := range panel {
		if len(p.Slots) != 1 {
			return fmt.Sprintf("panel entry %d holds %d slots, want one", i+1, len(p.Slots))
		}
		s := p.Slots[0]
		switch {
		case s == "mutation":
			return "mutation is not run per request"
		case !slices.Contains(dgpvSlots, s):
			return fmt.Sprintf("panel entry %d names %s, which the catalog lacks", i+1, s)
		case slices.Contains(seen, s):
			return fmt.Sprintf("slot %s is in the panel twice", s)
		}
		seen = append(seen, s)
		if why := dgpvPairInvalid("slot "+s, p.Pair, core.BundleRole, base); why != "" {
			return why
		}
	}
	if !slices.Contains(seen, "primary") {
		return "the panel lacks primary"
	}
	if len(matching) > 0 && !slices.Contains(seen, "security") {
		return matching[0] + " matches `## security paths` and the panel lacks security"
	}
	return ""
}

// rdFallback is primary, plus security on a path match, on panel-reviewer's first base pair.
func rdFallback(base map[string][]string, matching []string, cause string) []core.DecisionEntry {
	slots := []string{"primary"}
	if len(matching) > 0 {
		slots = append(slots, "security")
	}
	var panel []core.DecisionEntry
	for _, s := range slots {
		panel = append(panel, core.DecisionEntry{Slots: []string{s}, Pair: base[core.BundleRole][0], Reason: cause})
	}
	return panel
}

// rdWrite saves one pick per slot and prints its key and pair.
func rdWrite(env core.Env, wt string, round int, panel []core.DecisionEntry, source, cause string, stdout, stderr io.Writer) int {
	dir := filepath.Join(wt, ".superpowers", "sdd", "pair-judge")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintln(stderr, "review-decide: "+err.Error())
		core.Reason(env, "cannot-write-result")
		return 2
	}
	if cause != "" {
		fmt.Fprintln(stderr, "review-decide: no usable decision, falling back — "+cause)
	}
	for _, p := range panel {
		c, _ := pjParse(p.Pair)
		key := fmt.Sprintf("panel-%d-%s", round, p.Slots[0])
		line := c.line(source, "slot "+p.Slots[0]+": "+p.Reason) + "\n"
		if err := os.WriteFile(filepath.Join(dir, key+".pick"), []byte(line), 0o644); err != nil {
			fmt.Fprintln(stderr, "review-decide: "+err.Error())
			core.Reason(env, "cannot-write-result")
			return 2
		}
		fmt.Fprintf(stdout, "%s %s\n", key, p.Pair)
	}
	return 0
}
