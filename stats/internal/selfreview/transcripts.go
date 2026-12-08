package selfreview

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/tweety53/agents/stats/internal/harvest"
	"github.com/tweety53/agents/stats/internal/records"
)

// transcriptsLabel is the bundle source listing the dispatch transcripts a
// reviewer may open.
const transcriptsLabel = "dispatch transcripts to open"

// maxTranscriptRows caps the source; rows past it are cut worst-last and
// the cut is stated.
const maxTranscriptRows = 25

// maxCostOutliers is how many cost outliers, costliest first, the source
// lists at most.
const maxCostOutliers = 5

// stoppedSuffix is the suffix a superseded attempt's key carries
// (<key>-stopped-<seq>, records.Dispatch.Supersedes): its restart reuses
// <key>, so the two are one key run twice.
var stoppedSuffix = regexp.MustCompile(`-stopped-\d+$`)

// worth ranks why a dispatch is worth opening, worst first.
type worth int

const (
	worthFailed worth = iota
	worthRetry
	worthCostOutlier
	worthFix
	worthFindings
)

type flagged struct {
	d       records.Dispatch
	rank    worth
	reasons []string
	cost    *float64
}

// dispatchCost is the dispatch row's own metrics.cost_usd, nil when the
// harvester priced none.
func dispatchCost(d records.Dispatch) *float64 {
	var m struct {
		CostUSD *float64 `json:"cost_usd"`
	}
	_ = json.Unmarshal(d.Metrics, &m)
	return m.CostUSD
}

func median(xs []float64) float64 {
	s := slices.Clone(xs)
	slices.Sort(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// renderTranscriptsToOpen lists the run's dispatches worth opening, one line
// each: key, role, request, outcome, cost, why, and the absolute transcript
// path under root when the file exists (otherwise the line says so). A
// dispatch is worth opening when it
//   - ended failed, aborted, stopped, blocked or cancelled, or with no outcome;
//   - shares its key (a -stopped-<n> attempt included) and request with
//     another row: a retry (a key holds one row per request, so another
//     request's row never marks one; several rows of one role in one request are ordinary — tasks,
//     panel slots — so role alone never marks one);
//   - is a fix round: role fixer;
//   - is a dispatch findings name (Finding.DispatchSeq): a reviewer that
//     raised findings;
//   - costs more than twice its role's median positive cost in this change,
//     and is among the maxCostOutliers costliest such dispatches.
//
// Rows sort worst first (that list's order, then cost, then seq) and are
// capped at maxTranscriptRows, the cut stated. ok is false when none is
// worth opening.
func renderTranscriptsToOpen(run records.Run, root string) (string, bool) {
	keyRuns := map[string]int{}
	// runOf names the key a dispatch's attempts share: its key less any
	// -stopped-<n> suffix, within its request.
	runOf := func(d records.Dispatch) string {
		r := -1
		if d.Request != nil {
			r = *d.Request
		}
		return fmt.Sprintf("%s\x00%d", stoppedSuffix.ReplaceAllString(d.Key, ""), r)
	}
	costsByRole := map[string][]float64{}
	for _, d := range run.Dispatches {
		if d.Key != "" {
			keyRuns[runOf(d)]++
		}
		if c := dispatchCost(d); c != nil && *c > 0 {
			costsByRole[d.Role] = append(costsByRole[d.Role], *c)
		}
	}
	findings := map[int]int{}
	for _, f := range run.Findings {
		if f.DispatchSeq != nil {
			findings[*f.DispatchSeq]++
		}
	}

	var outliers []flagged
	var rows []flagged
	for _, d := range run.Dispatches {
		r := flagged{d: d, rank: worthFindings + 1, cost: dispatchCost(d)}
		mark := func(w worth, reason string) {
			r.rank = min(r.rank, w)
			r.reasons = append(r.reasons, reason)
		}
		switch d.Outcome {
		case "failed", "aborted", "stopped", "blocked", "cancelled":
			mark(worthFailed, "ended "+d.Outcome)
		case "":
			mark(worthFailed, "no outcome")
		}
		if d.Key != "" && keyRuns[runOf(d)] > 1 {
			mark(worthRetry, "retry (key ran more than once)")
		}
		if d.Role == "fixer" {
			mark(worthFix, "fix round")
		}
		if n := findings[d.Seq]; n > 0 {
			mark(worthFindings, fmt.Sprintf("raised %d finding%s", n, map[bool]string{true: "", false: "s"}[n == 1]))
		}
		if r.cost != nil && *r.cost > 0 && 2*median(costsByRole[d.Role]) > 0 && *r.cost > 2*median(costsByRole[d.Role]) {
			outliers = append(outliers, r)
			continue
		}
		if len(r.reasons) > 0 {
			rows = append(rows, r)
		}
	}
	slices.SortStableFunc(outliers, func(a, b flagged) int { return cmp.Compare(*b.cost, *a.cost) })
	for i, r := range outliers {
		if i < maxCostOutliers {
			r.rank = min(r.rank, worthCostOutlier)
			r.reasons = append(r.reasons, fmt.Sprintf("cost outlier (over 2x the %s median)", r.d.Role))
		}
		if len(r.reasons) > 0 {
			rows = append(rows, r)
		}
	}
	if len(rows) == 0 {
		return "", false
	}

	slices.SortStableFunc(rows, func(a, b flagged) int {
		if c := cmp.Compare(a.rank, b.rank); c != 0 {
			return c
		}
		ac, bc := 0.0, 0.0
		if a.cost != nil {
			ac = *a.cost
		}
		if b.cost != nil {
			bc = *b.cost
		}
		if c := cmp.Compare(bc, ac); c != 0 {
			return c
		}
		return cmp.Compare(a.d.Seq, b.d.Seq)
	})

	var b strings.Builder
	cut := max(0, len(rows)-maxTranscriptRows)
	for _, r := range rows[:len(rows)-cut] {
		b.WriteString(transcriptLine(r, root))
	}
	if cut > 0 {
		fmt.Fprintf(&b, "\n_(%d more dispatches worth opening cut; the list keeps the worst %d)_\n", cut, maxTranscriptRows)
	}
	return b.String(), true
}

func transcriptLine(r flagged, root string) string {
	d := r.d
	key := d.Key
	if key == "" {
		key = "seq-" + strconv.Itoa(d.Seq)
	}
	request := "—"
	if d.Request != nil {
		request = strconv.Itoa(*d.Request)
	}
	outcome := d.Outcome
	if outcome == "" {
		outcome = "none"
	}
	cost := "cost unknown"
	if reason := records.CostReason(d); reason != "" {
		cost = "cost " + reason
	}
	if r.cost != nil {
		cost = fmt.Sprintf("cost $%.2f", *r.cost)
	}
	return fmt.Sprintf("- %s · role %s · request %s · outcome %s · %s · %s · %s\n",
		key, d.Role, request, outcome, cost, strings.Join(r.reasons, ", "), transcriptOf(d, root))
}

// transcriptOf is the dispatch's transcript path under root, derived the way
// flowd's time-split harvest derives it: an inline row's work is its
// session's own transcript, any other row's its agent's
// subagents/agent-<id>.jsonl, looked for under its session first.
func transcriptOf(d records.Dispatch, root string) string {
	if root == "" {
		return "transcript root unknown"
	}
	var (
		path  string
		found bool
	)
	switch {
	case d.AgentID == "inline" && d.SessionID != "":
		path, found, _ = harvest.SessionTranscriptPath(root, d.SessionID)
		if !found {
			return "transcript not on disk (inline, session " + d.SessionID + ")"
		}
	case d.AgentID == "inline":
		return "no transcript (inline row with no session id recorded)"
	case d.AgentID == "":
		return "no transcript (no agent id recorded)"
	default:
		path, found, _ = harvest.AgentTranscriptPath(root, d.SessionID, d.AgentID)
		if !found && d.SessionID != "" {
			path, found, _ = harvest.AgentTranscriptPath(root, "", d.AgentID)
		}
	}
	if !found {
		return "transcript not on disk (agent " + d.AgentID + ")"
	}
	return "transcript " + path
}
