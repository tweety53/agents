package api

// runtimings.go computes one /flow run's time share, parent commands, idle,
// cost and breakdowns from rows flowd already holds, and serves it at
// GET /api/v1/stats/run/{project}/{change} -- the per-run page opened from
// run detail (decision run-costs-separate-page).
//
//   - time-share-sweep: each elementary segment of wall clock is split
//     equally among the dispatch rows active in it and lint & test -- the
//     union of the change's run-verify-list guard runs, no agent and no
//     model -- when it covers the segment; segments neither holds go to
//     parent commands or idle / parent, so every breakdown's rows sum to
//     wall clock exactly. Busy is a row's own union, shown beside it.
//   - group-cost-split-even: a task-13+14-… row's cost and time are split
//     evenly across its task ids, marked estimated.
//   - repo-from-key-suffix: a row's repository is the longest -<repo> key
//     suffix naming one of the change's repositories, else change-wide.
//   - parent-commands-outside-dispatches: parent commands are the union of
//     the change's other guard runs minus the union of its dispatch rows and
//     lint & test; a run
//     nested in another collapses into it.
//
// Every figure is integer: time in milliseconds, cost in micro-dollars
// (usd), so a sum of rows equals its total exactly.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/fallback"
	"github.com/tweety53/agents/stats/internal/harvest"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

// RunTimingsStore is what the per-run route reads.
type RunTimingsStore interface {
	RunInputs(ctx context.Context, refs []store.ChangeRef) ([]store.RunInputs, error)
	ChangeGuardRuns(ctx context.Context, ws []store.GuardWindow) ([]store.ChangeGuards, error)
}

var _ RunTimingsStore = (*store.Store)(nil)

// WithRunTimings registers GET /api/v1/stats/run/{project}/{change}
// against st.
func WithRunTimings(st RunTimingsStore) Option {
	return func(o *serverOptions) { o.runTimings = st }
}

// WithTranscriptsRoot names the Claude Code transcripts root the per-run
// route reads the parent session transcripts under for totals.idleSplit;
// without it the split is absent.
func WithTranscriptsRoot(root string) Option {
	return func(o *serverOptions) { o.transcriptsRoot = root }
}

// WithStateRoot names the state root flowd counts a change's record
// journal under (decision flowd-counts-journal); without it the journal
// reads "unknown".
func WithStateRoot(root string) Option {
	return func(o *serverOptions) { o.stateRoot = root }
}

// usd is an amount in micro-dollars, served as dollars.
type usd int64

func (u usd) MarshalJSON() ([]byte, error) {
	return []byte(strconv.FormatFloat(float64(u)/1e6, 'f', -1, 64)), nil
}

const (
	kindMeasured  = "measured"
	kindDerived   = "derived"
	kindEstimated = "estimated"
)

// metric is one figure with what it means and how it was obtained.
type metric[T any] struct {
	Value      T      `json:"value"`
	Definition string `json:"definition"`
	Kind       string `json:"kind"`
}

// definition names one column's meaning and kind.
type definition struct {
	Name       string `json:"name"`
	Definition string `json:"definition"`
	Kind       string `json:"kind"`
}

// RunTimings is one run's computed result.
type RunTimings struct {
	Project            string               `json:"project"`
	Change             string               `json:"change"`
	From               time.Time            `json:"from"`
	To                 time.Time            `json:"to"`
	Open               bool                 `json:"open"`
	Totals             runTotals            `json:"totals"`
	Lanes              []runLane            `json:"lanes"`
	Breakdowns         map[string]breakdown `json:"breakdowns"`
	CostPerTask        []taskCost           `json:"costPerTask"`
	CostPerVerifyRound []roundCost          `json:"costPerVerifyRound"`
	Counts             runCounts            `json:"counts"`
	DataQuality        []dqItem             `json:"dataQuality"`
	Definitions        []definition         `json:"definitions"`
}

type runTotals struct {
	WallClockMs       metric[int64]   `json:"wallClockMs"`
	AgentTimeMs       metric[int64]   `json:"agentTimeMs"`
	ParentCommandsMs  metric[int64]   `json:"parentCommandsMs"`
	IdleMs            metric[int64]   `json:"idleMs"`
	Cost              metric[usd]     `json:"cost"`
	ParentSessionCost metric[usd]     `json:"parentSessionCost"`
	VisualVerifyShare metric[float64] `json:"visualVerifyShare"`
	Dispatches        int             `json:"dispatches"`
	NoTokens          int             `json:"noTokens"`
	ParentCommandRuns int             `json:"parentCommandRuns"`
	// UnclaimedGuardRuns counts the project's main-checkout guard runs in
	// the window that no change could claim.
	UnclaimedGuardRuns int `json:"unclaimedGuardRuns"`
	// AgentTimeSplit sums every dispatch's stored time split (its agent
	// transcript inside its own window, by harvest.TimeSplit's rule) into
	// llm, tool (per tool, Bash by command word) and human time. A dispatch
	// with none stored -- open, no agent id, no transcript, not harvested
	// yet -- adds nothing; absent when no dispatch has one.
	AgentTimeSplit *harvest.TimeSplit `json:"agentTimeSplit,omitempty"`
	// IdleSplit splits IdleMs by the parent transcripts' gaps kept inside
	// the idle / parent segments (harvest.TimeSplit's parent idle rule);
	// absent when no stage run's session transcript is found.
	IdleSplit *harvest.TimeSplit `json:"idleSplit,omitempty"`
}

type breakdownRow struct {
	Label    string `json:"label"`
	Rows     int    `json:"rows"`
	ShareMs  int64  `json:"shareMs"`
	BusyMs   int64  `json:"busyMs"`
	Cost     usd    `json:"cost"`
	NoTokens int    `json:"noTokens"`
}

type breakdown struct {
	Columns []definition   `json:"columns"`
	Rows    []breakdownRow `json:"rows"`
	Total   breakdownRow   `json:"total"`
}

type taskCost struct {
	Task      string `json:"task"`
	Rows      int    `json:"rows"`
	ShareMs   int64  `json:"shareMs"`
	Cost      usd    `json:"cost"`
	Estimated bool   `json:"estimated"`
	// Group is the task ids of the stored group key the task's cost was split
	// from, "13+14+16+20" (historical task groups; new runs key one task); empty
	// for a task only its own keys name.
	Group string `json:"group,omitempty"`
}

type roundCost struct {
	Round   string `json:"round"`
	Rows    int    `json:"rows"`
	ShareMs int64  `json:"shareMs"`
	Cost    usd    `json:"cost"`
}

type laneInterval struct {
	From  time.Time `json:"from"`
	To    time.Time `json:"to"`
	Class string    `json:"class"`
}

type runLane struct {
	Label     string         `json:"label"`
	Kind      string         `json:"kind"` // stage | category | parent | idle
	Intervals []laneInterval `json:"intervals"`
}

// runInput is everything computeRun reads, gathered by the handler.
type runInput struct {
	Dispatches []records.Dispatch
	Stages     []store.StageRun
	Guards     []records.GuardRun // the change's claimed guard runs
	Unclaimed  int
	Openers    map[string]string // task id -> **Opener:**
	Repos      []string          // the change's repository names
	Findings   []records.Finding
	VerifyRuns []records.VerifyRun
	Journal    journalCount // the change's record journal, counted by flowd
	PlanRead   bool         // tasks.md was read, live or saved
	Departures []roundDepartures
	ParentGaps []harvest.Gap // the linked parent transcripts' gaps, parentGaps
}

var breakdownColumns = []definition{
	{"Time share", "Each instant split equally among the rows active in it; rows sum to wall clock.", kindDerived},
	{"Busy", "Union of the row's own intervals; not additive.", kindDerived},
	{"Cost", "Sum of the rows' priced cost_usd; the parent session's own cost sits on idle / parent.", kindMeasured},
}

const (
	labelChecks = "lint & test"
	labelParent = "parent commands"
	// checksGuard is the guard whose runs are the lint & test entry.
	checksGuard = "run-verify-list"
	labelIdle   = "idle / parent"
	changeWide  = "change-wide"
)

var (
	fixRoundKey = regexp.MustCompile(`^(visual-verify-fix|verify-fix|panel-fix|full-suite-fix|fix)-\d+`)
)

type span struct{ from, to int64 } // [from, to) in Unix ms

// row is one dispatch with what computeRun derives for it.
type row struct {
	d        records.Dispatch
	iv       span
	category string
	catLabel string
	opener   string
	cost     usd
	noTokens bool
	share    int64
	tasks    []string
}

// computeRun is the pure computation behind the per-run route. now closes
// an open stage run and every open dispatch row.
func computeRun(in runInput, now time.Time) RunTimings {
	wall, open := wallClock(in.Stages, in.Dispatches, now)
	rows := make([]row, len(in.Dispatches))
	var dispatchCost usd
	for i, d := range in.Dispatches {
		r := row{d: d, iv: clip(dispatchSpan(d, wall.to), wall)}
		r.tasks = records.TaskIDs(d.Key)
		r.opener = in.Openers[records.FirstTaskID(d.Key)]
		r.category, r.catLabel = records.Category(d.Key, d.Role, r.opener)
		r.cost = costOf(d.Metrics)
		r.noTokens = records.CostReason(d) != ""
		dispatchCost += r.cost
		rows[i] = r
	}

	// A run-verify-list run is the lint & test entry: shared like a row, no
	// agent and no model. Every other guard run is a parent command.
	var guards, checks []span
	for _, g := range in.Guards {
		s := clip(span{g.RecordedAt.UnixMilli() - int64(g.DurationMS), g.RecordedAt.UnixMilli()}, wall)
		if g.Guard == checksGuard {
			checks = append(checks, s)
		} else {
			guards = append(guards, s)
		}
	}
	checkSegs := union(checks)
	parentSegs, idleSegs, checkShare := sweep(rows, checkSegs, guards, wall)
	parentMs, idleMs := length(parentSegs), length(idleSegs)
	parentRuns := countParentRuns(guards, parentSegs)

	var stageCost usd
	for _, s := range in.Stages {
		stageCost += costOf(s.Metrics)
	}
	parentSession := max(stageCost-dispatchCost, 0)
	total := dispatchCost + parentSession
	all := make([]span, len(rows))
	noTokens := 0
	for i, r := range rows {
		all[i] = r.iv
		if r.noTokens {
			noTokens++
		}
	}
	agent := length(union(all))
	wallMs := wall.to - wall.from

	out := RunTimings{
		From: time.UnixMilli(wall.from).UTC(), To: time.UnixMilli(wall.to).UTC(), Open: open,
		Totals: runTotals{
			WallClockMs:        metric[int64]{wallMs, "First stage begin to last stage end (now while a stage is open).", kindDerived},
			AgentTimeMs:        metric[int64]{agent, "Union of every dispatch row's [begin, end) — overlapping dispatches count once.", kindDerived},
			ParentCommandsMs:   metric[int64]{parentMs, "Union of recorded parent-side runs (flow-guard commands) outside every dispatch and lint & test.", kindMeasured},
			IdleMs:             metric[int64]{idleMs, "Wall clock minus the union of dispatches, lint & test and parent commands: the parent's own turns, plan edits and waits.", kindDerived},
			Cost:               metric[usd]{total, "Sum of every dispatch row's priced cost_usd plus the parent session's own cost.", kindMeasured},
			ParentSessionCost:  metric[usd]{parentSession, "Stage-run cost minus the dispatch rows' cost, floored at zero.", kindDerived},
			VisualVerifyShare:  metric[float64]{visualShare(rows, wallMs), "Union of visual verifier rows, in-run fixes from visual verify and their gated reviewers, over wall clock.", kindDerived},
			Dispatches:         len(rows),
			NoTokens:           noTokens,
			ParentCommandRuns:  parentRuns,
			UnclaimedGuardRuns: in.Unclaimed,
			AgentTimeSplit:     agentTimeSplit(in.Dispatches),
			IdleSplit:          idleSplit(in.ParentGaps, idleSegs),
		},
		Breakdowns:         map[string]breakdown{},
		CostPerTask:        costPerTask(rows),
		CostPerVerifyRound: costPerVerifyRound(rows, in.Repos),
	}
	tail := []breakdownRow{
		{Label: labelChecks, Rows: len(checks), ShareMs: checkShare, BusyMs: length(checkSegs)},
		{Label: labelParent, Rows: parentRuns, ShareMs: parentMs, BusyMs: parentMs},
		{Label: labelIdle, ShareMs: idleMs, BusyMs: idleMs, Cost: parentSession},
	}
	totalRow := breakdownRow{Label: "total", Rows: len(rows) + len(checks) + parentRuns, ShareMs: wallMs, Cost: total, NoTokens: noTokens}
	for by, label := range map[string]func(row) string{
		"category": func(r row) string { return r.catLabel },
		"role":     func(r row) string { return r.d.Role },
		"model": func(r row) string {
			if r.d.Effort == "" {
				return r.d.Model
			}
			return r.d.Model + " / " + r.d.Effort
		},
		"repo":  func(r row) string { return repoOf(r.d.Key, in.Repos) },
		"round": fixRound,
	} {
		out.Breakdowns[by] = breakdown{Columns: breakdownColumns, Rows: append(group(rows, label), tail...), Total: totalRow}
	}
	out.Lanes = lanes(in.Stages, rows, checkSegs, parentSegs, idleSegs, wall.to)
	out.Counts = counts(in, rows)
	out.DataQuality = dataQuality(in, rows, dispatchCost, stageCost)
	out.Definitions = runDefinitions(out)
	return out
}

// wallClock is the first stage begin to the last stage end, wall.to = now
// while a stage is open; with no stage run, the dispatch rows' extent.
func wallClock(stages []store.StageRun, ds []records.Dispatch, now time.Time) (span, bool) {
	var w span
	open := false
	first := true
	extend := func(from time.Time, to *time.Time) {
		end := now
		if to != nil {
			end = *to
		} else {
			open = true
		}
		if first || from.UnixMilli() < w.from {
			w.from = from.UnixMilli()
		}
		if first || end.UnixMilli() > w.to {
			w.to = end.UnixMilli()
		}
		first = false
	}
	for _, s := range stages {
		extend(s.StartedAt, s.EndedAt)
	}
	if len(stages) == 0 {
		for _, d := range ds {
			extend(d.StartedAt, d.EndedAt)
		}
	}
	if open {
		w.to = max(w.to, now.UnixMilli())
	}
	return w, open
}

func dispatchSpan(d records.Dispatch, wallEnd int64) span {
	end := wallEnd
	if d.EndedAt != nil {
		end = d.EndedAt.UnixMilli()
	}
	return span{d.StartedAt.UnixMilli(), end}
}

func clip(s, w span) span {
	s.from, s.to = min(max(s.from, w.from), w.to), max(min(s.to, w.to), w.from)
	s.to = max(s.to, s.from)
	return s
}

func costOf(metrics json.RawMessage) usd {
	var m struct {
		CostUSD *float64 `json:"cost_usd"`
	}
	if json.Unmarshal(metrics, &m) != nil || m.CostUSD == nil {
		return 0
	}
	return usd(*m.CostUSD*1e6 + 0.5)
}

// sweep credits each row its equal share of every elementary segment it is
// active in -- a remainder millisecond to the earliest rows -- with checks
// (the lint & test runs' union) one more sharer, whose share it returns, and
// returns the segments neither holds, split into parent commands (a guard
// run covers it) and idle / parent.
// ponytail: O(rows × boundaries); an interval tree if a run ever holds tens of thousands of rows.
func sweep(rows []row, checks, guards []span, wall span) (parent, idle []span, checkShare int64) {
	cuts := []int64{wall.from, wall.to}
	for _, r := range rows {
		cuts = append(cuts, r.iv.from, r.iv.to)
	}
	for _, g := range slices.Concat(guards, checks) {
		cuts = append(cuts, g.from, g.to)
	}
	slices.Sort(cuts)
	cuts = slices.Compact(cuts)
	var active []int
	for k := 0; k+1 < len(cuts); k++ {
		a, b := cuts[k], cuts[k+1]
		active = active[:0]
		for i, r := range rows {
			if r.iv.from <= a && b <= r.iv.to {
				active = append(active, i)
			}
		}
		checked := slices.ContainsFunc(checks, func(c span) bool { return c.from <= a && b <= c.to })
		n := int64(len(active))
		if checked {
			n++
		}
		if n > 0 {
			q, rem := (b-a)/n, (b-a)%n
			for j, i := range active {
				rows[i].share += q
				if int64(j) < rem {
					rows[i].share++
				}
			}
			if checked {
				checkShare += q
				if n-1 < rem {
					checkShare++
				}
			}
			continue
		}
		seg := span{a, b}
		if slices.ContainsFunc(guards, func(g span) bool { return g.from <= a && b <= g.to }) {
			parent = appendMerged(parent, seg)
		} else {
			idle = appendMerged(idle, seg)
		}
	}
	return parent, idle, checkShare
}

func appendMerged(ss []span, s span) []span {
	if n := len(ss); n > 0 && ss[n-1].to == s.from {
		ss[n-1].to = s.to
		return ss
	}
	return append(ss, s)
}

// countParentRuns counts the guard runs not nested in another that add
// parent-command time.
func countParentRuns(guards, parent []span) int {
	n := 0
	for i, g := range guards {
		nested := false
		for j, o := range guards {
			if i != j && o.from <= g.from && g.to <= o.to && (o != g || j < i) {
				nested = true
				break
			}
		}
		if !nested && slices.ContainsFunc(parent, func(p span) bool { return p.from < g.to && g.from < p.to }) {
			n++
		}
	}
	return n
}

func union(ss []span) []span {
	ss = slices.Clone(ss)
	slices.SortFunc(ss, func(a, b span) int { return cmp.Compare(a.from, b.from) })
	var out []span
	for _, s := range ss {
		if s.to <= s.from {
			continue
		}
		if n := len(out); n > 0 && s.from <= out[n-1].to {
			out[n-1].to = max(out[n-1].to, s.to)
			continue
		}
		out = append(out, s)
	}
	return out
}

func length(ss []span) int64 {
	var n int64
	for _, s := range ss {
		n += s.to - s.from
	}
	return n
}

// group folds rows by label, largest share first.
func group(rows []row, label func(row) string) []breakdownRow {
	idx := map[string]int{}
	var out []breakdownRow
	var spans [][]span
	for _, r := range rows {
		l := label(r)
		i, ok := idx[l]
		if !ok {
			i = len(out)
			idx[l] = i
			out = append(out, breakdownRow{Label: l})
			spans = append(spans, nil)
		}
		out[i].Rows++
		out[i].ShareMs += r.share
		out[i].Cost += r.cost
		if r.noTokens {
			out[i].NoTokens++
		}
		spans[i] = append(spans[i], r.iv)
	}
	for i := range out {
		out[i].BusyMs = length(union(spans[i]))
	}
	slices.SortStableFunc(out, func(a, b breakdownRow) int {
		return cmp.Or(cmp.Compare(b.ShareMs, a.ShareMs), cmp.Compare(a.Label, b.Label))
	})
	return out
}

// fixRound is the loop and round a row's key names, or for an in-run fix
// task's rows its Opener's, else "—".
func fixRound(r row) string {
	if m := fixRoundKey.FindString(r.d.Key); m != "" {
		return m
	}
	if m := fixRoundKey.FindString(r.opener); m != "" {
		return m
	}
	return "—"
}

// repoNames are the repository names a change's paths carry: the main
// checkout's basename of a <name>-worktrees/<change> path, else the path's
// own basename.
func repoNames(paths []string) []string {
	var out []string
	for _, p := range paths {
		name := filepath.Base(p)
		if i := strings.Index(p, "-worktrees/"); i >= 0 {
			name = filepath.Base(p[:i])
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// repoOf is the longest -<repo> suffix of key among repos, else change-wide.
func repoOf(key string, repos []string) string {
	best := changeWide
	for _, r := range repos {
		if strings.HasSuffix(key, "-"+r) && (best == changeWide || len(r) > len(best)) {
			best = r
		}
	}
	return best
}

// costPerTask splits each task-naming row's cost and time share evenly
// across the task ids it names (several only in stored rows of historical task groups), a group's marked estimated; a task
// several group keys name is labelled with the first.
func costPerTask(rows []row) []taskCost {
	idx := map[string]int{}
	out := []taskCost{}
	for _, r := range rows {
		n := int64(len(r.tasks))
		for j, id := range r.tasks {
			i, ok := idx[id]
			if !ok {
				i = len(out)
				idx[id] = i
				out = append(out, taskCost{Task: id})
			}
			c := &out[i]
			c.Rows++
			c.ShareMs += splitPart(r.share, n, j)
			c.Cost += usd(splitPart(int64(r.cost), n, j))
			c.Estimated = c.Estimated || n > 1
			if n > 1 && c.Group == "" {
				c.Group = strings.Join(r.tasks, "+")
			}
		}
	}
	slices.SortFunc(out, func(a, b taskCost) int {
		x, _ := strconv.Atoi(a.Task)
		y, _ := strconv.Atoi(b.Task)
		return cmp.Compare(x, y)
	})
	return out
}

// splitPart is the j-th of n near-equal parts of v; the parts sum to v.
func splitPart(v, n int64, j int) int64 {
	p := v / n
	if int64(j) < v%n {
		p++
	}
	return p
}

// verifyRound is the verify round a row belongs to: a visual verifier row's
// key (or a historic verify-list row's) less its repo suffix, or the round
// its task's Opener names; "" for none. Lint and test runs are guard runs and
// belong to no round.
func verifyRound(r row, repos []string) string {
	strip := func(k string) string {
		if repo := repoOf(k, repos); repo != changeWide {
			return strings.TrimSuffix(k, "-"+repo)
		}
		return k
	}
	switch {
	case r.category == "verify-list" || r.category == "visual-verifier":
		return strip(r.d.Key)
	case strings.HasPrefix(r.opener, "verify") || strings.HasPrefix(r.opener, "visual-verify"):
		return strip(r.opener)
	}
	return ""
}

func costPerVerifyRound(rows []row, repos []string) []roundCost {
	idx := map[string]int{}
	out := []roundCost{}
	for _, r := range rows {
		round := verifyRound(r, repos)
		if round == "" {
			continue
		}
		i, ok := idx[round]
		if !ok {
			i = len(out)
			idx[round] = i
			out = append(out, roundCost{Round: round})
		}
		out[i].Rows++
		out[i].ShareMs += r.share
		out[i].Cost += r.cost
	}
	return out
}

func visualShare(rows []row, wallMs int64) float64 {
	if wallMs == 0 {
		return 0
	}
	var ss []span
	for _, r := range rows {
		if r.category == "visual-verifier" || strings.HasPrefix(r.opener, "visual-verify") {
			ss = append(ss, r.iv)
		}
	}
	return float64(length(union(ss))) / float64(wallMs)
}

// lanes are the stage runs, one lane per category in the table's order
// (other:<role> after, by name), lint & test, parent commands and idle / parent.
func lanes(stages []store.StageRun, rows []row, checks, parent, idle []span, wallEnd int64) []runLane {
	iv := func(s span, class string) laneInterval {
		return laneInterval{time.UnixMilli(s.from).UTC(), time.UnixMilli(s.to).UTC(), class}
	}
	var out []runLane
	stageIdx := map[string]int{}
	for _, s := range stages {
		i, ok := stageIdx[s.Stage]
		if !ok {
			i = len(out)
			stageIdx[s.Stage] = i
			out = append(out, runLane{Label: s.Stage, Kind: "stage"})
		}
		class, end := "open", wallEnd
		if s.EndedAt != nil {
			end = s.EndedAt.UnixMilli()
			if s.Outcome != nil {
				class = *s.Outcome
			}
		}
		out[i].Intervals = append(out[i].Intervals, iv(span{s.StartedAt.UnixMilli(), end}, class))
	}
	order := func(id string) int {
		if i := slices.IndexFunc(records.Categories, func(c records.CategoryRow) bool { return c.ID == id }); i >= 0 {
			return i
		}
		return len(records.Categories)
	}
	byCat := map[string]*runLane{}
	var cats []string
	for _, r := range rows {
		l, ok := byCat[r.category]
		if !ok {
			l = &runLane{Label: r.catLabel, Kind: "category"}
			byCat[r.category] = l
			cats = append(cats, r.category)
		}
		class := r.d.Outcome
		if r.d.EndedAt == nil {
			class = "open"
		}
		l.Intervals = append(l.Intervals, iv(r.iv, class))
	}
	slices.SortFunc(cats, func(a, b string) int { return cmp.Or(cmp.Compare(order(a), order(b)), cmp.Compare(a, b)) })
	for _, c := range cats {
		out = append(out, *byCat[c])
	}
	for _, l := range []struct {
		label, kind string
		ss          []span
	}{{labelChecks, "parent", checks}, {labelParent, "parent", parent}, {labelIdle, "idle", idle}} {
		lane := runLane{Label: l.label, Kind: l.kind, Intervals: []laneInterval{}}
		for _, s := range l.ss {
			lane.Intervals = append(lane.Intervals, iv(s, l.kind))
		}
		out = append(out, lane)
	}
	return out
}

// runTimingsHandler serves the per-run route.
type runTimingsHandler struct {
	store       RunTimingsStore
	stateRoot   string
	transcripts string
	now         func() time.Time
	log         *slog.Logger
}

func (h *runTimingsHandler) get(w http.ResponseWriter, r *http.Request) {
	project, change := r.PathValue("project"), r.PathValue("change")
	out, err := h.runs(r.Context(), []store.ChangeRef{{ProjectKey: project, Name: change}})
	if err != nil {
		status, msg := mapStoreError(h.log, fmt.Sprintf("%s for %s/%s", err.what, project, change), err.err)
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusOK, out[0])
}

// agentTimeSplit sums ds' stored time splits; nil when none has one.
func agentTimeSplit(ds []records.Dispatch) *harvest.TimeSplit {
	var sum *harvest.TimeSplit
	for _, d := range ds {
		var s harvest.TimeSplit
		if d.TimeSplit == nil || json.Unmarshal(d.TimeSplit, &s) != nil {
			continue
		}
		if sum == nil {
			sum = &harvest.TimeSplit{}
		}
		sum.Add(s)
	}
	return sum
}

// idleSplit is gaps clipped to each idle segment and summed; nil without
// gaps. Idle is computed at read from the run's rows, so its split is too.
func idleSplit(gaps []harvest.Gap, idle []span) *harvest.TimeSplit {
	if len(gaps) == 0 {
		return nil
	}
	sum := &harvest.TimeSplit{}
	for _, seg := range idle {
		sum.Add(harvest.SplitGaps(gaps, time.UnixMilli(seg.from), time.UnixMilli(seg.to)))
	}
	return sum
}

// parentGaps reads the gaps of the session transcript under root of every
// distinct session the stages were marked in -- the parent session's own,
// whichever agent marked the stage -- logging and skipping one that fails
// to read; nil without a root.
// ponytail: two parent sessions overlapping in time both count; dedupe by
// interval if a change ever runs two parents at once.
func parentGaps(root string, stages []store.StageRun, log *slog.Logger) []harvest.Gap {
	if root == "" {
		return nil
	}
	var out []harvest.Gap
	seen := map[string]bool{}
	for _, s := range stages {
		if s.SessionID == nil || seen[*s.SessionID] {
			continue
		}
		seen[*s.SessionID] = true
		path, found, err := harvest.SessionTranscriptPath(root, *s.SessionID)
		var gaps []harvest.Gap
		if err == nil && found {
			gaps, err = harvest.ReadTranscriptGaps(path)
		}
		if err != nil {
			if log != nil {
				log.Warn("flowd: parent transcript unreadable, left out of the idle split", "session", *s.SessionID, "error", err)
			}
			continue
		}
		out = append(out, gaps...)
	}
	return out
}

// runError names the read that failed computing one run.
type runError struct {
	what string
	err  error
}

// runs computes each change's result from a fixed number of store reads,
// whatever the number of changes: the per-run route and the run-costs fold
// both call it, so the two never disagree.
func (h *runTimingsHandler) runs(ctx context.Context, refs []store.ChangeRef) ([]RunTimings, *runError) {
	ins, err := h.store.RunInputs(ctx, refs)
	if err != nil {
		return nil, &runError{"read the run inputs", err}
	}
	now := h.now()
	ws := make([]store.GuardWindow, len(refs))
	for i, in := range ins {
		wall, _ := wallClock(in.Stages, in.Dispatches, now)
		ws[i] = store.GuardWindow{ProjectKey: refs[i].ProjectKey, Change: refs[i].Name, From: time.UnixMilli(wall.from), To: time.UnixMilli(wall.to)}
	}
	guards, err := h.store.ChangeGuardRuns(ctx, ws)
	if err != nil {
		return nil, &runError{"read the guard runs", err}
	}
	out := make([]RunTimings, len(refs))
	for i, in := range ins {
		out[i] = h.compute(refs[i], in, guards[i], now)
	}
	return out, nil
}

// compute is one change's result from its stored rows.
func (h *runTimingsHandler) compute(ref store.ChangeRef, in store.RunInputs, guards store.ChangeGuards, now time.Time) RunTimings {
	project, change := ref.ProjectKey, ref.Name
	var roots, paths []string
	for _, s := range in.Stages {
		if s.RepoRoot != nil && !slices.Contains(roots, *s.RepoRoot) {
			roots = append(roots, *s.RepoRoot)
		}
	}
	paths = append(paths, roots...)
	for _, g := range guards.Claimed {
		paths = append(paths, g.Worktree)
	}
	saved := func(_, _, path string) ([]byte, bool) {
		b, ok := in.Files[path]
		return []byte(b), ok
	}
	openers := map[string]string{}
	b, planRead := readPlanFile(store.LiveStateRow{ProjectKey: project, Name: change, RepoRoots: roots}, change, saved)
	if planRead {
		openers = records.TaskOpeners(b)
	}
	out := computeRun(runInput{
		Dispatches: in.Dispatches, Stages: in.Stages, Guards: guards.Claimed, Unclaimed: guards.Unclaimed,
		Openers: openers, Repos: repoNames(paths),
		Findings: in.Findings, VerifyRuns: in.VerifyRuns, PlanRead: planRead,
		Journal:    h.journal(project, change),
		Departures: departures(project, change, in.Dispatches, roots, saved),
		ParentGaps: parentGaps(h.transcripts, in.Stages, h.log),
	}, now)
	out.Project, out.Change = project, change
	return out
}

// journalCount is the change's pending record writes, served as a number,
// or as "unknown" when flowd could not read the journal: a failed count is
// never reported as the clean zero.
type journalCount struct {
	n     int
	known bool
}

func (j journalCount) MarshalJSON() ([]byte, error) {
	if !j.known {
		return []byte(`"unknown"`), nil
	}
	return []byte(strconv.Itoa(j.n)), nil
}

// roundDepartures is one visual round's departures: line.
type roundDepartures struct {
	Round      string `json:"round"`
	Departures int    `json:"departures"`
}

type fixRoundCounts struct {
	Verify int `json:"verify"` // distinct N of fix-N, verify-fix-N, visual-verify-fix-N
	Panel  int `json:"panel"`
}

type severityCounts struct {
	Critical  int `json:"critical"`
	Important int `json:"important"`
	Minor     int `json:"minor"`
}

type flakyCounts struct {
	Retries int `json:"retries"`
	Runs    int `json:"runs"` // verify runs that recorded a flaky count
}

type outcomeCounts struct {
	Open    int `json:"open"`
	Aborted int `json:"aborted"`
	Blocked int `json:"blocked"`
}

type runCounts struct {
	FixRounds      metric[fixRoundCounts]    `json:"fixRounds"`
	Departures     metric[[]roundDepartures] `json:"departures"`
	Findings       metric[severityCounts]    `json:"findings"`
	FlakyRetries   metric[flakyCounts]       `json:"flakyRetries"`
	Rows           metric[outcomeCounts]     `json:"rows"`
	JournalPending metric[journalCount]      `json:"journalPending"`
}

// The counts' terms, worded as the prototype's titles.
var (
	defFixRounds  = definition{"Fix rounds", "Distinct verify fix rounds N (fix-N fixer rows, visual-verify-fix-N, historic verify-fix-N), plus panel-fix rounds.", kindDerived}
	defDepartures = definition{"Departures / visual round", "The departures: line of each visual-verify report, by round.", kindMeasured}
	defFindings   = definition{"Findings", "Recorded review findings by canonical severity.", kindMeasured}
	defFlaky      = definition{"Flaky retries", "Tests that passed only on their one retry, summed over recorded verify runs.", kindMeasured}
	defRows       = definition{"Rows open · aborted · blocked", "Dispatch rows by outcome.", kindMeasured}
	defJournal    = definition{"Journal pending", "Record writes for this change still in the local journal.", kindMeasured}
	defPerTask    = definition{"Cost per task", "Every dispatch whose key names the task (implementer, fixer, reviewer); a group key's cost is split evenly across its tasks and marked estimated.", kindDerived}
	defPerRound   = definition{"Cost per verify round", "A round's verify rows plus the in-run fix tasks whose Opener names that round, with their gated reviewers.", kindDerived}
)

// prototypeDefinitions is the Definitions panel's own list, in its order.
var prototypeDefinitions = []definition{
	{"Wall clock", "First stage begin to last stage end; now while a stage is open.", kindDerived},
	{"Agent time", "Union of dispatch rows' [begin, end) — overlap counted once. A category's time is the union of its own rows.", kindDerived},
	{"Lint & test", "The change's lint and test runs (flow-guard run-verify-list), shared like a dispatch row; no agent, no model.", kindMeasured},
	{"Parent commands", "Recorded parent-side command runs (flow-guard), union outside every dispatch and lint & test.", kindMeasured},
	{"Idle / parent", "Wall clock minus the union of dispatches, lint & test and parent commands.", kindDerived},
	{"Cost", "Priced cost_usd from harvested tokens; a row with no tokens states its reason in Data quality.", kindMeasured},
	{"Apportioned cost", "A row whose tokens were shared across overlapping inline windows and split by time.", kindEstimated},
	{"Category", "Read from the dispatch key and, for a task implementer, the task's Opener — one table; changing it re-labels history.", kindDerived},
}

func measure[T any](v T, d definition) metric[T] {
	return metric[T]{Value: v, Definition: d.Definition, Kind: d.Kind}
}

func counts(in runInput, rows []row) runCounts {
	verify, panel := map[string]bool{}, map[string]bool{}
	var oc outcomeCounts
	for _, r := range rows {
		switch fr := fixRound(r); {
		case strings.HasPrefix(fr, "panel-fix-"):
			panel[fr] = true
		case strings.HasPrefix(fr, "fix-"), strings.HasPrefix(fr, "verify-fix-"), strings.HasPrefix(fr, "visual-verify-fix-"):
			// fix-N, verify-fix-N and visual-verify-fix-N are one round N.
			verify[fr[strings.LastIndex(fr, "-")+1:]] = true
		}
		switch {
		case r.d.EndedAt == nil:
			oc.Open++
		case r.d.Outcome == "aborted":
			oc.Aborted++
		case r.d.Outcome == "blocked":
			oc.Blocked++
		}
	}
	var sev severityCounts
	for _, f := range in.Findings {
		switch strings.ToLower(f.Severity) {
		case "critical":
			sev.Critical++
		case "important":
			sev.Important++
		case "minor":
			sev.Minor++
		}
	}
	var fl flakyCounts
	for _, v := range in.VerifyRuns {
		if v.Flaky != nil {
			fl.Retries += *v.Flaky
			fl.Runs++
		}
	}
	deps := in.Departures
	if deps == nil {
		deps = []roundDepartures{}
	}
	return runCounts{
		FixRounds:      measure(fixRoundCounts{len(verify), len(panel)}, defFixRounds),
		Departures:     measure(deps, defDepartures),
		Findings:       measure(sev, defFindings),
		FlakyRetries:   measure(fl, defFlaky),
		Rows:           measure(oc, defRows),
		JournalPending: measure(in.Journal, defJournal),
	}
}

// dqItem is one gap the run still carries. Unknown marks a count flowd
// could not take, which is never reported as zero.
type dqItem struct {
	ID      string   `json:"id"`
	Label   string   `json:"label"`
	Count   int      `json:"count"`
	Unknown bool     `json:"unknown,omitempty"`
	Detail  []string `json:"detail"`
}

// unreconciledAt is the gap between the dispatch rows' cost and the stage
// runs' at which the totals stop being believable: one cent.
const unreconciledAt usd = 10_000

func dataQuality(in runInput, rows []row, dispatchCost, stageCost usd) []dqItem {
	item := func(id, label string) dqItem { return dqItem{ID: id, Label: label, Detail: []string{}} }
	add := func(it *dqItem, detail string) { it.Count++; it.Detail = append(it.Detail, detail) }
	open, superseded := item("open-stage-runs", "open stage runs"), item("superseded-stage-runs", "superseded stage runs")
	for _, s := range in.Stages {
		name := fmt.Sprintf("%s (run %d)", s.Stage, s.ID)
		if s.EndedAt == nil {
			add(&open, name)
		}
		if s.Outcome != nil && *s.Outcome == "superseded" {
			add(&superseded, name)
		}
	}
	unlinked := item("unlinked", "dispatch rows with no stage link")
	noTokens := item("no-tokens", "dispatch rows with no tokens — reason stated")
	abortedRan := item("aborted-ran", "aborted rows that ran")
	other := item("uncategorised", "uncategorised dispatch keys")
	openers := item("unreadable-openers", "task rows whose Opener could not be read")
	retimed := item("retimed", "retimed dispatch rows")
	for _, r := range rows {
		key := r.d.Key
		if r.d.StageRunID == nil {
			add(&unlinked, key)
		}
		reason := records.CostReason(r.d)
		if reason != "" {
			add(&noTokens, key+" · "+reason)
		}
		if r.d.Outcome == "aborted" && reason == "" {
			add(&abortedRan, key)
		}
		if strings.HasPrefix(r.category, "other:") {
			add(&other, key+" · "+r.category)
		}
		if r.tasks != nil && !in.PlanRead {
			add(&openers, key)
		}
		if r.d.Retimed != nil {
			add(&retimed, key)
		}
	}
	unreconciled := item("unreconciled-cost", "dispatch cost above stage cost")
	if dispatchCost-stageCost >= unreconciledAt {
		add(&unreconciled, fmt.Sprintf("dispatch rows $%.2f · stage runs $%.2f", float64(dispatchCost)/1e6, float64(stageCost)/1e6))
	}
	journal := item("journal", "record writes pending in the journal")
	journal.Count, journal.Unknown = in.Journal.n, !in.Journal.known
	unclaimed := item("unclaimed-guard-runs", "main-checkout guard runs no change claimed")
	unclaimed.Count = in.Unclaimed
	return []dqItem{open, superseded, unlinked, noTokens, abortedRan, other, openers, unreconciled, journal, retimed, unclaimed}
}

// runDefinitions lists every term the result serves once: the prototype's
// Definitions panel first, in its order, then each other metric's.
func runDefinitions(out RunTimings) []definition {
	t := out.Totals
	more := []definition{
		{"Parent session cost", t.ParentSessionCost.Definition, t.ParentSessionCost.Kind},
		{"Visual-verify loops", t.VisualVerifyShare.Definition, t.VisualVerifyShare.Kind},
	}
	more = append(more, breakdownColumns...)
	more = append(more, defFixRounds, defDepartures, defFindings, defFlaky, defRows, defJournal, defPerTask, defPerRound)
	defs := slices.Clone(prototypeDefinitions)
	for _, d := range more {
		if !slices.ContainsFunc(defs, func(e definition) bool { return e.Name == d.Name }) {
			defs = append(defs, d)
		}
	}
	return defs
}

// departuresLine is the visual verifier report's `- departures: <n>` line
// in its ## Verdict (the visual-verifier role, skills/flow/visual-verify.md).
var departuresLine = regexp.MustCompile(`(?m)^- departures:\s*(\d+)\s*$`)

// parseDepartures reads a visual verifier report's departures, false when
// the report carries no such line.
func parseDepartures(report []byte) (int, bool) {
	m := departuresLine.FindSubmatch(report)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(string(m[1]))
	return n, err == nil
}

// journal counts the change's record journal at flowd's state root, the
// path the CLI appends to (fallback.RecordJournalPath).
func (h *runTimingsHandler) journal(project, change string) journalCount {
	if h.stateRoot == "" {
		return journalCount{}
	}
	path := fallback.RecordJournalPath(h.stateRoot, project, change)
	n, err := fallback.CountJournalEntries(path)
	if err != nil {
		h.log.Warn("count the record journal", "path", path, "err", err)
		return journalCount{}
	}
	return journalCount{n: n, known: true}
}

// departures reads each visual verifier row's report: the worktree's
// .superpowers/sdd/verify-report-<key>.md first, then the saved
// reports.<repo>.verify-report-<key>.md copy. A round whose report is found
// nowhere, or carries no departures: line, is left out.
func departures(project, change string, ds []records.Dispatch, roots []string, saved savedFile) []roundDepartures {
	var out []roundDepartures
	for _, d := range ds {
		if id, _ := records.Category(d.Key, d.Role, ""); id != "visual-verifier" {
			continue
		}
		file := "verify-report-" + d.Key + ".md"
		var report []byte
		for _, root := range roots {
			for _, sdd := range []string{filepath.Join(".flow", "sdd"), filepath.Join(".superpowers", "sdd")} {
				if b, err := os.ReadFile(filepath.Join(root, sdd, file)); err == nil {
					report = b
					break
				}
			}
			if report != nil {
				break
			}
		}
		for _, repo := range repoNames(roots) {
			if report != nil || saved == nil {
				break
			}
			report, _ = saved(project, change, "reports."+repo+"."+file)
		}
		if n, ok := parseDepartures(report); ok {
			out = append(out, roundDepartures{Round: d.Key, Departures: n})
		}
	}
	return out
}
