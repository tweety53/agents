package api

// runcosts.go is the run page's cost attribution: which role, agent and line
// each dollar of a change's stage runs belongs to, and the header totals.
// Every list keeps the order the rows and the stored metrics give it, so ties
// and float sums come out the same on every read.

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

// minShownUSD is the smallest residual the page shows: under half a cent reads as $0.00.
const minShownUSD = 0.005

const (
	selfReviewStage = "flow.self-review"
	planStage       = "flow.plan"
)

// phaseStages are the stages that belong to a phase of the run view (the SPA's
// lib/phase.ts); a dispatch of any other stage is listed in no panel.
var phaseStages = []string{planStage, "flow.implement", "flow.review", "flow.verify", "flow.land", selfReviewStage, "flow.cleanup"}

// failedOutcomes are the outcomes a dispatch ends on without finishing its work.
var failedOutcomes = []string{"failed", "blocked", "aborted", "timed-out", "cancelled", "stopped"}

var (
	modelIDPattern     = regexp.MustCompile(`^(?:claude-)?([a-z]+)-(\d+)(?:-(\d{1,2}))?(?:-\d{8})?$`)
	modelFamilyPattern = regexp.MustCompile(`^(?:claude-)?([a-z]+)`)
	flowEffortPattern  = regexp.MustCompile(`^flow-(low|medium|high|xhigh)$`)
)

// runCostInput is what the run page's attribution reads.
type runCostInput struct {
	runs       []store.StageRun
	dispatches []records.Dispatch
	headless   []store.HeadlessRow
}

type runCosts struct {
	Main       panelCost `json:"main"`
	SelfReview panelCost `json:"selfReview"`
	// Steps are the change's dispatches, each with the phase
	// stage it ran in, by start; a dispatch outside every phase is left out.
	// Each refers to its row in the payload's dispatches
	// rather than repeating it.
	Steps []phaseStep `json:"steps"`
	// Models names each model alias the rows carry by its version.
	Models map[string]string `json:"models"`
}

// phaseStep is one dispatch as a step of the stage run it ran under: the
// index of its row in the change's dispatches. Effort is the one it really ran on: the row's unless "default",
// else the harvester's.
type phaseStep struct {
	Dispatch int    `json:"dispatch"`
	Stage    string `json:"stage"`
	Effort   string `json:"effort,omitempty"`
}

// panelCost is one work panel's header cost and the lines under it.
type panelCost struct {
	Cost         *float64        `json:"cost"`
	Planner      *plannerCost    `json:"planner"`
	Roles        []runRoleCost   `json:"roles"`
	Unrecorded   *unrecordedCost `json:"unrecorded"`
	Headless     []headlessCost  `json:"headless"`
	Unattributed *float64        `json:"unattributed"`
	Main         *float64        `json:"main"`
}

type plannerCost struct {
	Count   int      `json:"count"`
	Models  string   `json:"models"`
	Cost    *float64 `json:"cost"`
	Running bool     `json:"running"`
}

type runRoleCost struct {
	Role          string        `json:"role"`
	Count         int           `json:"count"`
	Models        string        `json:"models"`
	Unpriced      string        `json:"unpriced"`
	EffortUnknown bool          `json:"effortUnknown"`
	Cost          *float64      `json:"cost"`
	Failures      []roleFailure `json:"failures"`
	Running       bool          `json:"running"`
}

type roleFailure struct {
	Key     string `json:"key,omitempty"`
	AgentID string `json:"agentId,omitempty"`
	Role    string `json:"role"`
	Outcome string `json:"outcome"`
	Cause   string `json:"cause,omitempty"`
}

// unrecordedCost is the spend of the priced agents no dispatch row claims.
type unrecordedCost struct {
	Count  int     `json:"count"`
	Models string  `json:"models"`
	Cost   float64 `json:"cost"`
}

type headlessCost struct {
	Role   string   `json:"role"`
	Count  int      `json:"count"`
	Models string   `json:"models"`
	Cost   *float64 `json:"cost"`
}

type residual struct {
	unattributed *float64
	unrecorded   *unrecordedCost
	main         *float64
}

// runSummary is the header's totals over the change's cost-per-change rows.
type runSummary struct {
	RunCount         int      `json:"runCount"`
	MeasuredRuns     int      `json:"measuredRuns"`
	TotalCostUSD     *float64 `json:"totalCostUsd"`
	TotalTokensInput *int64   `json:"totalTokensInput"`
	TotalDurationMs  *int64   `json:"totalDurationMs"`
	MainTokens       *int64   `json:"mainTokens"`
	SidechainTokens  *int64   `json:"sidechainTokens"`
}

// costStep is one dispatch as a step of a phase.
type costStep struct {
	index        int
	stage        string
	selfReview   bool
	agentID      string
	role         string
	key          string
	model        string
	modelVersion string
	effort       string
	startedAt    time.Time
	endedAt      *time.Time
	outcome      string
	cause        string
	ownCostUSD   *float64
}

// agentCosts is each priced agent's cost, in the order the agents were first seen.
type agentCosts struct {
	ids []string
	by  map[string]float64
}

func newAgentCosts() agentCosts { return agentCosts{by: map[string]float64{}} }

func (c *agentCosts) add(id string, v float64) {
	if _, ok := c.by[id]; !ok {
		c.ids = append(c.ids, id)
	}
	c.by[id] += v
}

// addKnown adds v to sum, both nil when unmeasured -- never a fabricated 0.
func addKnown[T int64 | float64](sum, v *T) *T {
	if v == nil {
		return sum
	}
	total := *v
	if sum != nil {
		total += *sum
	}
	return &total
}

func summarizeCosts(rows []store.CostPerChangeRow) runSummary {
	var s runSummary
	for _, r := range rows {
		s.RunCount += r.RunCount
		s.MeasuredRuns += r.MeasuredRuns
		s.TotalCostUSD = addKnown(s.TotalCostUSD, r.TotalCostUSD)
		s.TotalTokensInput = addKnown(s.TotalTokensInput, r.TotalTokensInput)
		s.TotalDurationMs = addKnown(s.TotalDurationMs, r.TotalDurationMs)
		s.MainTokens = addKnown(s.MainTokens, r.MainTokens)
		s.SidechainTokens = addKnown(s.SidechainTokens, r.SidechainTokens)
	}
	return s
}

// attributeRunCosts builds the run page's work panels from the change's rows.
func attributeRunCosts(in runCostInput) runCosts {
	steps := phaseSteps(in.runs, in.dispatches)
	out := runCosts{Steps: []phaseStep{}, Models: map[string]string{}}
	versionOf := versionResolver(steps, in.runs)
	for _, d := range steps {
		out.Steps = append(out.Steps, phaseStep{Dispatch: d.index, Stage: d.stage, Effort: d.effort})
	}
	for _, d := range in.dispatches {
		if d.Model != "" {
			out.Models[d.Model] = versionOf(d.Model)
		}
	}
	var mainRuns, srRuns []store.StageRun
	for _, r := range in.runs {
		if r.Stage == selfReviewStage {
			srRuns = append(srRuns, r)
		} else {
			mainRuns = append(mainRuns, r)
		}
	}
	var mainSteps, srSteps []costStep
	for _, d := range steps {
		if d.selfReview {
			srSteps = append(srSteps, d)
		} else {
			mainSteps = append(mainSteps, d)
		}
	}
	out.Main = panelCosts(mainRuns, mainSteps, in.headless)
	out.SelfReview = panelCosts(srRuns, srSteps, nil)
	return out
}

// panelCosts is one panel's lines, which add up to its header cost. headless
// calls run outside every stage run: the panel given them adds them to it.
func panelCosts(runs []store.StageRun, steps []costStep, headless []store.HeadlessRow) panelCost {
	versionOf := versionResolver(steps, runs)
	lines := headlessRoles(headless, versionOf)
	var cost *float64
	for _, r := range runs {
		cost = addKnown(cost, numberKey(metricsBag(r.Metrics), "cost_usd"))
	}
	for _, h := range lines {
		cost = addKnown(cost, h.Cost)
	}
	// Costs are these runs' own priced buckets, so the lines add up to the header.
	costs := dispatchCosts(runs)
	res := residualCosts(runs, steps, costs)
	planner := plannerLine(runs, steps)
	// The planner's share leaves the "main session" line, so the lines still add up to the header.
	var main *float64
	if res.main != nil {
		left := *res.main
		if planner != nil && planner.Cost != nil {
			left -= *planner.Cost
		}
		main = shown(left)
	}
	return panelCost{Cost: cost, Planner: planner, Roles: roleSummary(steps, costs, versionOf), Unrecorded: res.unrecorded, Headless: lines, Unattributed: res.unattributed, Main: main}
}

func shown(v float64) *float64 {
	if math.Abs(v) < minShownUSD {
		return nil
	}
	return &v
}

// phaseSteps makes each dispatch a step of the phase whose stage run was the
// latest to start at or before it (dispatches carry no stage run id), comparing
// to the millisecond the page reads. Each step keeps its row's index in
// dispatches.
func phaseSteps(runs []store.StageRun, dispatches []records.Dispatch) []costStep {
	byStart := slices.Clone(runs)
	slices.SortStableFunc(byStart, func(a, b store.StageRun) int { return cmp.Compare(a.StartedAt.UnixMilli(), b.StartedAt.UnixMilli()) })
	order := make([]int, len(dispatches))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return cmp.Compare(dispatches[a].StartedAt.UnixMilli(), dispatches[b].StartedAt.UnixMilli())
	})
	var out []costStep
	stage, next := "", 0
	for _, i := range order {
		d := dispatches[i]
		for next < len(byStart) && byStart[next].StartedAt.UnixMilli() <= d.StartedAt.UnixMilli() {
			stage = byStart[next].Stage
			next++
		}
		if !slices.Contains(phaseStages, stage) {
			continue
		}
		m := metricsBag(d.Metrics)
		effort := knownEffort(d.Effort)
		if effort == "" {
			effort = stringKey(m, "effort")
		}
		out = append(out, costStep{
			index: i, stage: stage,
			selfReview: stage == selfReviewStage,
			agentID:    d.AgentID, role: d.Role, key: d.Key,
			model: d.Model, modelVersion: stringKey(m, "modelVersion"), effort: effort,
			startedAt: d.StartedAt, endedAt: d.EndedAt,
			outcome: d.Outcome, cause: d.Cause,
			ownCostUSD: numberKey(m, "cost_usd"),
		})
	}
	return out
}

// dispatchBucket is one `dispatches.<agentId>` entry of a stage run's metrics.
type dispatchBucket struct {
	agentID string
	bag     map[string]any
}

// dispatchBuckets reads a run's dispatch buckets in their stored order.
func dispatchBuckets(metrics json.RawMessage) []dispatchBucket {
	var top struct {
		Dispatches json.RawMessage `json:"dispatches"`
	}
	if json.Unmarshal(metrics, &top) != nil {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(top.Dispatches))
	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		return nil
	}
	var out []dispatchBucket
	for dec.More() {
		id, err := dec.Token()
		if err != nil {
			return out
		}
		var v any
		if dec.Decode(&v) != nil {
			return out
		}
		bag, _ := v.(map[string]any)
		out = append(out, dispatchBucket{agentID: fmt.Sprint(id), bag: bag})
	}
	return out
}

// metricsBag decodes a metrics document, nil when it is not an object.
func metricsBag(raw json.RawMessage) map[string]any {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

func numberKey(m map[string]any, key string) *float64 {
	if v, ok := m[key].(float64); ok {
		return &v
	}
	return nil
}

func stringKey(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

// dispatchCosts sums each priced agent's buckets: an agent that spans stage runs has one in each.
func dispatchCosts(runs []store.StageRun) agentCosts {
	out := newAgentCosts()
	for _, r := range runs {
		for _, b := range dispatchBuckets(r.Metrics) {
			if c := numberKey(b.bag, "cost_usd"); c != nil {
				out.add(b.agentID, *c)
			}
		}
	}
	return out
}

// knownEffort is e unless it is the recorder's "default" placeholder, never an effort.
func knownEffort(e string) string {
	if e == "default" {
		return ""
	}
	return e
}

func formatModel(id string) string {
	m := modelIDPattern.FindStringSubmatch(id)
	if m == nil {
		return strings.TrimPrefix(id, "claude-")
	}
	if m[3] == "" {
		return m[1] + " " + m[2]
	}
	return m[1] + " " + m[2] + "." + m[3]
}

// formatUSD writes v as the SPA's Intl currency format does: its shortest decimal rounded half up, thousands grouped.
func formatUSD(v float64) string {
	r, _ := new(big.Rat).SetString(strconv.FormatFloat(math.Abs(v), 'f', -1, 64))
	whole, cents, _ := strings.Cut(r.FloatString(2), ".")
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	sign := ""
	if v < 0 {
		sign = "-"
	}
	return sign + "$" + whole + "." + cents
}

// versionResolver names a model alias (`opus`) by the version the change's own rows carry, the alias itself when none does.
func versionResolver(steps []costStep, runs []store.StageRun) func(string) string {
	var versions []string
	for _, d := range steps {
		versions = append(versions, d.modelVersion)
	}
	for _, r := range runs {
		for _, b := range dispatchBuckets(r.Metrics) {
			versions = append(versions, stringKey(b.bag, "modelVersion"))
		}
	}
	return func(model string) string {
		for _, v := range versions {
			if strings.HasPrefix(strings.TrimPrefix(v, "claude-"), model+"-") {
				return formatModel(v)
			}
		}
		return formatModel(model)
	}
}

// tally counts labels in the order they first appear.
type tally struct {
	labels []string
	n      map[string]int
}

func (t *tally) add(label string) {
	if t.n == nil {
		t.n = map[string]int{}
	}
	if t.n[label] == 0 {
		t.labels = append(t.labels, label)
	}
	t.n[label]++
}

func (t *tally) String() string {
	parts := make([]string, len(t.labels))
	for i, l := range t.labels {
		parts[i] = fmt.Sprintf("%s ×%d", l, t.n[l])
	}
	return strings.Join(parts, ", ")
}

// grouped splits xs by key, groups and their members in first-appearance order.
func grouped[T any](xs []T, key func(T) string) (keys []string, by map[string][]T) {
	by = map[string][]T{}
	for _, x := range xs {
		k := key(x)
		if _, ok := by[k]; !ok {
			keys = append(keys, k)
		}
		by[k] = append(by[k], x)
	}
	return keys, by
}

// modelEffortLabel is a dispatch's model as family and version, with its effort when one is known.
func modelEffortLabel(d costStep, versionOf func(string) string) string {
	// An inline row's own model is a hand-typed label; only its served model is true.
	if d.agentID == "inline" && d.modelVersion == "" {
		return "main session"
	}
	if d.modelVersion == "" && d.model == "" {
		return "unknown"
	}
	label := ""
	if d.modelVersion != "" {
		label = formatModel(d.modelVersion)
	} else {
		label = versionOf(d.model)
	}
	if e := knownEffort(d.effort); e != "" {
		label += " · " + e
	}
	return label
}

// stepsCost sums the priced steps of one line. A dispatch no bucket priced
// carries its own cost; an inline one is the main session's own turns, already
// in the "main session" line.
func stepsCost(ds []costStep, costs agentCosts) *float64 {
	var total *float64
	for _, d := range ds {
		if d.agentID == "inline" {
			continue
		}
		own := d.ownCostUSD
		if c, ok := costs.by[d.agentID]; ok && d.agentID != "" {
			own = &c
		}
		total = addKnown(total, own)
	}
	return total
}

// unpricedWhy says why a line with no cost has none.
func unpricedWhy(ds []costStep) string {
	all := func(f func(costStep) bool) bool {
		return !slices.ContainsFunc(ds, func(d costStep) bool { return !f(d) })
	}
	switch {
	case all(func(d costStep) bool { return d.agentID == "inline" }):
		return "inline"
	case all(func(d costStep) bool { return d.agentID == "" && slices.Contains(failedOutcomes, d.outcome) }):
		return "never ran"
	case all(func(d costStep) bool { return d.agentID == "" }):
		return "no agent id"
	}
	return "—"
}

// roleSummary is one line per role of a phase's dispatches, costliest first, an unpriced role last.
func roleSummary(steps []costStep, costs agentCosts, versionOf func(string) string) []runRoleCost {
	roles, byRole := grouped(steps, func(d costStep) string { return d.role })
	out := make([]runRoleCost, 0, len(roles))
	for _, role := range roles {
		ds := byRole[role]
		models, byModel := grouped(ds, func(d costStep) string { return modelEffortLabel(d, versionOf) })
		slices.SortStableFunc(models, func(a, b string) int { return len(byModel[b]) - len(byModel[a]) })
		parts := make([]string, len(models))
		for i, m := range models {
			label := unpricedWhy(byModel[m])
			if c := stepsCost(byModel[m], costs); c != nil {
				label = formatUSD(*c)
			}
			parts[i] = fmt.Sprintf("%s ×%d (%s)", m, len(byModel[m]), label)
		}
		line := runRoleCost{
			Role: role, Count: len(ds), Models: strings.Join(parts, ", "),
			Unpriced: unpricedWhy(ds), Cost: stepsCost(ds, costs), Failures: []roleFailure{},
		}
		for _, d := range ds {
			line.EffortUnknown = line.EffortUnknown || knownEffort(d.effort) == ""
			line.Running = line.Running || d.endedAt == nil
			if d.endedAt != nil && slices.Contains(failedOutcomes, d.outcome) {
				line.Failures = append(line.Failures, roleFailure{Key: d.key, AgentID: d.agentID, Role: d.role, Outcome: d.outcome, Cause: d.cause})
			}
		}
		out = append(out, line)
	}
	rank := func(r runRoleCost) float64 {
		if r.Cost == nil {
			return -1
		}
		return *r.Cost
	}
	slices.SortStableFunc(out, func(a, b runRoleCost) int { return cmp.Compare(rank(b), rank(a)) })
	return out
}

// headlessRoles is one line per role of a change's headless calls (pair-judge, decider).
func headlessRoles(rows []store.HeadlessRow, versionOf func(string) string) []headlessCost {
	roles, byRole := grouped(rows, func(r store.HeadlessRow) string { return r.Role })
	out := make([]headlessCost, 0, len(roles))
	for _, role := range roles {
		line := headlessCost{Role: role, Count: len(byRole[role])}
		var pairs tally
		for _, r := range byRole[role] {
			line.Cost = addKnown(line.Cost, r.CostUSD)
			pairs.add(versionOf(r.Model) + " · " + r.Effort)
		}
		line.Models = pairs.String()
		out = append(out, line)
	}
	return out
}

func flowEffort(agentType string) string {
	if m := flowEffortPattern.FindStringSubmatch(agentType); m != nil {
		return m[1]
	}
	return ""
}

func claimedAgents[T any](rows []T, id func(T) string) map[string]bool {
	out := map[string]bool{}
	for _, r := range rows {
		if a := id(r); a != "" {
			out[a] = true
		}
	}
	return out
}

// residualCosts is what a panel's recorded lines leave of its cost: the priced
// agents no dispatch row claims, in one line, then the main session's own turns
// (the runs' cost no bucket carries).
func residualCosts(runs []store.StageRun, steps []costStep, costs agentCosts) residual {
	var header *float64
	// A run with no measured header cost holds buckets the header never counted: they are no part of
	// the main session's share, whose header is the other runs' alone (else it reads negative).
	var headerRuns []store.StageRun
	for _, r := range runs {
		if c := numberKey(metricsBag(r.Metrics), "cost_usd"); c != nil {
			header = addKnown(header, c)
			headerRuns = append(headerRuns, r)
		}
	}
	headerAgents := dispatchCosts(headerRuns).by
	claimed := claimedAgents(steps, func(d costStep) string { return d.agentID })
	buckets, unattributed := 0.0, 0.0
	for _, id := range costs.ids {
		if _, ok := headerAgents[id]; ok {
			buckets += costs.by[id]
		}
		if !claimed[id] {
			unattributed += costs.by[id]
		}
	}
	var unrecorded *unrecordedCost
	var models tally
	// An agent whose usage spans several runs has a bucket in each; costs holds its total, so it counts once.
	seen := map[string]bool{}
	for _, r := range runs {
		for _, b := range dispatchBuckets(r.Metrics) {
			cost, priced := costs.by[b.agentID]
			if !priced || claimed[b.agentID] || seen[b.agentID] {
				continue
			}
			seen[b.agentID] = true
			if unrecorded == nil {
				unrecorded = &unrecordedCost{}
			}
			unrecorded.Count++
			unrecorded.Cost += cost
			model := "unknown"
			if mv := cmp.Or(stringKey(b.bag, "modelVersion"), stringKey(b.bag, "model")); mv != "" {
				model = formatModel(mv)
				// The effort rides in a flow agent's type (`flow-low`); any other agent's is set on the call and not recorded.
				if effort := flowEffort(stringKey(b.bag, "agent_type")); effort != "" {
					model += " · " + effort
				}
			}
			models.add(model)
		}
	}
	if unrecorded != nil {
		unrecorded.Models = models.String()
	}
	out := residual{unattributed: shown(unattributed), unrecorded: unrecorded}
	if header != nil {
		out.main = shown(*header - buckets)
	}
	return out
}

// plannerLine derives the planner's line: /flow plans in the main session and
// records no dispatch for it, so it is each flow.plan run's main-session share,
// on the main thread's model and effort. Nil with no such run, or when a
// planner dispatch is recorded (a change planned by a subagent).
func plannerLine(runs []store.StageRun, steps []costStep) *plannerCost {
	if slices.ContainsFunc(steps, func(d costStep) bool { return d.role == "planner" }) {
		return nil
	}
	line := plannerCost{}
	var pairs tally
	for _, r := range runs {
		if r.Command != "/flow" || r.Stage != planStage {
			continue
		}
		line.Count++
		m := metricsBag(r.Metrics)
		pair := "main session"
		if models := mainModels(m); len(models) > 0 {
			pair = strings.Join(models, ", ")
			if effort := stringKey(m, "effort"); effort != "" {
				pair += " · " + effort
			}
		}
		pairs.add(pair)
		one := []store.StageRun{r}
		line.Cost = addKnown(line.Cost, residualCosts(one, steps, dispatchCosts(one)).main)
		line.Running = line.Running || r.EndedAt == nil
	}
	if line.Count == 0 {
		return nil
	}
	line.Models = pairs.String()
	return &line
}

// mainModels names the models the main thread itself ran on: the `models` keys whose `tokens.main` holds any token.
func mainModels(metrics map[string]any) []string {
	models, _ := metrics["models"].(map[string]any)
	var ids []string
	for id, v := range models {
		model, _ := v.(map[string]any)
		tokens, _ := model["tokens"].(map[string]any)
		main, _ := tokens["main"].(map[string]any)
		for _, n := range main {
			if f, ok := n.(float64); ok && f > 0 {
				ids = append(ids, id)
				break
			}
		}
	}
	slices.Sort(ids)
	for i, id := range ids {
		ids[i] = formatModel(id)
	}
	return ids
}
