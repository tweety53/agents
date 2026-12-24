package records

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// This file renders the run record to Markdown from the store's rows: the SDD
// ledger and review panel record are generated, never hand-written.
// RenderPanel owns the marker contract: one `findings-total:` line, an unbroken
// `finding-status:` span, and a separate `reproducers-total:` block.

// flattenLines makes operator-authored text safe to place in a rendered
// record: an embedded newline both breaks the Markdown table and can carry
// the second half of a note to the start of a line, so line breaks become
// spaces. The store keeps the text verbatim; the rendering is derived.
func flattenLines(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return strings.ReplaceAll(s, "\n", " ")
}

// tableCell is flattenLines plus the one escape a GFM table needs: an
// unescaped pipe in a cell shifts every column after it. Neither guard
// parses the table, so this is for the reader rather than for them.
func tableCell(s string) string {
	if s == "" {
		return " "
	}
	return strings.ReplaceAll(flattenLines(s), "|", `\|`)
}

// RenderPanel renders the review panel record the self-review bundle carries.
// Each findings row begins `| F<n> |`; `findings-total:` appears exactly once; the
// `finding-status:` markers are consecutive, then a blank line, then one reproducer
// line per finding (`none — <reason>` when unrecorded). The optional pass log follows,
// never inside the marker span. Findings keep the store's order.
func RenderPanel(r Run) string {
	var b strings.Builder

	fmt.Fprintf(&b, "# Review panel — %s\n\n", flattenLines(r.Change))
	b.WriteString("Rendered from the store. Do not edit: the findings are rows, and the next render overwrites this file.\n\n")

	b.WriteString("| ID | Round | Slot | Severity | Location | Note |\n")
	b.WriteString("|---|---|---|---|---|---|\n")
	for _, f := range r.Findings {
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s |\n",
			tableCell(f.Ref), strconv.Itoa(f.Round), tableCell(f.Slot), tableCell(f.Severity),
			tableCell(f.Location), tableCell(f.Note))
	}
	b.WriteString("\n")

	fmt.Fprintf(&b, "findings-total: %d\n", len(r.Findings))
	for _, f := range r.Findings {
		fmt.Fprintf(&b, "finding-status: %s %s\n", flattenLines(f.Ref), flattenLines(f.Status))
	}
	b.WriteString("\n")

	fmt.Fprintf(&b, "reproducers-total: %d\n", len(r.Findings))
	for _, f := range r.Findings {
		repro := flattenLines(f.Reproducer)
		if strings.TrimSpace(repro) == "" {
			repro = "none — no reproducer was recorded for this finding"
		}
		fmt.Fprintf(&b, "finding-reproducer: %s %s\n", flattenLines(f.Ref), repro)
	}

	// The pass log follows the reproducer block so the marker span stays unbroken:
	// per round, ascending, its panel dispatch keys (so a round with no note still
	// renders), its notes verbatim, and a verdict derived from its Critical and
	// Important finding rows, any status, never from the notes. No pass rows, no section.
	rounds := passLogRounds(r)
	if len(rounds) > 0 {
		b.WriteString("\n## Pass log\n")
		for _, round := range rounds {
			fmt.Fprintf(&b, "\n### Round %d\n\n", round)
			var keys []string
			for _, d := range r.Dispatches {
				if n, ok := PanelDispatchRound(d); ok && n == round {
					keys = append(keys, flattenLines(d.Key))
				}
			}
			if len(keys) > 0 {
				fmt.Fprintf(&b, "- dispatched: %s\n", strings.Join(keys, ", "))
			}
			for _, p := range r.Passes {
				if p.Round == round {
					fmt.Fprintf(&b, "- %s\n", flattenLines(p.Note))
				}
			}
			critical, important := 0, 0
			for _, f := range r.Findings {
				if f.Round != round {
					continue
				}
				switch strings.ToLower(f.Severity) {
				case "critical":
					critical++
				case "important":
					important++
				}
			}
			if critical == 0 && important == 0 {
				b.WriteString("- verdict: clean\n")
			} else {
				fmt.Fprintf(&b, "- verdict: fix (%d Critical, %d Important)\n", critical, important)
			}
		}
	}

	return b.String()
}

// passLogRounds lists, ascending, the rounds of the pass rows and of panel
// dispatches, so a round with no pass row still shows; nil when the change has
// no pass row.
func passLogRounds(r Run) []int {
	if len(r.Passes) == 0 {
		return nil
	}
	seen := map[int]bool{}
	var nums []int
	add := func(n int) {
		if !seen[n] {
			seen[n] = true
			nums = append(nums, n)
		}
	}
	for _, p := range r.Passes {
		add(p.Round)
	}
	for _, d := range r.Dispatches {
		if n, ok := PanelDispatchRound(d); ok {
			add(n)
		}
	}
	sort.Ints(nums)
	return nums
}

// PanelDispatchRound is the round a panel reviewer's dispatch ran in; any
// other row -- a panel-fix fixer included -- has none.
func PanelDispatchRound(d Dispatch) (int, bool) {
	if d.Kind != "panel" || d.Round == nil {
		return 0, false
	}
	return *d.Round, true
}

// dispatchMetrics is what the ledger reads from a dispatch's metrics bag. It is
// declared here, not shared with internal/harvest, because this package imports no
// other layer: a key the harvester renames stops rendering, with no compile error.
// The pointers tell an absent key (unmeasured, unstamped, unshared) from a zero value.
type dispatchMetrics struct {
	Tokens       *tokenTotals      `json:"tokens"`
	Unattributed *unattributed     `json:"unattributed"`
	Apportioned  *apportionedDelta `json:"apportioned"`
}

// apportionedDelta is the bag's "apportioned" object: how many record-shares were
// split across concurrent candidate dispatches. A count of records is additive
// across a dispatch's batches.
type apportionedDelta struct {
	Records int64 `json:"records"`
}

// unattributed is the bag's "unattributed" object: why a dispatch's cost could not
// be attributed. Candidates is meaningful only for reasonSessionAmbiguous.
type unattributed struct {
	Reason     string `json:"reason"`
	Candidates int    `json:"candidates"`
}

// The two reason strings a producer writes, mirrored from
// internal/harvest/watcher.go's unexported constants of the same name.
// tokenLine keys its wording off these exact strings, never off
// Candidates > 0.
const (
	reasonSessionNeverBound = "session never bound"
	reasonSessionAmbiguous  = "matched more than one session"
)

// reasonNotMeasured is what tokenLine renders and CostReason answers for a bag with
// no tokens figure. No producer stamps it; an unknown stamp renders verbatim.
const reasonNotMeasured = "not measured"

// tokenTotals is the bag's "tokens" object: the harvester's two buckets.
type tokenTotals struct {
	Main      tokenBucket `json:"main"`
	Sidechain tokenBucket `json:"sidechain"`
}

type tokenBucket struct {
	Input         int64 `json:"input"`
	Output        int64 `json:"output"`
	CacheCreation int64 `json:"cache_creation"`
	CacheRead     int64 `json:"cache_read"`
}

// tokenLine renders a dispatch's token figures (main plus sidechain), or why there
// are none. Unmeasured is never zero: it is the absence of the `tokens` key, not of
// bytes (a row with no metrics stores `{}`). A present `tokens` renders, zeros included,
// outranking any "unattributed" stamp; "apportioned" records are named beside it.
// Without tokens the wording follows the stamped reason, an unknown one verbatim.
func tokenLine(raw json.RawMessage) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return reasonNotMeasured
	}
	var m dispatchMetrics
	if err := json.Unmarshal(raw, &m); err != nil {
		return "not measured (metrics bag unreadable)"
	}
	if m.Tokens != nil {
		t := *m.Tokens
		sum := func(a, b int64) int64 { return a + b }
		output := strconv.FormatInt(sum(t.Main.Output, t.Sidechain.Output), 10)
		line := fmt.Sprintf("input %d, output %s, cache read %d, cache creation %d",
			sum(t.Main.Input, t.Sidechain.Input),
			output,
			sum(t.Main.CacheRead, t.Sidechain.CacheRead),
			sum(t.Main.CacheCreation, t.Sidechain.CacheCreation))
		if m.Apportioned != nil && m.Apportioned.Records > 0 {
			line += fmt.Sprintf(" — %d records apportioned across concurrent dispatches", m.Apportioned.Records)
		}
		return line
	}
	switch reason := CostReason(Dispatch{Metrics: raw}); reason {
	case reasonNotMeasured:
		return reasonNotMeasured
	case reasonSessionNeverBound:
		return "cost unattributed — session never bound"
	case reasonSessionAmbiguous:
		return fmt.Sprintf("cost unattributed — the session token matched %d sessions", m.Unattributed.Candidates)
	default:
		return "cost unattributed — " + flattenLines(reason)
	}
}

// orElse is what an unrecorded optional field renders as. A dispatch that
// ran against no task, or produced no commit, is ordinary rather than
// broken, and the ledger says so in words instead of leaving a cell the
// reader has to interpret.
func orElse(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return flattenLines(s)
}

// taskOf is the task a dispatch ran against: its TaskID, else the task ids an
// old task or recommit row holds in Part, else its request.
func taskOf(d Dispatch) string {
	if strings.TrimSpace(d.TaskID) != "" {
		return d.TaskID
	}
	if (d.Kind == "task" || d.Kind == "recommit") && d.Part != "" {
		return d.Part
	}
	if d.Request != nil {
		return fmt.Sprintf("request %d", *d.Request)
	}
	return ""
}

// RenderLedger renders one section per dispatch as the SDD ledger. The model is
// printed verbatim, so `unknown (agent-defined)` is never replaced by a plausible slug.
// Dispatches are not re-sorted: a store returning them out of order must show.
func RenderLedger(r Run) string {
	var b strings.Builder

	fmt.Fprintf(&b, "# SDD ledger — %s\n\n", flattenLines(r.Change))
	b.WriteString("Rendered from the store. Do not edit: every dispatch is a row, and the next render overwrites this file.\n\n")

	if len(r.Dispatches) == 0 {
		b.WriteString("No dispatches were recorded for this change.\n")
		return b.String()
	}

	for _, d := range r.Dispatches {
		fmt.Fprintf(&b, "## Dispatch %d — %s\n\n", d.Seq, orElse(d.Role, "role not recorded"))
		fmt.Fprintf(&b, "- Task: %s\n", orElse(taskOf(d), "no task"))
		fmt.Fprintf(&b, "- Role: %s\n", orElse(d.Role, "not recorded"))
		if strings.TrimSpace(d.Slot) != "" {
			fmt.Fprintf(&b, "- Slot: %s\n", flattenLines(d.Slot))
		}
		if strings.TrimSpace(d.Key) != "" {
			fmt.Fprintf(&b, "- Key: %s\n", flattenLines(d.Key))
		}
		// The label is what the dispatch asked for, shown with what served it when they
		// differ. An inline row (old rows only) ran in the parent's own transcript, so
		// its label is a hand-typed guess and the served model prints alone.
		var served struct {
			ModelVersion, Effort string
			CostUSD              *float64 `json:"cost_usd"`
		}
		_ = json.Unmarshal(d.Metrics, &served)
		model := labelServed(orElse(d.Model, "not recorded"), served.ModelVersion)
		if d.AgentID == "inline" && served.ModelVersion != "" {
			model = served.ModelVersion
		}
		fmt.Fprintf(&b, "- Model: %s effort=%s\n",
			model,
			labelServed(orElse(d.Effort, "default"), served.Effort))
		// The dispatch's own price is a breakdown: its stage's cost already
		// holds these tokens.
		if served.CostUSD != nil {
			fmt.Fprintf(&b, "- Cost: $%.2f (part of its stage's cost)\n", *served.CostUSD)
		}
		fmt.Fprintf(&b, "- Commit: %s\n", orElse(d.CommitSHA, "no commit"))
		fmt.Fprintf(&b, "- Outcome: %s\n", orElse(d.Outcome, "not recorded"))
		if d.Cause != "" {
			fmt.Fprintf(&b, "- Cause: %s\n", flattenLines(d.Cause))
		}
		started := "not recorded"
		if !d.StartedAt.IsZero() {
			started = d.StartedAt.UTC().Format(time.RFC3339)
		}
		fmt.Fprintf(&b, "- Started: %s\n", started)
		if d.EndedAt != nil && !d.StartedAt.IsZero() {
			span := d.EndedAt.Sub(d.StartedAt).Round(time.Second).String()
			if d.EndedAt.Before(d.StartedAt) {
				span = "ends before its start"
			}
			fmt.Fprintf(&b, "- Ended: %s (%s)\n", d.EndedAt.UTC().Format(time.RFC3339), span)
		}
		fmt.Fprintf(&b, "- Tokens: %s\n", tokenLine(d.Metrics))
		b.WriteString("\n")
	}

	return b.String()
}

// maxToolErrorsShown caps the failed calls one dispatch lists.
const maxToolErrorsShown = 5

// RenderToolErrors lists, per dispatch, the failed tool calls its metrics
// bag carries (internal/harvest's tool_error_events) and the call that fixed
// each, at most maxToolErrorsShown, in key order; false when no dispatch
// carries one. The harvester has already redacted and trimmed the text.
func RenderToolErrors(r Run) (string, bool) {
	type event struct{ Tool, Input, Error, Fix string }
	var b strings.Builder
	for _, d := range r.Dispatches {
		var m struct {
			Signals struct {
				Main, Sidechain struct {
					Events map[string]event `json:"tool_error_events"`
				}
			}
		}
		if json.Unmarshal(d.Metrics, &m) != nil {
			continue
		}
		events := map[string]event{}
		for k, e := range m.Signals.Main.Events {
			events[k] = e
		}
		for k, e := range m.Signals.Sidechain.Events {
			events[k] = e
		}
		if len(events) == 0 {
			continue
		}
		keys := make([]string, 0, len(events))
		for k := range events {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		fmt.Fprintf(&b, "## Dispatch %d — %s\n\n", d.Seq, orElse(d.Role, "role not recorded"))
		for _, k := range keys[:min(len(keys), maxToolErrorsShown)] {
			e := events[k]
			fmt.Fprintf(&b, "- Failed: %s `%s` — %s", flattenLines(e.Tool), flattenLines(e.Input), flattenLines(e.Error))
			if e.Fix != "" {
				fmt.Fprintf(&b, "; fixed by `%s`", flattenLines(e.Fix))
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	return b.String(), b.Len() > 0
}

// changeNameAllowed is the allowlist a change name must match: a leading
// alphanumeric, then letters, digits, '.', '_' and '-'.
var changeNameAllowed = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// RenderKind renders "ledger" or "panel", reporting whether there is a record. A
// ledger with no dispatch rows is missing, so it stays distinct from an empty one.
// A panel always renders: a clean one declares `findings-total: 0`, where no record
// would read as outstanding work.
func RenderKind(kind string, run Run) (string, bool) {
	switch kind {
	case "ledger":
		if len(run.Dispatches) == 0 {
			return "", false
		}
		return RenderLedger(run), true
	case "panel":
		return RenderPanel(run), true
	default:
		// Unreachable: callers pass only "ledger" or "panel".
		return "", false
	}
}

// ValidChangeName reports whether change is a plain change name — the
// allowlist every path a change name flows into must apply before it
// builds one.
func ValidChangeName(change string) bool {
	return changeNameAllowed.MatchString(change)
}

// labelServed is `<label> → <served>` when served is set and differs from
// label, else label.
func labelServed(label, served string) string {
	if served == "" || served == label {
		return label
	}
	return label + " → " + served
}
