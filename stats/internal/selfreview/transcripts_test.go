package selfreview

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/records"
)

// agentTranscript writes agent id's transcript under root the way Claude Code
// lays it out, <project>/<session>/subagents/agent-<id>.jsonl, and returns
// its path.
func agentTranscript(t *testing.T, root, session, id string) string {
	t.Helper()
	p := filepath.Join(root, "-proj", session, "subagents", "agent-"+id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func costed(usd float64) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"cost_usd": %g, "tokens": {"main": {}, "sidechain": {"output": 1}}}`, usd))
}

func intp(n int) *int { return &n }

// dispatchLine returns the bundle line listing key, "" when none does.
func dispatchLine(bundle, key string) string {
	for l := range strings.Lines(bundle) {
		if strings.HasPrefix(l, "- "+key+" ") {
			return strings.TrimSpace(l)
		}
	}
	return ""
}

// TestBundleListsDispatchTranscriptsWorthOpening pins the "dispatch
// transcripts to open" source: a failed dispatch, a retry, a fix round, a
// reviewer that raised findings and a cost outlier are listed with their
// transcript path or a note that it is not on disk; a cheap passing
// dispatch is not.
func TestBundleListsDispatchTranscriptsWorthOpening(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cheap := agentTranscript(t, root, "s1", "a-cheap")
	retry1 := agentTranscript(t, root, "s1", "a-op1")
	retry2 := agentTranscript(t, root, "s1", "a-op2")
	stopped := agentTranscript(t, root, "s1", "a-st")
	costly := agentTranscript(t, root, "s1", "a-costly")
	fix := agentTranscript(t, root, "s1", "a-fix")
	rev := agentTranscript(t, root, "s1", "a-rev")
	quiet := agentTranscript(t, root, "s1", "a-quiet")

	run := records.Run{Change: "demo", Dispatches: []records.Dispatch{
		{Seq: 1, Key: "impl-1", Role: "implementer", AgentID: "a-cheap", SessionID: "s1", Outcome: "completed", Metrics: costed(1)},
		{Seq: 2, Key: "impl-2", Role: "implementer", AgentID: "a-gone", SessionID: "s1", Outcome: "failed", Metrics: costed(1)},
		{Seq: 3, Key: "impl-3", Role: "implementer", AgentID: "a-costly", SessionID: "s1", Outcome: "completed", Metrics: costed(9)},
		{Seq: 4, Key: "impl-4", Role: "implementer", AgentID: "a-x", Outcome: "completed", Metrics: costed(1)},
		{Seq: 5, Key: "operator-3", Role: "operator-asked", Request: intp(3), AgentID: "a-op1", SessionID: "s1", Outcome: "completed", Metrics: costed(1)},
		{Seq: 6, Key: "operator-3", Role: "operator-asked", Request: intp(3), AgentID: "a-op2", SessionID: "s1", Outcome: "completed", Metrics: costed(1)},
		{Seq: 7, Key: "panel-fix-1", Role: "fixer", AgentID: "a-fix", SessionID: "s1", Outcome: "completed", Metrics: costed(1)},
		{Seq: 10, Key: "impl-5-stopped-2", Role: "implementer", AgentID: "a-st", SessionID: "s1", Outcome: "completed", Metrics: costed(1)},
		{Seq: 11, Key: "impl-5", Role: "implementer", AgentID: "a-st2", Outcome: "completed", Metrics: costed(1)},
		{Seq: 12, Key: "fix-review-1", Role: "panel-reviewer", AgentID: "a-fr", Outcome: "completed", Metrics: costed(1)},
		{Seq: 13, Key: "fix-2", Role: "fixer", AgentID: "a-fx", Outcome: "completed", Metrics: costed(1)},
		{Seq: 8, Key: "review-primary-1", Role: "reviewer", AgentID: "a-rev", SessionID: "s1", Outcome: "completed", Metrics: costed(1)},
		{Seq: 9, Key: "review-security-1", Role: "reviewer", AgentID: "a-quiet", SessionID: "s1", Outcome: "completed", Metrics: costed(1)},
	}, Findings: []records.Finding{{Ref: "F1", DispatchSeq: intp(8), Severity: "important", Note: "n"}}}

	bundle, err := Bundle("demo", run, "", false, false, "", root, nil, nil, &fakeGit{})
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}
	if !strings.Contains(bundle, "## dispatch transcripts to open\n") {
		t.Fatalf("bundle has no dispatch transcripts section:\n%s", bundle)
	}
	for key, want := range map[string][]string{
		"impl-2":           {"role implementer", "outcome failed", "$1.00", "transcript not on disk (agent a-gone)"},
		"impl-3":           {"cost outlier", "$9.00", costly},
		"impl-5-stopped-2": {"retry", stopped},
		"impl-5":           {"retry", "transcript not on disk (agent a-st2)"},
		"fix-2":            {"fix round"},
		"panel-fix-1":      {"fix round", fix},
		"review-primary-1": {"raised 1 finding", rev},
	} {
		line := dispatchLine(bundle, key)
		if line == "" {
			t.Errorf("%s not listed:\n%s", key, bundle)
			continue
		}
		for _, w := range want {
			if !strings.Contains(line, w) {
				t.Errorf("%s line %q lacks %q", key, line, w)
			}
		}
	}
	for _, p := range []string{retry1, retry2} {
		if !strings.Contains(bundle, p) {
			t.Errorf("same-key retry transcript %s not listed:\n%s", p, bundle)
		}
	}
	for _, key := range []string{"impl-1", "impl-4", "review-security-1", "fix-review-1"} {
		if line := dispatchLine(bundle, key); line != "" {
			t.Errorf("cheap passing dispatch %s listed: %q", key, line)
		}
	}
	for _, p := range []string{cheap, quiet} {
		if strings.Contains(bundle, p) {
			t.Errorf("bundle names an unlisted transcript %s", p)
		}
	}
	// Worst first: the failed dispatch leads the retries.
	if strings.Index(bundle, "- impl-2 ") > strings.Index(bundle, "- operator-3 ") {
		t.Errorf("failed dispatch not ordered first:\n%s", bundle)
	}
}

// TestBundleCapsDispatchTranscripts pins the cap: at most 25 rows, and the
// section says how many were cut.
func TestBundleCapsDispatchTranscripts(t *testing.T) {
	t.Parallel()
	run := records.Run{Change: "demo"}
	for i := range 30 {
		run.Dispatches = append(run.Dispatches, records.Dispatch{
			Seq: i + 1, Key: fmt.Sprintf("impl-%d", i+1), Role: "implementer", AgentID: fmt.Sprintf("a%d", i), Outcome: "aborted", Metrics: costed(1),
		})
	}
	bundle, err := Bundle("demo", run, "", false, false, "", t.TempDir(), nil, nil, &fakeGit{})
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}
	listed := 0
	for l := range strings.Lines(bundle) {
		if strings.HasPrefix(l, "- impl-") {
			listed++
		}
	}
	if listed != 25 {
		t.Errorf("listed %d dispatches, want 25", listed)
	}
	if !strings.Contains(bundle, "5 more dispatches worth opening cut") {
		t.Errorf("bundle does not state the cut:\n%s", bundle)
	}
}

// TestBundleSkipsDispatchTranscriptsWhenNoneWorthOpening: a run of cheap
// passing dispatches reports the source skipped.
func TestBundleSkipsDispatchTranscriptsWhenNoneWorthOpening(t *testing.T) {
	t.Parallel()
	run := records.Run{Change: "demo", Dispatches: []records.Dispatch{
		{Seq: 1, Key: "impl-1", Role: "implementer", AgentID: "a", Outcome: "completed", Metrics: costed(1)},
	}}
	bundle, err := Bundle("demo", run, "", false, false, "", t.TempDir(), nil, nil, &fakeGit{})
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}
	if !strings.Contains(bundle, "skipped: dispatch transcripts to open (absent)") {
		t.Errorf("empty source not reported skipped:\n%s", bundle)
	}
}

// TestBundleDoesNotCallOrdinaryRequestRowsRetries: a request of three
// implementer tasks and four panel reviewers, all distinct keys, lists
// nothing as a retry.
func TestBundleDoesNotCallOrdinaryRequestRowsRetries(t *testing.T) {
	t.Parallel()
	run := records.Run{Change: "demo"}
	for i, role := range []string{"implementer", "implementer", "implementer", "panel-reviewer", "panel-reviewer", "panel-reviewer", "panel-reviewer"} {
		run.Dispatches = append(run.Dispatches, records.Dispatch{
			Seq: i + 1, Key: fmt.Sprintf("%s-%d", role, i), Role: role, Request: intp(4), AgentID: "a", Outcome: "completed", Metrics: costed(1),
		})
	}
	bundle, err := Bundle("demo", run, "", false, false, "", t.TempDir(), nil, nil, &fakeGit{})
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}
	if strings.Contains(bundle, "retry") || !strings.Contains(bundle, "skipped: dispatch transcripts to open (absent)") {
		t.Errorf("ordinary request rows listed:\n%s", bundle)
	}
}

// TestBundleRetryIsPerRequest: a key reused by two requests is not a retry;
// a key restarted inside one request is.
func TestBundleRetryIsPerRequest(t *testing.T) {
	t.Parallel()
	run := records.Run{Change: "demo", Dispatches: []records.Dispatch{
		{Seq: 1, Key: "panel-1-primary", Role: "panel-reviewer", Request: intp(1), AgentID: "a", Outcome: "completed", Metrics: costed(1)},
		{Seq: 2, Key: "panel-1-primary", Role: "panel-reviewer", Request: intp(2), AgentID: "a", Outcome: "completed", Metrics: costed(1)},
		{Seq: 3, Key: "operator-5-stopped-3", Role: "operator-asked", Request: intp(5), AgentID: "a", Outcome: "completed", Metrics: costed(1)},
		{Seq: 4, Key: "operator-5", Role: "operator-asked", Request: intp(5), AgentID: "a", Outcome: "completed", Metrics: costed(1)},
	}}
	bundle, err := Bundle("demo", run, "", false, false, "", t.TempDir(), nil, nil, &fakeGit{})
	if err != nil {
		t.Fatalf("Bundle: %v", err)
	}
	if strings.Contains(bundle, "- panel-1-primary · ") {
		t.Errorf("a key shared by two requests listed as a retry:\n%s", bundle)
	}
	if !strings.Contains(bundle, "- operator-5 · ") {
		t.Errorf("a key restarted within one request not listed:\n%s", bundle)
	}
}

// TestTranscriptsToOpenOutcomesAndNotes pins every unhealthy outcome and
// every transcript note: no agent id, inline with and without a session,
// a session-less row found under any session, an empty root, and a cost
// line with tokens but no price.
func TestTranscriptsToOpenOutcomesAndNotes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	anySess := agentTranscript(t, root, "s9", "a-any")
	sess := filepath.Join(root, "-proj", "s7.jsonl")
	if err := os.WriteFile(sess, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tokensOnly := json.RawMessage(`{"tokens": {"main": {}, "sidechain": {"output": 1}}}`)
	run := records.Run{Change: "demo", Dispatches: []records.Dispatch{
		{Seq: 1, Key: "k-none", Role: "r", Outcome: "", AgentID: "a-any"},
		{Seq: 2, Key: "k-stopped", Role: "r", Outcome: "stopped", AgentID: "", Metrics: tokensOnly},
		{Seq: 3, Key: "k-blocked", Role: "r", Outcome: "blocked", AgentID: "inline", SessionID: "s7"},
		{Seq: 4, Key: "k-cancelled", Role: "r", Outcome: "cancelled", AgentID: "inline"},
	}}
	out, ok := renderTranscriptsToOpen(run, root)
	if !ok {
		t.Fatal("nothing listed")
	}
	for key, want := range map[string][]string{
		"k-none":      {"outcome none", "no outcome", "transcript " + anySess},
		"k-stopped":   {"ended stopped", "no transcript (no agent id recorded)", "cost unknown"},
		"k-blocked":   {"ended blocked", "transcript " + sess},
		"k-cancelled": {"ended cancelled", "inline row with no session id"},
	} {
		line := dispatchLine(out, key)
		for _, w := range want {
			if !strings.Contains(line, w) {
				t.Errorf("%s line %q lacks %q", key, line, w)
			}
		}
	}
	if strings.Contains(out, "cost  ·") {
		t.Errorf("empty cost cell:\n%s", out)
	}
	bare, _ := renderTranscriptsToOpen(run, "")
	if !strings.Contains(dispatchLine(bare, "k-none"), "transcript root unknown") {
		t.Errorf("empty root not stated:\n%s", bare)
	}
}

// TestTranscriptsToOpenCostOutlierRule pins the outlier rule: over 2x the
// role's median positive cost, at most five, costliest first; a cost
// between 1x and 2x the median, and zero-cost rows, never list.
func TestTranscriptsToOpenCostOutlierRule(t *testing.T) {
	t.Parallel()
	run := records.Run{Change: "demo"}
	add := func(key string, usd float64) {
		run.Dispatches = append(run.Dispatches, records.Dispatch{
			Seq: len(run.Dispatches) + 1, Key: key, Role: "implementer", AgentID: "a", Outcome: "completed", Metrics: costed(usd),
		})
	}
	for i := range 10 {
		add(fmt.Sprintf("base-%d", i), 1)
	}
	for i := range 4 {
		add(fmt.Sprintf("zero-%d", i), 0)
	}
	add("mid", 1.9)
	for i := range 7 {
		add(fmt.Sprintf("big-%d", i), float64(10+i))
	}
	out, _ := renderTranscriptsToOpen(run, "")
	for i := range 7 {
		listed := dispatchLine(out, fmt.Sprintf("big-%d", i)) != ""
		if want := i >= 2; listed != want {
			t.Errorf("big-%d listed = %v, want %v (top five only):\n%s", i, listed, want, out)
		}
	}
	for _, key := range []string{"mid", "zero-0", "base-0"} {
		if dispatchLine(out, key) != "" {
			t.Errorf("%s listed:\n%s", key, out)
		}
	}

	zeros := records.Run{Change: "demo", Dispatches: []records.Dispatch{
		{Seq: 1, Key: "z1", Role: "r", AgentID: "a", Outcome: "completed", Metrics: costed(0)},
		{Seq: 2, Key: "z2", Role: "r", AgentID: "a", Outcome: "completed", Metrics: costed(0)},
		{Seq: 3, Key: "p", Role: "r", AgentID: "a", Outcome: "completed", Metrics: costed(0.1)},
	}}
	if out, ok := renderTranscriptsToOpen(zeros, ""); ok {
		t.Errorf("zero costs made a positive cost an outlier:\n%s", out)
	}
}

// TestTranscriptsToOpenCapKeepsWorst: past the cap the least bad rows are
// cut, never a failed one.
func TestTranscriptsToOpenCapKeepsWorst(t *testing.T) {
	t.Parallel()
	run := records.Run{Change: "demo"}
	for i := range 20 {
		run.Dispatches = append(run.Dispatches, records.Dispatch{Seq: i + 1, Key: fmt.Sprintf("fail-%d", i), Role: "implementer", AgentID: "a", Outcome: "failed"})
	}
	for i := range 10 {
		run.Dispatches = append(run.Dispatches, records.Dispatch{Seq: 100 + i, Key: fmt.Sprintf("fix-%d", i), Role: "fixer", AgentID: "a", Outcome: "completed"})
	}
	out, _ := renderTranscriptsToOpen(run, "")
	for i := range 20 {
		if dispatchLine(out, fmt.Sprintf("fail-%d", i)) == "" {
			t.Errorf("failed row fail-%d cut:\n%s", i, out)
		}
	}
	for i := range 10 {
		if listed := dispatchLine(out, fmt.Sprintf("fix-%d", i)) != ""; listed != (i < 5) {
			t.Errorf("fix-%d listed = %v, want %v", i, listed, i < 5)
		}
	}
	if !strings.Contains(out, "5 more dispatches worth opening cut") {
		t.Errorf("cut not stated:\n%s", out)
	}
}

// TestTranscriptsToOpenGapCases pins the session-set fallback lookup, the
// inline missing-session note, and the median taken over positive costs
// only (four $0 rows would drag it to $0.50 and list a $1.50 row).
func TestTranscriptsToOpenGapCases(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	elsewhere := agentTranscript(t, root, "s2", "a-moved")
	run := records.Run{Change: "demo", Dispatches: []records.Dispatch{
		{Seq: 1, Key: "k-moved", Role: "x", Outcome: "failed", AgentID: "a-moved", SessionID: "s1"},
		{Seq: 2, Key: "k-inline", Role: "x", Outcome: "failed", AgentID: "inline", SessionID: "s-gone"},
	}}
	for i := range 4 {
		run.Dispatches = append(run.Dispatches, records.Dispatch{Seq: 10 + i, Key: fmt.Sprintf("zero-%d", i), Role: "r", AgentID: "a", Outcome: "completed", Metrics: costed(0)})
	}
	for i := range 3 {
		run.Dispatches = append(run.Dispatches, records.Dispatch{Seq: 20 + i, Key: fmt.Sprintf("one-%d", i), Role: "r", AgentID: "a", Outcome: "completed", Metrics: costed(1)})
	}
	run.Dispatches = append(run.Dispatches, records.Dispatch{Seq: 30, Key: "one-half", Role: "r", AgentID: "a", Outcome: "completed", Metrics: costed(1.5)})
	out, _ := renderTranscriptsToOpen(run, root)
	if !strings.Contains(dispatchLine(out, "k-moved"), "transcript "+elsewhere) {
		t.Errorf("session-set row not found under another session:\n%s", out)
	}
	if !strings.Contains(dispatchLine(out, "k-inline"), "transcript not on disk (inline, session s-gone)") {
		t.Errorf("inline missing-session note absent:\n%s", out)
	}
	if line := dispatchLine(out, "one-half"); line != "" {
		t.Errorf("zero costs moved the median: %q", line)
	}
}
