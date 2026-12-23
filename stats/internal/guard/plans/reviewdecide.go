package plans

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard review-decide <session-worktree> <round> <request-brief> <diff>
//
// — decide whether one /flow-interactive request is reviewed, by `primary` alone, with one
// headless, tool-less model call on the decider role's first base pair, the same call plan-check
// makes for /flow. Its system prompt is the embedded rdPrompt; its stdin is the request brief and
// the diff, cut at the digest cap. It names no pair: the dispatch takes pair-judge's.
//
// The answer is `{"review":<bool>,"reason":…}`, held to rdSchema by the CLI. No review is a skip:
// stdout is `review-decide: skip — <reason>`. The decider is asked once, and an unusable answer or
// a failed call is reviewed, stderr naming the cause.
//
// Size rule, read from the diff before the call: a trivial diff (one file, at most rdTrivialLines
// changed lines) is skipped without asking. A deletion, rename, binary, mode-only or omitted file,
// or a risky path (rdRiskyPath), is never trivial.
//
// A reviewed request prints `panel-<round>-primary`.
//
// Exit 0 decided or skipped. Exit 2: usage (reason usage), an unreadable brief or diff
// (input-unreadable), or no policy to read the decider's pair from (policy-unreadable).
//
// Go, in flow-guard (stats/internal/guard/plans/reviewdecide.go).
func init() { core.Registry["review-decide"] = reviewDecide }

//go:embed review_decide_prompt.md
var rdPrompt string

// rdSchema is the answer's JSON schema.
const rdSchema = `{"type":"object","additionalProperties":false,"required":["review","reason"],"properties":{` +
	`"review":{"type":"boolean"},"reason":{"type":"string"}}}`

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
	Review *bool  `json:"review"`
	Reason string `json:"reason"`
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
	files, lines, large := rdSize(string(in[1]))
	if !large && files == 1 && lines <= rdTrivialLines {
		fmt.Fprintf(stdout, "review-decide: skip — trivial diff (%d changed lines in one file)\n", lines)
		return 0
	}
	env.Dir = wt
	a, cause := rdAsk(env, rows, pjCap([]byte("## The request\n\n"+string(in[0])+"\n\n## Diff\n\n"+string(in[1]))))
	switch {
	case cause != "":
		fmt.Fprintln(stderr, "review-decide: no usable decision, reviewing — "+cause)
	case !*a.Review:
		fmt.Fprintf(stdout, "review-decide: skip — %s\n", strings.TrimSpace(a.Reason))
		return 0
	}
	fmt.Fprintf(stdout, "panel-%d-primary\n", round)
	return 0
}

// rdAsk runs the decider once; a non-empty cause is why its answer cannot be used.
func rdAsk(env core.Env, rows map[string][]core.PolicyRow, digest []byte) (a rdAnswer, cause string) {
	result, spend, cause := pjRun(env, rows, "decider", rdPrompt, digest, "", rdSchema, rdLimit)
	if cause != "" {
		return a, cause
	}
	if err := json.Unmarshal([]byte(result), &a); err != nil {
		return a, "the answer does not match the schema: " + err.Error() + spend
	}
	if a.Review == nil {
		return a, "the answer lacks review" + spend
	}
	return a, ""
}
