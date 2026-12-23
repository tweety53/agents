package api

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

func rcTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func rcRun(t *testing.T, stage, metrics string) store.StageRun {
	t.Helper()
	return store.StageRun{Command: "/flow", Stage: stage, Attempt: 1, StartedAt: rcTime(t, "2026-11-18T10:00:00Z"), Metrics: json.RawMessage(metrics)}
}

func rcJSON(t *testing.T, got any, want string) {
	t.Helper()
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var g, w any
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("got  %s\nwant %s", b, want)
	}
}

func rcPlanRun(t *testing.T) store.StageRun {
	t.Helper()
	r := rcRun(t, "flow.plan", `{"cost_usd":4,"effort":"medium","models":{"claude-opus-5-5":{"tokens":{"main":{"output":1}}}},"dispatches":{"explorer":{"cost_usd":1.5}}}`)
	end := r.StartedAt.Add(10 * time.Minute)
	r.EndedAt = &end
	return r
}

func TestPlannerLineIsFlowPlansMainSessionShare(t *testing.T) {
	rcJSON(t, plannerLine([]store.StageRun{rcPlanRun(t)}, nil),
		`{"count":1,"models":"opus 5.5 · medium ×1","cost":2.5,"running":false}`)
}

func TestPlannerLineRunsWhileAPlanRunIsOpen(t *testing.T) {
	open := rcPlanRun(t)
	open.EndedAt = nil
	if got := plannerLine([]store.StageRun{rcPlanRun(t), open}, nil); got == nil || !got.Running {
		t.Errorf("planner = %+v, want running", got)
	}
}

func TestPlannerLineAbsent(t *testing.T) {
	other, stage := rcPlanRun(t), rcPlanRun(t)
	other.Command = "/flow-interactive"
	stage.Stage = "flow.implement"
	cases := map[string]*plannerCost{
		"another command":  plannerLine([]store.StageRun{other}, nil),
		"another stage":    plannerLine([]store.StageRun{stage}, nil),
		"recorded planner": plannerLine([]store.StageRun{rcPlanRun(t)}, []costStep{{role: "planner"}}),
	}
	for name, got := range cases {
		if got != nil {
			t.Errorf("%s: got %+v, want nil", name, got)
		}
	}
}

func rcCosts(pairs ...any) agentCosts {
	c := newAgentCosts()
	for i := 0; i < len(pairs); i += 2 {
		c.add(pairs[i].(string), pairs[i+1].(float64))
	}
	return c
}

func TestResidualLeavesUnheaderedRunsOutOfMain(t *testing.T) {
	// Run 1 measured $10 with agent a's $3 inside it; run 2 has no header and holds agent b's $100.
	runs := []store.StageRun{
		rcRun(t, "flow.review", `{"cost_usd":10,"dispatches":{"a":{"cost_usd":3}}}`),
		rcRun(t, "flow.review", `{"dispatches":{"b":{"cost_usd":100}}}`),
	}
	r := residualCosts(runs, nil, rcCosts("a", 3.0, "b", 100.0), nil)
	if r.main == nil || *r.main != 7 {
		t.Errorf("main = %v, want 7", r.main)
	}
}

func TestResidualCountsAMultiRunAgentOnce(t *testing.T) {
	runs := []store.StageRun{
		rcRun(t, "flow.review", `{"cost_usd":10,"dispatches":{"a":{"cost_usd":1}}}`),
		rcRun(t, "flow.review", `{"cost_usd":10,"dispatches":{"a":{"cost_usd":2}}}`),
	}
	r := residualCosts(runs, nil, rcCosts("a", 3.0), nil)
	rcJSON(t, r.unrecorded, `[{"role":"other","count":1,"cost":3,"models":"unknown ×1"}]`)
}

func TestResidualLabelsAnUnrecordedAgentByModelVersion(t *testing.T) {
	runs := []store.StageRun{rcRun(t, "flow.review", `{"cost_usd":1,"dispatches":{"a":{"cost_usd":1,"description":"runner-4 x","model":"haiku","modelVersion":"claude-haiku-5-5","agent_type":"flow-medium"}}}`)}
	r := residualCosts(runs, nil, rcCosts("a", 1.0), nil)
	if got := r.unrecorded[0].Models; got != "haiku 5.5 · medium ×1" {
		t.Errorf("models = %q", got)
	}
}

func TestResidualTakesAnExplorersEffortFromThePolicy(t *testing.T) {
	runs := []store.StageRun{rcRun(t, "flow.plan", `{"dispatches":{"a":{"cost_usd":1,"description":"Explore x","model":"claude-opus-5-5"}}}`)}
	for name, c := range map[string]struct {
		pairs []string
		want  string
	}{
		"one effort":     {[]string{"opus/Explore@low", "sonnet/Explore@high"}, "opus 5.5 · low ×1"},
		"two efforts":    {[]string{"opus/Explore@low", "opus/Explore@high"}, "opus 5.5 ×1"},
		"one unnamed":    {[]string{"opus/Explore@low", "opus/Explore"}, "opus 5.5 ×1"},
		"flow agent":     {[]string{"opus/flow-planner-high"}, "opus 5.5 · high ×1"},
		"no such family": {[]string{"sonnet/Explore@high"}, "opus 5.5 ×1"},
		"agy pairs too":  {[]string{"opus/Explore@low", "agy/flash_lite", "agy/flash", "agy/pro", "agy/inherit"}, "opus 5.5 · low ×1"},
	} {
		r := residualCosts(runs, nil, rcCosts("a", 1.0), map[string][]string{"explorer": c.pairs})
		if got := r.unrecorded[0].Models; got != c.want {
			t.Errorf("%s: models = %q, want %q", name, got, c.want)
		}
	}
}

func TestResidualSumsTheUnclaimedAgentsAsUnattributed(t *testing.T) {
	r := residualCosts(nil, []costStep{{agentID: "c"}}, rcCosts("a", 1.0, "b", 2.0, "c", 4.0), nil)
	if r.unattributed == nil || *r.unattributed != 3 {
		t.Errorf("unattributed = %v, want 3", r.unattributed)
	}
}

func TestResidualKeepsThePolicyEffortToExplorers(t *testing.T) {
	runs := []store.StageRun{rcRun(t, "flow.review", `{"dispatches":{"a":{"cost_usd":1,"description":"runner-4 x","model":"claude-opus-5-5"}}}`)}
	r := residualCosts(runs, nil, rcCosts("a", 1.0), map[string][]string{"runner": {"opus/Explore@low"}, "explorer": {"opus/Explore@low"}})
	rcJSON(t, r.unrecorded, `[{"role":"runner","count":1,"cost":1,"models":"opus 5.5 ×1"}]`)
}

func TestUnrecordedRole(t *testing.T) {
	cases := []struct{ desc, agentType, want string }{
		{"fix-visual-4 remaining frame copy and TF3", "", "fixer"},
		{"rebaseline-2 CC11 CC12", "", "fixer"},
		{"runner-4 re-run visual list after rebaseline", "", "runner"},
		{"live check re-run scenario 2 on fresh build", "", "live-check"},
		{"gated-status-sweep old findings F1-F48", "", "other"},
		{"Explore frontend screens", "", "explorer"},
		{"pipeline-fix-98 fix-r1 stale citations", "", "pipeline-fix"},
		{"pipeline-fix-98 review-r1", "", "pipeline-fix"},
		{"Frontend runner gap table", "Explore", "explorer"},
		{"panel-1-primary review r26", "", "panel-reviewer"},
		{"panel-1-failure-modes review r27", "", "panel-reviewer"},
		{"panel-2-primary rerun r26", "", "panel-rerun"},
		{"panel-2-mutation re-run r27", "", "panel-rerun"},
		{"operator-3 request 28", "", "operator-asked"},
		{"designer-2 draw empty state", "", "designer"},
		{"visual-verify-1 screenshots", "", "visual-verifier"},
		{"qa-1 checklist", "", "qa-tester"},
		{"self-review-kan-1-pass", "", "self-review-pass"},
	}
	for _, c := range cases {
		if got := unrecordedRole(c.desc, c.agentType); got != c.want {
			t.Errorf("unrecordedRole(%q, %q) = %q, want %q", c.desc, c.agentType, got, c.want)
		}
	}
}

func TestPanelBucketDispatches(t *testing.T) {
	runs := []store.StageRun{rcRun(t, "flow.review", `{"dispatches":{
		"b":{"description":"panel-1-test-sanity rerun","model":"sonnet","agent_type":"flow-low"},
		"a":{"description":"panel-0-primary review","model":"opus","agent_type":"flow-high"},
		"c":{"description":"panel-0-x review","model":"opus","agent_type":"flow-high"},
		"d":{"description":"fix-visual-4 something","model":"opus"},
		"e":{"description":"panel-2-Bad review","model":"opus"},
		"f":{"description":"panel-0-explore review","model":"opus"},
		"g":{"description":"panel-0-no-model review"}}}`)}
	rows := panelBucketDispatches(runs, []records.Dispatch{{ID: 1, AgentID: "c", Role: "reviewer", Key: "panel-0-x", Model: "opus"}})
	var got [][4]string
	for _, r := range rows {
		got = append(got, [4]string{r.Key, r.Role, r.Model, r.Effort})
		if r.ID >= 0 {
			t.Errorf("id %d is not negative", r.ID)
		}
	}
	want := [][4]string{
		{"panel-0-primary", "reviewer", "opus", "high"},
		{"panel-0-explore", "reviewer", "opus", ""},
		{"panel-1-test-sanity", "reviewer", "sonnet", "low"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rows = %v, want %v", got, want)
	}
	if !rows[2].StartedAt.After(rows[0].StartedAt) {
		t.Error("round 1 does not start after round 0")
	}
}

func TestMergeUnrecorded(t *testing.T) {
	roles := []runRoleCost{{Role: "fixer", Count: 1, Models: "opus ×1 (—)"}, {Role: "runner", Count: 2, Models: "haiku ×2 ($1.00)", Cost: rcFloat(1)}}
	merged, rest := mergeUnrecorded(roles, []unrecordedCost{
		{Role: "fixer", Count: 2, Models: "opus ×1, sonnet ×1", Cost: 3},
		{Role: "other", Count: 1, Models: "unknown ×1", Cost: 2},
	})
	if m := merged[0]; m.Count != 3 || m.Cost == nil || *m.Cost != 3 || m.Models != "opus ×1 (—), opus ×1 unrecorded, sonnet ×1 unrecorded" {
		t.Errorf("fixer = %+v", m)
	}
	if !reflect.DeepEqual(merged[1], roles[1]) {
		t.Errorf("runner changed: %+v", merged[1])
	}
	rcJSON(t, rest, `[{"role":"other","count":1,"models":"unknown ×1","cost":2}]`)
}

func TestHeadlessRoles(t *testing.T) {
	got := headlessRoles([]store.HeadlessRow{
		{Role: "pair-judge", Model: "opus", Effort: "low", CostUSD: rcFloat(0.25)},
		{Role: "decider", Model: "sonnet", Effort: "default"},
		{Role: "pair-judge", Model: "opus", Effort: "low", CostUSD: rcFloat(0.5)},
	}, func(m string) string { return m + " 5" })
	rcJSON(t, got, `[
		{"role":"pair-judge","count":2,"models":"opus 5 · low ×2","cost":0.75},
		{"role":"decider","count":1,"models":"sonnet 5 · default ×1","cost":null}]`)
}

func TestDispatchCostsSumsAnAgentsBucketsAcrossRuns(t *testing.T) {
	c := dispatchCosts([]store.StageRun{
		rcRun(t, "flow.review", `{"dispatches":{"a":{"cost_usd":1},"b":{"cost_usd":"2"}}}`),
		rcRun(t, "flow.review", `{"dispatches":{"a":{"cost_usd":2}}}`),
		rcRun(t, "flow.review", ``),
	})
	if !reflect.DeepEqual(c.by, map[string]float64{"a": 3}) {
		t.Errorf("costs = %v", c.by)
	}
}

func TestRoleSummary(t *testing.T) {
	end := time.Unix(10, 0)
	got := roleSummary([]costStep{
		{role: "implementer", agentID: "inline", model: "opus", ownCostUSD: rcFloat(9), endedAt: &end},
		{role: "reviewer", agentID: "a", model: "opus", effort: "low", endedAt: &end},
		{role: "reviewer", agentID: "b", model: "claude-opus-5-5", modelVersion: "claude-opus-5-5", effort: "low", ownCostUSD: rcFloat(1000)},
		{role: "reviewer", agentID: "c", model: "sonnet", effort: "default", outcome: "failed", cause: "x", key: "panel-0-x", endedAt: &end},
		{role: "fixer", outcome: "failed", endedAt: &end},
		{role: "runner", model: "haiku", endedAt: &end},
	}, rcCosts("a", 2.0, "inline", 5.0), func(m string) string { return m + " v" })
	rcJSON(t, got, `[
		{"role":"reviewer","count":3,"models":"opus v · low ×1 ($2.00), opus 5.5 · low ×1 ($1,000.00), sonnet v ×1 (—)","unpriced":"—","effortUnknown":true,"cost":1002,
		 "failures":[{"key":"panel-0-x","agentId":"c","role":"reviewer","outcome":"failed","cause":"x"}],"running":true},
		{"role":"implementer","count":1,"models":"main session ×1 (inline)","unpriced":"inline","effortUnknown":true,"cost":null,"failures":[],"running":false},
		{"role":"fixer","count":1,"models":"unknown ×1 (never ran)","unpriced":"never ran","effortUnknown":true,"cost":null,
		 "failures":[{"role":"fixer","outcome":"failed"}],"running":false},
		{"role":"runner","count":1,"models":"haiku v ×1 (no agent id)","unpriced":"no agent id","effortUnknown":true,"cost":null,"failures":[],"running":false}]`)
}

func TestRoleSummaryLeavesARunningDispatchOutOfTheFailures(t *testing.T) {
	got := roleSummary([]costStep{{role: "fixer", outcome: "failed"}}, rcCosts(), func(m string) string { return m })
	if len(got) != 1 || !got[0].Running || len(got[0].Failures) != 0 {
		t.Errorf("roles = %+v, want one running line with no failure", got)
	}
}

func TestRoleSummaryListsTheCommonestModelFirst(t *testing.T) {
	got := roleSummary([]costStep{
		{role: "fixer", model: "haiku"},
		{role: "fixer", model: "opus"},
		{role: "fixer", model: "opus"},
	}, rcCosts(), func(m string) string { return m })
	if want := "opus ×2 (no agent id), haiku ×1 (no agent id)"; len(got) != 1 || got[0].Models != want {
		t.Errorf("roles = %+v, want models %q", got, want)
	}
}

// A dispatch carries no stage run id: one starting in the millisecond a stage run starts is that run's.
func TestPhaseStepsPutsADispatchStartingWithARunInThatRun(t *testing.T) {
	plan, impl := rcRun(t, "flow.plan", `{}`), rcRun(t, "flow.implement", `{}`)
	impl.StartedAt = plan.StartedAt.Add(time.Minute + 200*time.Microsecond)
	got := phaseSteps([]store.StageRun{plan, impl}, []records.Dispatch{{StartedAt: plan.StartedAt.Add(time.Minute)}}, false)
	if len(got) != 1 || got[0].stage != "flow.implement" {
		t.Errorf("steps = %+v, want one in flow.implement", got)
	}
}

func TestFormatUSD(t *testing.T) {
	// Intl.NumberFormat rounds the shortest decimal half up: 1.005 reads $1.01.
	for v, want := range map[float64]string{0: "$0.00", 1.005: "$1.01", 1234567.5: "$1,234,567.50", -0.5: "-$0.50", 100: "$100.00"} {
		if got := formatUSD(v); got != want {
			t.Errorf("formatUSD(%v) = %q, want %q", v, got, want)
		}
	}
}

// The panel's "main session" line is the main share less the planner's, dropped under 0.005.
func TestPanelMainResidual(t *testing.T) {
	for name, c := range map[string]struct {
		other string
		kept  bool
	}{
		"below": {`{"cost_usd":0.004}`, false},
		"at":    {`{"cost_usd":0.005}`, true},
		"above": {`{"cost_usd":0.006}`, true},
	} {
		p := panelCosts([]store.StageRun{rcRun(t, "flow.plan", `{"cost_usd":0.005}`), rcRun(t, "flow.implement", c.other)}, nil, nil, nil)
		if p.Planner == nil || p.Planner.Cost == nil || *p.Planner.Cost != 0.005 {
			t.Fatalf("%s: planner = %+v", name, p.Planner)
		}
		if (p.Main != nil) != c.kept {
			t.Errorf("%s: main = %v, want kept %v", name, p.Main, c.kept)
		}
	}
}

func TestPanelCostsHeaderCarriesHeadless(t *testing.T) {
	p := panelCosts([]store.StageRun{rcRun(t, "flow.review", `{"cost_usd":1}`)}, nil, []store.HeadlessRow{{Role: "decider", Model: "opus", Effort: "low", CostUSD: rcFloat(0.5)}}, nil)
	rcJSON(t, p, `{"cost":1.5,"planner":null,"roles":[],"unrecorded":[],"headless":[{"role":"decider","count":1,"models":"opus · low ×1","cost":0.5}],"unattributed":null,"main":1}`)
}

func TestAttributeRunCostsSplitsPanelsByPhase(t *testing.T) {
	at := func(s string) time.Time { return rcTime(t, "2026-11-18T"+s+"Z") }
	run := func(stage, start, metrics string) store.StageRun {
		r := rcRun(t, stage, metrics)
		r.StartedAt = at(start)
		return r
	}
	runs := []store.StageRun{
		run("flow.implement", "10:00:00", `{"cost_usd":3,"dispatches":{"a":{"cost_usd":1},"p":{"cost_usd":0.5,"description":"panel-0-primary review","model":"opus"}}}`),
		run("flow.self-review", "11:00:00", `{"cost_usd":2}`),
	}
	in := runCostInput{
		change: "kan-1",
		runs:   runs,
		dispatches: []records.Dispatch{
			{AgentID: "b", Role: "self-review-pass", Model: "opus", StartedAt: at("11:30:00")},
			{AgentID: "a", Role: "implementer", Model: "opus", StartedAt: at("10:30:00")},
			{Role: "early", Model: "opus", StartedAt: at("09:00:00")},
		},
		subRuns:       []store.StageRun{run("flow.self-review", "12:00:00", `{"cost_usd":4}`)},
		subDispatches: []records.Dispatch{{Role: "fixer", Model: "opus", StartedAt: at("12:30:00")}},
	}
	got := attributeRunCosts(in)
	roles := func(p *panelCost) (out []string) {
		for _, r := range p.Roles {
			out = append(out, r.Role)
		}
		return out
	}
	if r := roles(&got.Main); !reflect.DeepEqual(r, []string{"implementer"}) || *got.Main.Cost != 3 {
		t.Errorf("main roles %v cost %v", r, *got.Main.Cost)
	}
	if r := roles(got.SelfReview); !reflect.DeepEqual(r, []string{"self-review-pass", "fixer"}) || *got.SelfReview.Cost != 6 {
		t.Errorf("self-review roles %v cost %v", r, *got.SelfReview.Cost)
	}
	if len(got.PanelDispatches) != 1 || got.PanelDispatches[0].Key != "panel-0-primary" {
		t.Errorf("panel dispatches = %+v", got.PanelDispatches)
	}

	// A sub-run's own page is one Main panel over every phase.
	in.change, in.subRuns, in.subDispatches = "self-review-kan-1", nil, nil
	got = attributeRunCosts(in)
	if got.SelfReview != nil || *got.Main.Cost != 5 || len(got.Main.Roles) != 2 {
		t.Errorf("sub-run page = %+v", got)
	}
}

func TestSummarizeCostRows(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	all := store.CostPerChangeRow{RunCount: 2, MeasuredRuns: 1, TotalCostUSD: rcFloat(1.5), TotalTokensInput: n(10), TotalDurationMs: n(100), MainTokens: n(7), SidechainTokens: n(3)}
	none := store.CostPerChangeRow{RunCount: 1}
	cases := []struct {
		name string
		rows []store.CostPerChangeRow
		want string
	}{
		{"all null", []store.CostPerChangeRow{none, none}, `{"runCount":2,"measuredRuns":0,"totalCostUsd":null,"totalTokensInput":null,"totalDurationMs":null,"mainTokens":null,"sidechainTokens":null}`},
		{"partial null", []store.CostPerChangeRow{all, none}, `{"runCount":3,"measuredRuns":1,"totalCostUsd":1.5,"totalTokensInput":10,"totalDurationMs":100,"mainTokens":7,"sidechainTokens":3}`},
		{"all present", []store.CostPerChangeRow{all, all}, `{"runCount":4,"measuredRuns":2,"totalCostUsd":3,"totalTokensInput":20,"totalDurationMs":200,"mainTokens":14,"sidechainTokens":6}`},
		{"no rows", nil, `{"runCount":0,"measuredRuns":0,"totalCostUsd":null,"totalTokensInput":null,"totalDurationMs":null,"mainTokens":null,"sidechainTokens":null}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { rcJSON(t, summarizeCosts(c.rows), c.want) })
	}
}

func rcFloat(v float64) *float64 { return &v }

func TestMainModelsSkipsAModelWithoutMainTokens(t *testing.T) {
	var metrics map[string]any
	if err := json.Unmarshal([]byte(`{"models":{"claude-opus-5-5":{"tokens":{"main":{"output":3}}},"claude-haiku-5-5":{"tokens":{"main":{"input":0,"output":0},"sidechain":{"output":9}}}}}`), &metrics); err != nil {
		t.Fatal(err)
	}
	rcJSON(t, mainModels(metrics), `["opus 5.5"]`)
}

func TestAttributeRunCostsServesEachDispatchsPhaseAndModelLabels(t *testing.T) {
	plan := rcPlanRun(t)
	sr := rcRun(t, "flow.self-review", `{}`)
	sr.StartedAt = plan.StartedAt.Add(time.Hour)
	before := records.Dispatch{Key: "early", Role: "explorer", Model: "haiku", StartedAt: plan.StartedAt.Add(-time.Minute)}
	inPlan := records.Dispatch{Key: "plan-1", Role: "planner", Model: "opus", Effort: "default", StartedAt: plan.StartedAt.Add(time.Minute), Metrics: json.RawMessage(`{"effort":"high","modelVersion":"claude-opus-5-5"}`)}
	inSub := records.Dispatch{Key: "self-review-1", Role: "reviewer", Model: "sonnet", Effort: "low", StartedAt: sr.StartedAt.Add(time.Minute)}
	got := attributeRunCosts(runCostInput{change: "kan-1-a", runs: []store.StageRun{plan}, dispatches: []records.Dispatch{inPlan, before}, subRuns: []store.StageRun{sr}, subDispatches: []records.Dispatch{inSub}})
	var steps []string
	for _, s := range got.Steps {
		steps = append(steps, fmt.Sprintf("%d %t %s %s", s.Dispatch, s.Sub, s.Stage, s.Effort))
	}
	rcJSON(t, steps, `["0 false flow.plan high","0 true flow.self-review low"]`)
	rcJSON(t, got.Models, `{"haiku":"haiku","opus":"opus 5.5","sonnet":"sonnet"}`)
	b, err := json.Marshal(got.Steps[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"effort":"high"`) || strings.Contains(string(b), `"default"`) {
		t.Errorf("step JSON carries the row's placeholder effort: %s", b)
	}
}
