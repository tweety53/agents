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
// — decide whether one /flow-interactive request is reviewed, by `primary` alone, with one
// headless, tool-less model call on the decider role's first base pair, the same call plan-check
// makes for /flow. Its system prompt is skills/flow-interactive/review-decide-prompt.md under
// FLOW_GUARD_REPO_ROOT; its stdin is panel-reviewer's base pairs, one per line (`## Allowed
// pairs`), the request brief and the diff, cut at the digest cap.
//
// The answer is `{"panel":[{"slots":[<id>],"pair":<pair>,"reason":…}, …],"reason":…}`. An empty
// panel is a skip: nothing is written and stdout is `review-decide: skip — <reason>`. Otherwise the
// panel is one entry, `primary` alone, on one of panel-reviewer's base pairs. The decider is asked
// once: an answer breaking a rule, or a call that fails, falls back to `primary` on
// panel-reviewer's first base pair.
//
// Size rule, read from the diff before the call: a trivial diff (one file, at most rdTrivialLines
// changed lines) is skipped without asking. A deletion, rename, binary, mode-only or omitted file,
// or a risky path (rdRiskyPath), is never trivial.
//
// Stdout is `panel-<round>-primary <pair>`.
//
// Exit 0 decided or skipped. Exit 2: usage (reason usage), an unreadable brief or diff
// (input-unreadable), no pairs to read (policy-unreadable), or no panel-reviewer base pair
// (candidates-empty).
//
// Go, in flow-guard (stats/internal/guard/plans/reviewdecide.go).
func init() { core.Registry["review-decide"] = reviewDecide }

const (
	rdLimit        = 120 * time.Second
	rdTrivialLines = 3
)

// rdRiskyPath matches lint/CI/test-config, migration, auth and deploy paths, never trivial.
var rdRiskyPath = regexp.MustCompile(`(^|/)(\.github|deploy|auth)/|migrations|(^|/)\.golangci|\.editorconfig$|(^|/)detekt\.yml$|(^|/)\.?(eslint|prettier|stylelint|ktlint|ruff|lint)[^/]*$`)

// rdSize is the diff's changed-file count and changed-line count; large is
// set by any deletion, rename, binary, mode-only or omitted file, or risky path.
func rdSize(diff string) (files, lines int, large bool) {
	inHunk := false
	for _, l := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git a/"):
			files++
			inHunk = false
			p := strings.SplitN(strings.TrimPrefix(l, "diff --git a/"), " ", 2)[0]
			large = large || rdRiskyPath.MatchString(p)
		case strings.HasPrefix(l, "@@"):
			inHunk = true
		case !strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "-") && strings.Contains(l, ": diff omitted ("):
			large = true
		case !inHunk && (strings.HasPrefix(l, "+++ ") || strings.HasPrefix(l, "--- ")):
		case !inHunk && rdNonContent(l):
			large = true
		case strings.HasPrefix(l, "+"), strings.HasPrefix(l, "-"):
			lines++
		}
	}
	return files, lines, large
}

// rdNonContent is a file header that hides its change from the line count.
func rdNonContent(l string) bool {
	for _, p := range []string{"deleted file mode", "rename from", "similarity index", "Binary files", "old mode", "new mode"} {
		if strings.HasPrefix(l, p) {
			return true
		}
	}
	return false
}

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
	harness, pos, ok := pjResolveHarness(args, env)
	if !ok || len(pos) != 4 {
		return fail("usage", "usage: flow-guard review-decide [--harness claude|antigravity] <session-worktree> <round> <request-brief> <diff>")
	}
	wt, brief, diffFile := pos[0], pos[2], pos[3]
	round, err := strconv.Atoi(pos[1])
	if err != nil {
		return fail("usage", "round is not a number")
	}
	var in [2][]byte
	for i, p := range []string{brief, diffFile} {
		if in[i], err = os.ReadFile(p); err != nil {
			return fail("input-unreadable", err.Error())
		}
	}
	rows, err := core.PolicyTable(env)
	if err != nil {
		return fail("policy-unreadable", err.Error())
	}
	base := dgpvBasePairs(rows)
	var filtered []string
	for _, c := range pjCandidatesForHarness(rows, core.BundleRole, harness) {
		filtered = append(filtered, c.pair)
	}
	base[core.BundleRole] = filtered
	if len(base[core.BundleRole]) == 0 {
		return fail("candidates-empty", core.BundleRole+" has no "+harness+" base pair to pick from")
	}
	files, lines, large := rdSize(string(in[1]))
	if !large && files == 1 && lines <= rdTrivialLines {
		fmt.Fprintf(stdout, "review-decide: skip — trivial diff (%d changed lines in one file)\n", lines)
		return 0
	}
	digest := "## Allowed pairs\n\n" + strings.Join(base[core.BundleRole], "\n") +
		"\n\n## The request\n\n" + string(in[0]) + "\n\n## Diff\n\n" + string(in[1])

	system, err := os.ReadFile(filepath.Join(env.Getenv("FLOW_GUARD_REPO_ROOT"), "skills", "flow-interactive", "review-decide-prompt.md"))
	if err != nil {
		cause := "review-decide prompt unreadable: " + err.Error()
		return rdPrint(round, rdFallback(base, cause), cause, stdout, stderr)
	}
	env.Dir = wt
	if len(digest) > pjDigestCap {
		digest = digest[:pjDigestCap] + pjTruncated
	}
	a, cause := rdAsk(env, rows, string(system), digest, base)
	if a == nil {
		return rdPrint(round, rdFallback(base, cause), cause, stdout, stderr)
	}
	if len(a.Panel) == 0 {
		fmt.Fprintf(stdout, "review-decide: skip — %s\n", strings.TrimSpace(a.Reason))
		return 0
	}
	return rdPrint(round, a.Panel, "", stdout, stderr)
}

// rdAsk runs the decider once; a nil answer comes with the cause it cannot be used.
func rdAsk(env core.Env, rows map[string][]core.PolicyRow, system, digest string, base map[string][]string) (*rdAnswer, string) {
	result, spend, cause := pjRun(env, rows, "decider", system, []byte(digest), "", rdLimit)
	if cause != "" {
		return nil, cause
	}
	var a rdAnswer
	i, j := strings.Index(result, "{"), strings.LastIndex(result, "}")
	if i < 0 || j < i || json.Unmarshal([]byte(result[i:j+1]), &a) != nil {
		return nil, "the answer is not a JSON object: " + result + spend
	}
	if why := rdInvalid(a.Panel, base); why != "" {
		return nil, why + spend
	}
	return &a, ""
}

// rdInvalid is why a non-empty panel breaks a rule the header names, "" when none.
func rdInvalid(panel []core.DecisionEntry, base map[string][]string) string {
	if len(panel) == 0 {
		return ""
	}
	if len(panel) != 1 || !slices.Equal(panel[0].Slots, []string{"primary"}) {
		return "the panel is not primary alone"
	}
	return dgpvPairInvalid("slot primary", panel[0].Pair, core.BundleRole, base)
}

// rdFallback is primary on panel-reviewer's first base pair.
func rdFallback(base map[string][]string, cause string) []core.DecisionEntry {
	return []core.DecisionEntry{{Slots: []string{"primary"}, Pair: base[core.BundleRole][0], Reason: cause}}
}

// rdPrint prints each slot's key and pair.
func rdPrint(round int, panel []core.DecisionEntry, cause string, stdout, stderr io.Writer) int {
	if cause != "" {
		fmt.Fprintln(stderr, "review-decide: no usable decision, falling back — "+cause)
	}
	for _, p := range panel {
		key := fmt.Sprintf("panel-%d-%s", round, p.Slots[0])
		fmt.Fprintf(stdout, "%s %s\n", key, p.Pair)
	}
	return 0
}
