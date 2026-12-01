package plans

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// GapVerdict is the gap judge's answer for one confidence gap: Keep when it names a missing pipeline capability
// or process step that would help any change, and why.
type GapVerdict struct {
	Keep   *bool  `json:"keep"`
	Reason string `json:"reason"`
}

// gjLimit is the gap judge's deadline: `flow confidence record` waits on it, and a judge past it admits every gap.
const gjLimit = 60 * time.Second

// gjPrompt is the gap judge's system prompt. Its examples are gaps the operator declined and approved on the
// Confidence dashboard.
const gjPrompt = `You admit or drop the gaps of one confidence estimate before it reaches the operator's review list.

Admit a gap only when it names a missing pipeline capability or process step — a check, guard, helper, brief rule or
planning step the pipeline lacks — whose addition would help any change, not only this one. Drop every gap about one
particular thing: a frame, a measure row, a file, a plan line or a plan-check finding, a denied command, a probe or a
test this change still lacks, an open design or product question, a decision only the operator can make, an unchecked
fact of this change. Such a gap is fixed in the task or asked, never filed.

Dropped (declined by the operator):
- NS9o first card top and remaining measure rows over tolerance
- fingerprint row (devStackFresh) denied by the classifier; admin.spec not swept (admin frontend :3001 not running)
- Lowered by F1 — design.md:336 — Task 2 replaces only CycleDtos.kt:447's count; a third copy stays, unmentioned.
- NS1 draws a year only and no recorded decision says what month and day dateOfBirth takes; only the operator can settle it
- writeAccess gate in EvaluationChips has no test that fails without it
- Probe: a CARDIO cycle's machine saw the Support rows as its rotation; fallback keeps Skip a week refused

Admitted (approved by the operator):
- No check can say whether a remaining frame-versus-capture difference is an acceptable recorded departure or a defect;
  a designer-side sign-off of recorded departures would close it.
- The plan asserted facts about the real catalog without a step that measures it before planning; a planning-time probe
  of the real data would close it.
- measure reports glyph-edge rows it cannot separate from real departures: a font-rendering-aware classification would
  close it
- A capture spec is planned only after the first task that compares against it; planning it in or before that task
  would close it.

The input is a JSON array of the gaps. Answer with one JSON object and nothing else:
{"verdicts":[{"keep":true|false,"reason":"<one short line>"}, …]} — one verdict per gap, in the input's order.`

// JudgeGaps asks the pair-judge role's first base pair, through the call pair-judge and review-decide make, which of
// gaps name a missing pipeline capability. verdicts holds one entry per gap, in order; a judge that cannot answer
// — no policy, no pair, a failed or timed-out call, an unusable answer (a verdict without "keep" included) —
// returns nil verdicts and the cause, and the caller admits every gap. spend is the call's
// ` (judge <s>s[, $<cost>])` suffix, empty when no call ran.
func JudgeGaps(env core.Env, gaps []string) (verdicts []GapVerdict, spend, cause string) {
	rows, err := core.PolicyTable(env)
	if err != nil {
		return nil, "", err.Error()
	}
	in, _ := json.Marshal(gaps)
	result, spend, cause := pjRun(env, rows, "pair-judge", gjPrompt, in, "", gjLimit)
	if cause != "" {
		return nil, spend, cause
	}
	var a struct {
		Verdicts []GapVerdict `json:"verdicts"`
	}
	i, j := strings.Index(result, "{"), strings.LastIndex(result, "}")
	if i < 0 || j < i || json.Unmarshal([]byte(result[i:j+1]), &a) != nil {
		return nil, spend, "the answer is not a JSON object: " + result + spend
	}
	if len(a.Verdicts) != len(gaps) {
		return nil, spend, fmt.Sprintf("the answer holds %d verdicts for %d gaps%s", len(a.Verdicts), len(gaps), spend)
	}
	for i, v := range a.Verdicts {
		if v.Keep == nil {
			return nil, spend, fmt.Sprintf("verdict %d carries no keep%s", i+1, spend)
		}
	}
	return a.Verdicts, spend, ""
}
