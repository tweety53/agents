// stats.go serves GET /api/v1/stats/{view} and GET /api/v1/stage-runs. Every
// dynamic condition is built by internal/store through store.Query's
// allowlist; this file never assembles SQL.
package api

import (
	"context"
	"encoding/json"
	"errors"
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

	"github.com/tweety53/agents/stats/internal/guard/plans"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
	"github.com/tweety53/agents/stats/internal/tasksmd"
)

// boundaryConvention is carried on every response. Start-instant attribution
// matches the harvester's windows, and half-open [from, to) periods partition
// every stage run exactly once.
const boundaryConvention = "a stage run is attributed to the period containing its start instant (started_at), never its end; periods are half-open [from, to)"

// StatsStore is the store dependency the statistics endpoints need, defined
// at the consumer.
type StatsStore interface {
	LiveStateBoard(ctx context.Context, period store.Period, project, change *string) ([]store.LiveStateRow, error)
	CostPerChange(ctx context.Context, period store.Period, project, change *string) ([]store.CostPerChangeRow, error)
	StageLeaderboard(ctx context.Context, period store.Period, project *string) ([]store.StageLeaderboardRow, error)
	// StageLeaderboardProjects backs the stage-leaderboard response's projects.
	StageLeaderboardProjects(ctx context.Context, period store.Period) ([]store.ProjectSpend, error)
	// TrendFinishedChanges backs the "trend" view: every project's finished
	// changes.
	TrendFinishedChanges(ctx context.Context, period store.Period) ([]store.TrendChange, error)
	WeeklyCosts(ctx context.Context, period store.Period, project *string) ([]store.WeeklyCostPoint, error)
	// DailyCosts backs the "daily-costs" view: WeeklyCosts per 24-hour bucket from period.From.
	DailyCosts(ctx context.Context, period store.Period, project *string) ([]store.WeeklyCostPoint, error)
	// WeeklyModelEffortCosts backs the "weekly-model-effort-costs" view: the
	// request's project, no model filter.
	WeeklyModelEffortCosts(ctx context.Context, period store.Period, project *string) ([]store.WeeklyModelEffortPoint, error)
	// Reviewers backs the "reviewers" view: one row per review-panel slot's
	// dispatch and finding record within period.
	Reviewers(ctx context.Context, period store.Period, project *string, kind string) ([]store.ReviewerRow, error)
	// ReviewerProjects backs the reviewers response's projects.
	ReviewerProjects(ctx context.Context, period store.Period) ([]store.ProjectDispatches, error)
	QueryStageRuns(ctx context.Context, f store.StageRunFilter) ([]store.StageRun, int, error)
	// GuardHealth backs the flow-health view's "guard-health" rows: one
	// per guard that ran in the window and project (store/health.go).
	GuardHealth(ctx context.Context, period store.Period, project *string) ([]store.GuardHealthRow, error)
	// GuardHealthProjects backs the guard-health response's projects: the
	// flow-health view's Project chips.
	GuardHealthProjects(ctx context.Context, period store.Period) ([]store.ProjectGuardRuns, error)
	// SelfReviewFindingsPage backs GET /api/v1/stats/self-review-findings: one page, never all rows.
	SelfReviewFindingsPage(ctx context.Context, period store.Period, project *string, show, status string, limit, offset int) (store.SelfReviewPage, error)
	// ReviewDynamics backs the "review-dynamics" view.
	ReviewDynamics(ctx context.Context, period store.Period, project *string, kind string) (store.ReviewDynamics, error)
	// AllRecordedRunsUnmeasured backs statsResponse's Unmeasured. Called only
	// when Recorded is true.
	AllRecordedRunsUnmeasured(ctx context.Context, period store.Period, project *string) (bool, error)
	// projectResolver backs resolveProjectParam, which every "project" value
	// goes through before reaching the methods above.
	projectResolver
}

// var _ StatsStore = (*store.Store)(nil) verifies at compile time that the
// real store satisfies the interface this package actually depends on.
var _ StatsStore = (*store.Store)(nil)

// statsHandler serves the statistics endpoints.
type statsHandler struct {
	store  StatsStore
	logger *slog.Logger
	// changeFiles is ServerConfig.ChangeFiles' store: a finished change's saved plan.
	// Nil reads none.
	changeFiles ChangeFileStore
	// commitBase is ServerConfig.CommitBase's value: the URL a fixed self-review
	// finding's sha is appended to, or "" for no link.
	commitBase string
}

// viewName is one of the statistics views' URL slugs.
type viewName string

const (
	viewStateBoard        viewName = "state-board"
	viewCostPerChange     viewName = "cost-per-change"
	viewStageLeaderboard  viewName = "stage-leaderboard"
	viewTrend             viewName = "trend"
	viewWeeklyCosts       viewName = "weekly-costs"
	viewDailyCosts        viewName = "daily-costs"
	viewWeeklyModelEffort viewName = "weekly-model-effort-costs"
	viewReviewers         viewName = "reviewers"
	viewGuardHealth       viewName = "guard-health"
	viewReviewDynamics    viewName = "review-dynamics"
)

// knownViews is every accepted {view} path value, used both to dispatch and
// to name the accepted alternatives in an unknown-view error -- the same
// "name the field and the accepted alternatives" posture query.go's
// allowlist already takes for filter and sort fields.
var knownViews = []viewName{
	viewStateBoard, viewCostPerChange, viewStageLeaderboard, viewTrend, viewWeeklyCosts, viewDailyCosts,
	viewWeeklyModelEffort, viewReviewers,
	viewGuardHealth, viewReviewDynamics,
}

func acceptedViewNames() string {
	names := make([]string, len(knownViews))
	for i, v := range knownViews {
		names[i] = string(v)
	}
	return strings.Join(names, ", ")
}

// statsQueryParams are every query parameter the view endpoint interprets.
// Anything else is rejected with 400 naming it, never silently ignored.
var statsQueryParams = map[string]bool{
	"from": true, "to": true, "project": true, "change": true,
	// "projects=1" asks stage-leaderboard or weekly-costs for its
	// per-project spend, reviewers for its per-project dispatch count, and
	// guard-health for its per-project guard-run count;
	// each view sends it on its current-window call only.
	"projects": true,
	// "kind" splits reviewers and review-dynamics into the panel's first
	// round ("initial") and its fix-round re-runs ("rerun").
	"kind": true,
}

// acceptedStatsQueryParamNames is statsQueryParams' keys, named in the
// unrecognised-parameter error message -- kept as one literal alongside the
// map it names, rather than duplicated at each call site, so adding a
// parameter to the map cannot silently leave the error message stale.
const acceptedStatsQueryParamNames = "from, to, project, change, kind"

// statsResponse is the JSON envelope of every view: the request as served and
// the boundary convention. Recorded is false when the period lies entirely
// before the earliest recorded stage run in scope. Unmeasured means runs exist
// for the period and none carries a measurement, so a recording fault never
// reads as a quiet period; it is true only when Recorded is.
type statsResponse struct {
	View               viewName `json:"view"`
	From               string   `json:"from"`
	To                 string   `json:"to"`
	Project            *string  `json:"project,omitempty"`
	BoundaryConvention string   `json:"boundaryConvention"`
	Recorded           bool     `json:"recorded"`
	Unmeasured         bool     `json:"unmeasured"`
	Rows               any      `json:"rows"`
	Projects           any      `json:"projects,omitempty"`
}

// projectDispatchesDTO is one entry of the reviewers response's projects:
// a project's reviewer dispatch count in the window, whatever project the
// rows narrow to.
type projectDispatchesDTO struct {
	ProjectKey string `json:"projectKey"`
	Dispatches int    `json:"dispatches"`
}

// projectGuardRunsDTO is one entry of the guard-health response's projects:
// a project's guard-run count in the window, helpers excluded, whatever
// project the rows narrow to.
type projectGuardRunsDTO struct {
	ProjectKey string `json:"projectKey"`
	Runs       int    `json:"runs"`
}

// projectSpendDTO is one entry of the stage-leaderboard or weekly-costs
// response's projects:
// a project's spend in the window, whatever project the rows narrow to.
type projectSpendDTO struct {
	ProjectKey   string  `json:"projectKey"`
	TotalCostUSD float64 `json:"totalCostUsd"`
}

// parsePeriodAndProject parses "from", "to" and "project". "from" and "to"
// are both required. "project", if present, goes through resolveProjectParam.
func parsePeriodAndProject(ctx context.Context, resolver projectResolver, values map[string][]string) (store.Period, *string, error) {
	fromRaw := firstValue(values, "from")
	toRaw := firstValue(values, "to")
	if fromRaw == "" || toRaw == "" {
		return store.Period{}, nil, fmt.Errorf(`"from" and "to" are both required (RFC 3339 instants)`)
	}
	from, err := time.Parse(time.RFC3339, fromRaw)
	if err != nil {
		return store.Period{}, nil, fmt.Errorf("from: %q is not RFC 3339: %w", fromRaw, err)
	}
	to, err := time.Parse(time.RFC3339, toRaw)
	if err != nil {
		return store.Period{}, nil, fmt.Errorf("to: %q is not RFC 3339: %w", toRaw, err)
	}
	if to.Before(from) {
		return store.Period{}, nil, fmt.Errorf("to (%s) is before from (%s)", toRaw, fromRaw)
	}

	var project *string
	if p := firstValue(values, "project"); p != "" {
		resolved, err := resolveProjectParam(ctx, resolver, p)
		if err != nil {
			return store.Period{}, nil, err
		}
		project = &resolved
	}
	return store.Period{From: from, To: to}, project, nil
}

// projectKeySuffixPattern matches a project key's trailing "-" plus eight
// lowercase hex characters, which stats/web/src/lib/projectLabel.ts strips to
// derive the display name, so a value carrying it is already a key. Built from
// store.ProjectKeySuffixPattern; the TypeScript copy is the one duplicate.
var projectKeySuffixPattern = regexp.MustCompile(store.ProjectKeySuffixPattern)

func looksLikeProjectKey(value string) bool {
	return projectKeySuffixPattern.MatchString(value)
}

// projectResolver is the store dependency resolveProjectParam needs.
// ChangeStore and StatsStore both embed it.
type projectResolver interface {
	ProjectKeysByDisplayName(ctx context.Context, displayName string) ([]string, error)
}

// resolveProjectParam turns a "project" query parameter into a project key. A
// value with the key suffix is used unchanged, with no query; else one
// display-name match resolves to its key, several are refused naming every
// candidate (400), none passes through unchanged (no rows).
//
// projectResolverError wraps a store failure from that lookup, so it is a
// logged 500 with a generic body through writeParseOrStoreError, never a 400
// carrying the store's text.
type projectResolverError struct {
	err error
}

func (e *projectResolverError) Error() string { return e.err.Error() }
func (e *projectResolverError) Unwrap() error { return e.err }

// writeParseOrStoreError reports the error parsePeriodAndProject or
// resolveProjectParam returned: a *projectResolverError is unwrapped and
// routed through mapStoreError, exactly as every other store failure in
// these handlers is; anything else is the client error it already was and
// stays a 400 with its own message intact.
func writeParseOrStoreError(w http.ResponseWriter, logger *slog.Logger, action string, err error) {
	var resolverErr *projectResolverError
	if errors.As(err, &resolverErr) {
		status, msg := mapStoreError(logger, action, resolverErr.err)
		writeError(w, status, msg)
		return
	}
	writeError(w, http.StatusBadRequest, err.Error())
}

func resolveProjectParam(ctx context.Context, resolver projectResolver, value string) (string, error) {
	if value == "" || looksLikeProjectKey(value) {
		return value, nil
	}
	keys, err := resolver.ProjectKeysByDisplayName(ctx, value)
	if err != nil {
		return "", &projectResolverError{err: err}
	}
	switch len(keys) {
	case 0:
		return value, nil
	case 1:
		return keys[0], nil
	default:
		return "", fmt.Errorf("project %q matches more than one project: %s", value, strings.Join(keys, ", "))
	}
}

// parseLimit parses a "limit" query value shared by both list-shaped
// endpoints (this file's parseStageRunQuery and changes.go's
// parseStageRunFilter), rejecting a negative number.
func parseLimit(v string) (int, error) {
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("invalid limit %q: must be an integer", v)
	}
	if n < 0 {
		return 0, fmt.Errorf("invalid limit %q: must not be negative", v)
	}
	return n, nil
}

func firstValue(values map[string][]string, key string) string {
	if v := values[key]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// view serves GET /api/v1/stats/{view}.
func (h *statsHandler) view(w http.ResponseWriter, r *http.Request) {
	name := viewName(r.PathValue("view"))

	values := r.URL.Query()
	for param := range values {
		if !statsQueryParams[param] {
			writeError(w, http.StatusBadRequest, fmt.Sprintf(
				"unrecognised query parameter %q; accepted: %s", param, acceptedStatsQueryParamNames))
			return
		}
	}

	period, project, err := parsePeriodAndProject(r.Context(), h.store, values)
	if err != nil {
		writeParseOrStoreError(w, h.logger, "resolve project for "+string(name), err)
		return
	}

	// The trend view's rows are every project's finished changes, which its
	// Flow changes landed figure needs: a project restriction is refused
	// rather than silently ignored.
	if name == viewTrend && project != nil {
		writeError(w, http.StatusBadRequest, fmt.Sprintf(
			"view %q does not accept a project restriction: its rows span every project", name))
		return
	}
	// The review kind only splits the two reviewer views; elsewhere it would
	// be an inert control, so it is refused as a project restriction on the trend view is.
	switch kind := firstValue(values, "kind"); {
	case kind == "":
	case name != viewReviewers && name != viewReviewDynamics:
		writeError(w, http.StatusBadRequest, fmt.Sprintf("view %q does not accept a kind: only reviewers and review-dynamics split initial from rerun", name))
		return
	case kind != store.KindInitial && kind != store.KindRerun:
		writeError(w, http.StatusBadRequest, fmt.Sprintf("unrecognised kind %q; accepted: %s, %s", kind, store.KindInitial, store.KindRerun))
		return
	}

	recorded, err := h.recorded(r.Context(), period, project)
	if err != nil {
		status, msg := mapStoreError(h.logger, "resolve recorded period for "+string(name), err)
		writeError(w, status, msg)
		return
	}

	// Unmeasured is resolved only when Recorded is true. The flow-health view
	// counts guard runs, which carry no token measurement, so the flag would hide
	// real rows.
	var unmeasured bool
	if recorded && !isHealthView(name) {
		unmeasured, err = h.store.AllRecordedRunsUnmeasured(r.Context(), period, project)
		if err != nil {
			status, msg := mapStoreError(h.logger, "resolve unmeasured period for "+string(name), err)
			writeError(w, status, msg)
			return
		}
	}

	resp := statsResponse{
		View:               name,
		From:               period.From.UTC().Format(time.RFC3339Nano),
		To:                 period.To.UTC().Format(time.RFC3339Nano),
		Project:            project,
		BoundaryConvention: boundaryConvention,
		Recorded:           recorded,
		Unmeasured:         unmeasured,
	}

	rows, status, msg := h.rowsFor(r.Context(), name, period, project, values)
	if status != 0 {
		writeError(w, status, msg)
		return
	}
	resp.Rows = rows
	if (name == viewStageLeaderboard || name == viewWeeklyCosts) && firstValue(values, "projects") == "1" {
		spends, err := h.store.StageLeaderboardProjects(r.Context(), period)
		if err != nil {
			status, msg := mapStoreError(h.logger, "stage leaderboard projects", err)
			writeError(w, status, msg)
			return
		}
		projects := make([]projectSpendDTO, len(spends))
		for i, p := range spends {
			projects[i] = projectSpendDTO{ProjectKey: p.ProjectKey, TotalCostUSD: p.TotalCostUSD}
		}
		resp.Projects = projects
	}
	if name == viewReviewers && firstValue(values, "projects") == "1" {
		counts, err := h.store.ReviewerProjects(r.Context(), period)
		if err != nil {
			status, msg := mapStoreError(h.logger, "reviewer projects", err)
			writeError(w, status, msg)
			return
		}
		projects := make([]projectDispatchesDTO, len(counts))
		for i, p := range counts {
			projects[i] = projectDispatchesDTO{ProjectKey: p.ProjectKey, Dispatches: p.Dispatches}
		}
		resp.Projects = projects
	}
	if name == viewGuardHealth && firstValue(values, "projects") == "1" {
		counts, err := h.store.GuardHealthProjects(r.Context(), period)
		if err != nil {
			status, msg := mapStoreError(h.logger, "guard health projects", err)
			writeError(w, status, msg)
			return
		}
		projects := make([]projectGuardRunsDTO, len(counts))
		for i, p := range counts {
			projects[i] = projectGuardRunsDTO{ProjectKey: p.ProjectKey, Runs: p.Runs}
		}
		resp.Projects = projects
	}
	writeJSON(w, http.StatusOK, resp)
}

// rowsFor dispatches to the one view name names, returning either the
// view's rows (status == 0) or the status and message to report instead.
func (h *statsHandler) rowsFor(ctx context.Context, name viewName, period store.Period, project *string, values map[string][]string) (rows any, status int, msg string) {
	switch name {
	case viewStateBoard:
		// "change" scopes the board to one change, server-side: the run
		// view reads its own row and nothing else.
		var change *string
		if c := firstValue(values, "change"); c != "" {
			change = &c
		}
		board, err := h.store.LiveStateBoard(ctx, period, project, change)
		if err != nil {
			s, m := mapStoreError(h.logger, "state board", err)
			return nil, s, m
		}
		var saved savedFile
		if change != nil {
			saved = h.savedFile(ctx)
		}
		return toStateBoardDTOs(board, saved), 0, ""

	case viewCostPerChange:
		// "change" scopes the aggregate to one change in SQL: the run page's header reads one change's totals.
		var changeName *string
		if v := firstValue(values, "change"); v != "" {
			changeName = &v
		}
		cost, err := h.store.CostPerChange(ctx, period, project, changeName)
		if err != nil {
			s, m := mapStoreError(h.logger, "cost per change", err)
			return nil, s, m
		}
		return toCostPerChangeDTOs(cost), 0, ""

	case viewStageLeaderboard:
		board, err := h.store.StageLeaderboard(ctx, period, project)
		if err != nil {
			s, m := mapStoreError(h.logger, "stage leaderboard", err)
			return nil, s, m
		}
		return toStageLeaderboardDTOs(board), 0, ""

	case viewTrend:
		trend, err := h.store.TrendFinishedChanges(ctx, period)
		if err != nil {
			s, m := mapStoreError(h.logger, "trend finished changes", err)
			return nil, s, m
		}
		return toTrendDTOs(trend), 0, ""

	case viewWeeklyCosts:
		weekly, err := h.store.WeeklyCosts(ctx, period, project)
		if err != nil {
			s, m := mapStoreError(h.logger, "weekly costs", err)
			return nil, s, m
		}
		return toWeeklyCostDTOs(weekly), 0, ""

	case viewDailyCosts:
		daily, err := h.store.DailyCosts(ctx, period, project)
		if err != nil {
			s, m := mapStoreError(h.logger, "daily costs", err)
			return nil, s, m
		}
		dtos := toWeeklyCostDTOs(daily)
		for i, p := range daily { // a day is keyed by its start instant, not a UTC date
			dtos[i].Week = p.Week.UTC().Format(time.RFC3339)
		}
		return dtos, 0, ""

	case viewWeeklyModelEffort:
		points, err := h.store.WeeklyModelEffortCosts(ctx, period, project)
		if err != nil {
			s, m := mapStoreError(h.logger, "weekly model-effort costs", err)
			return nil, s, m
		}
		return toWeeklyModelEffortDTOs(points), 0, ""

	case viewReviewers:
		kind := firstValue(values, "kind")
		reviewers, err := h.store.Reviewers(ctx, period, project, kind)
		if err != nil {
			s, m := mapStoreError(h.logger, "reviewers", err)
			return nil, s, m
		}
		return toReviewerDTOs(reviewers), 0, ""

	case viewGuardHealth:
		return h.healthRows(ctx, period, project)

	case viewReviewDynamics:
		d, err := h.store.ReviewDynamics(ctx, period, project, firstValue(values, "kind"))
		if err != nil {
			s, m := mapStoreError(h.logger, "review dynamics", err)
			return nil, s, m
		}
		return toReviewDynamicsDTO(d), 0, ""

	default:
		return nil, http.StatusBadRequest, fmt.Sprintf("unrecognised view %q; accepted: %s", name, acceptedViewNames())
	}
}

// recorded reports whether telemetry existed for any part of period, scoped to
// project when given: false only when period.To is at or before the earliest
// started_at, or nothing was ever recorded. A quiet period after that is a
// measured zero. QueryStageRuns orders by started_at ascending.
func (h *statsHandler) recorded(ctx context.Context, period store.Period, project *string) (bool, error) {
	f := store.StageRunFilter{Limit: 1}
	if project != nil {
		f.ProjectKey = *project
	}
	runs, _, err := h.store.QueryStageRuns(ctx, f)
	if err != nil {
		return false, err
	}
	if len(runs) == 0 {
		return false, nil
	}
	return period.To.After(runs[0].StartedAt), nil
}

// --- view row DTOs ---
//
// No omitempty on a metric field: a nil pointer is an explicit JSON null, so
// "not measured" differs from a forgotten field and from a recorded zero.

type stateBoardRowDTO struct {
	ProjectKey  string `json:"projectKey"`
	Name        string `json:"name"`
	State       string `json:"state"`
	UpdatedAt   string `json:"updatedAt"`
	UpdatedBy   string `json:"updatedBy"`
	NextCommand string `json:"nextCommand"`

	// RunCount and CostUsd are the change's whole-life run totals (store.LiveStateRow).
	RunCount int     `json:"runCount"`
	CostUsd  float64 `json:"costUsd"`
	Cost24h  float64 `json:"cost24h"`
	Cost7d   float64 `json:"cost7d"`
	Cost30d  float64 `json:"cost30d"`

	// The open stage run, and the done-task count (store.LiveStateRow), each omitted when absent.
	CurrentStage          *string `json:"currentStage,omitempty"`
	CurrentStageStartedAt *string `json:"currentStageStartedAt,omitempty"`
	LastStage             *string `json:"lastStage,omitempty"`
	LastStageEndedAt      *string `json:"lastStageEndedAt,omitempty"`
	DoneTasks             *int    `json:"doneTasks,omitempty"`
	// Tasks is an unfinished change's plan, read from its tasks.md;
	// Subagents its running dispatches. Both omitted when empty.
	Tasks     []taskDTO              `json:"tasks,omitempty"`
	Subagents []store.ActiveDispatch `json:"subagents,omitempty"`
	// OpenStageDispatches counts the dispatches begun in the open stage.
	OpenStageDispatches int `json:"openStageDispatches,omitempty"`
	// Command is the command of the change's latest stage run, omitted without
	// one.
	Command string `json:"command,omitempty"`
	// FixRounds, ReviewerRuns and their self-review twins are the change's
	// review totals (store.LiveStateRow).
	FixRounds              int `json:"fixRounds"`
	ReviewerRuns           int `json:"reviewerRuns"`
	SelfReviewFixRounds    int `json:"selfReviewFixRounds"`
	SelfReviewReviewerRuns int `json:"selfReviewReviewerRuns"`
	PanelRuns              int `json:"panelRuns"`
	FullPanelRuns          int `json:"fullPanelRuns"`
	// Critical, Important and Minor count the change's findings by severity (store.LiveStateRow).
	Critical  int `json:"critical"`
	Important int `json:"important"`
	Minor     int `json:"minor"`
}

// nextCommandFor maps a change's state to the command that runs next: `/flow`
// at every state with a next step, "" for FINISHED. It is guidance from the
// current state; command names in stage_runs rows are history.
func nextCommandFor(s store.State) string {
	switch s {
	case store.StateStarted, store.StateInProgress:
		return "/flow"
	default:
		// FINISHED is terminal: no command comes next.
		return ""
	}
}

// taskDTO is one plan task: its number, title and done, in progress or
// pending.
type taskDTO struct {
	N     int    `json:"n"`
	Title string `json:"title"`
	State string `json:"state"`
	// Outcome, Commit and Reason are a /flow-interactive request's
	// (requestTasks), each omitted when unset.
	Outcome string `json:"outcome,omitempty"`
	Commit  string `json:"commit,omitempty"`
	Reason  string `json:"reason,omitempty"`
	// DropReason is a dropped request's stored why (requests.reason).
	DropReason string `json:"dropReason,omitempty"`
}

// requestTasks serves a change's requests as its board tasks: an ended request
// is done with its outcome, a started one in progress, a queued one pending; a
// landed request's commit is cut to seven characters. Nil without requests.
func requestTasks(reqs []records.Request) []taskDTO {
	var out []taskDTO
	for _, r := range reqs {
		t := taskDTO{N: r.N, Title: r.Title, State: "done", Outcome: r.Outcome, Commit: r.CommitSHA, Reason: r.BrainstormReason, DropReason: r.Reason}
		switch r.State {
		case "in progress":
			t.State = "in progress"
		case "queued":
			t.State = "pending"
		}
		if len(t.Commit) > 7 {
			t.Commit = t.Commit[:7]
		}
		out = append(out, t)
	}
	return out
}

// planTasks reads a change's tasks.md (readPlanFile). A finished change's plan
// is read only when saved is set (a board scoped to one change). A task is
// done when ticked or committed by an implementer (a gated task's tick waits
// on its reviewer), in progress when a running subagent works on it, else
// pending. Nil when no tasks.md is found.
func planTasks(r store.LiveStateRow, saved savedFile) []taskDTO {
	if r.State == store.StateFinished && saved == nil {
		return nil
	}
	b, ok := readPlanFile(r, saved)
	if !ok {
		return nil
	}
	var out []taskDTO
	for _, t := range tasksmd.Parse(b) {
		n, _ := strconv.Atoi(t.ID)
		state := "pending"
		switch {
		case t.Ticked || slices.Contains(r.CommittedTasks, t.ID):
			state = "done"
		case slices.ContainsFunc(r.Subagents, func(d store.ActiveDispatch) bool { return d.TaskID != nil && *d.TaskID == t.ID }):
			state = "in progress"
		}
		out = append(out, taskDTO{N: n, Title: t.Title, State: state})
	}
	return out
}

// readPlanFile is planTasks' tasks.md: the first root's live copy, else the
// copy saved in flowd at cleanup, for a finished change whose worktrees are
// gone. saved is nil where no saved copy may be read.
func readPlanFile(r store.LiveStateRow, saved savedFile) ([]byte, bool) {
	for _, root := range r.RepoRoots {
		if b, err := os.ReadFile(filepath.Join(plans.ChangeDir(filepath.Join(root, ".flow", "changes"), r.Name), "tasks.md")); err == nil {
			return b, true
		}
	}
	if saved == nil {
		return nil, false
	}
	return saved(r.ProjectKey, r.Name, "tasks.md")
}

// savedFile reads one file a change saved in flowd, false when none is.
type savedFile func(project, change, path string) ([]byte, bool)

// savedFile reads h's change files under ctx. A read failure other than
// absence is logged and read as absence: the board still renders.
func (h *statsHandler) savedFile(ctx context.Context) savedFile {
	return func(project, change, path string) ([]byte, bool) {
		if h.changeFiles == nil {
			return nil, false
		}
		body, err := h.changeFiles.GetChangeFile(ctx, project, change, path)
		if err != nil {
			if !errors.Is(err, store.ErrChangeFileNotFound) && !errors.Is(err, store.ErrChangeNotFound) {
				h.logger.Warn("read saved change file", "project", project, "change", change, "path", path, "err", err)
			}
			return nil, false
		}
		return []byte(body), true
	}
}

// toStateBoardDTOs converts the board's rows; saved is set on a board scoped
// to one change, the only one whose finished rows read their plans.
func toStateBoardDTOs(rows []store.LiveStateRow, saved savedFile) []stateBoardRowDTO {
	out := make([]stateBoardRowDTO, len(rows))
	for i, r := range rows {
		tasks := requestTasks(r.Requests)
		if tasks == nil {
			tasks = planTasks(r, saved)
		}
		command := ""
		if r.Command != nil {
			command = *r.Command
		}
		out[i] = stateBoardRowDTO{
			ProjectKey:  r.ProjectKey,
			Name:        r.Name,
			State:       string(r.State),
			UpdatedAt:   r.UpdatedAt.UTC().Format(time.RFC3339Nano),
			UpdatedBy:   r.UpdatedBy,
			NextCommand: nextCommandFor(r.State),
			RunCount:    r.RunCount,
			CostUsd:     r.CostUsd,
			Cost24h:     r.Cost24h,
			Cost7d:      r.Cost7d,
			Cost30d:     r.Cost30d,

			CurrentStage:          r.CurrentStage,
			CurrentStageStartedAt: rfc3339OrNil(r.CurrentStageStartedAt),
			LastStage:             r.LastStage,
			LastStageEndedAt:      rfc3339OrNil(r.LastStageEndedAt),
			DoneTasks:             r.DoneTasks,
			Tasks:                 tasks,
			Subagents:             r.Subagents,
			OpenStageDispatches:   r.OpenStageDispatches,
			Command:               command,

			FixRounds:              r.FixRounds,
			ReviewerRuns:           r.ReviewerRuns,
			SelfReviewFixRounds:    r.SelfReviewFixRounds,
			SelfReviewReviewerRuns: r.SelfReviewReviewerRuns,
			PanelRuns:              r.PanelRuns,
			FullPanelRuns:          r.FullPanelRuns,
			Critical:               r.Critical,
			Important:              r.Important,
			Minor:                  r.Minor,
		}
	}
	return out
}

// rfc3339OrNil formats t as the board's other timestamps are, nil when t is.
func rfc3339OrNil(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339Nano)
	return &s
}

type costPerChangeRowDTO struct {
	ProjectKey string `json:"projectKey"`
	ChangeName string `json:"changeName"`
	Command    string `json:"command"`
	Stage      string `json:"stage"`

	RunCount     int `json:"runCount"`
	MeasuredRuns int `json:"measuredRuns"`

	TotalTokensInput *int64   `json:"totalTokensInput"`
	MeanTokensInput  *float64 `json:"meanTokensInput"`
	TotalCostUSD     *float64 `json:"totalCostUsd"`
	TotalDurationMs  *int64   `json:"totalDurationMs"`

	MainTokens      *int64 `json:"mainTokens"`
	SidechainTokens *int64 `json:"sidechainTokens"`
}

func toCostPerChangeDTOs(rows []store.CostPerChangeRow) []costPerChangeRowDTO {
	out := make([]costPerChangeRowDTO, len(rows))
	for i, r := range rows {
		out[i] = costPerChangeRowDTO{
			ProjectKey:       r.ProjectKey,
			ChangeName:       r.ChangeName,
			Command:          r.Command,
			Stage:            r.Stage,
			RunCount:         r.RunCount,
			MeasuredRuns:     r.MeasuredRuns,
			TotalTokensInput: r.TotalTokensInput,
			MeanTokensInput:  r.MeanTokensInput,
			TotalCostUSD:     r.TotalCostUSD,
			TotalDurationMs:  r.TotalDurationMs,
			MainTokens:       r.MainTokens,
			SidechainTokens:  r.SidechainTokens,
		}
	}
	return out
}

type stageLeaderboardRowDTO struct {
	Command  string `json:"command"`
	Stage    string `json:"stage"`
	RunCount int    `json:"runCount"`

	MeanCostUSD   float64  `json:"meanCostUsd"`
	MedianCostUSD float64  `json:"medianCostUsd"`
	P90CostUSD    float64  `json:"p90CostUsd"`
	TotalCostUSD  float64  `json:"totalCostUsd"`
	MainCostUSD   *float64 `json:"mainCostUsd"`
	MainSharePct  *float64 `json:"mainSharePct"`
}

func toStageLeaderboardDTOs(rows []store.StageLeaderboardRow) []stageLeaderboardRowDTO {
	out := make([]stageLeaderboardRowDTO, len(rows))
	for i, r := range rows {
		out[i] = stageLeaderboardRowDTO{
			Command: r.Command, Stage: r.Stage, RunCount: r.RunCount,
			MeanCostUSD: r.MeanCostUSD, MedianCostUSD: r.MedianCostUSD, P90CostUSD: r.P90CostUSD,
			TotalCostUSD: r.TotalCostUSD, MainCostUSD: r.MainCostUSD, MainSharePct: r.MainSharePct,
		}
	}
	return out
}

// trendChangeDTO is one finished change: its Wednesday week (UTC date),
// first stage run's command, project and whole-life cost.
type trendChangeDTO struct {
	Week       string  `json:"week"`
	Command    string  `json:"command"`
	ProjectKey string  `json:"projectKey"`
	CostUSD    float64 `json:"costUsd"`
}

func toTrendDTOs(rows []store.TrendChange) []trendChangeDTO {
	out := make([]trendChangeDTO, len(rows))
	for i, r := range rows {
		out[i] = trendChangeDTO{
			Week:       r.Week.UTC().Format("2006-01-02"),
			Command:    r.Command,
			ProjectKey: r.ProjectKey,
			CostUSD:    r.CostUSD,
		}
	}
	return out
}

type weeklyCostPointDTO struct {
	Week              string   `json:"week"`
	OverallUSD        *float64 `json:"overallUsd"`
	PlanningUSD       *float64 `json:"planningUsd"`
	ImplementationUSD *float64 `json:"implementationUsd"`
	ReviewUSD         *float64 `json:"reviewUsd"`
	SelfReviewUSD     *float64 `json:"selfReviewUsd"`
	VisualVerifyUSD   *float64 `json:"visualVerifyUsd"`
	OtherUSD          *float64 `json:"otherUsd"`
}

func toWeeklyCostDTOs(points []store.WeeklyCostPoint) []weeklyCostPointDTO {
	out := make([]weeklyCostPointDTO, len(points))
	for i, p := range points {
		out[i] = weeklyCostPointDTO{
			Week:              p.Week.UTC().Format("2006-01-02"),
			OverallUSD:        p.OverallUSD,
			PlanningUSD:       p.PlanningUSD,
			ImplementationUSD: p.ImplementUSD,
			ReviewUSD:         p.ReviewUSD,
			SelfReviewUSD:     p.SelfReviewUSD,
			VisualVerifyUSD:   p.VisualVerifyUSD,
			OtherUSD:          p.OtherUSD,
		}
	}
	return out
}

type weeklyModelEffortPointDTO struct {
	Week    string  `json:"week"`
	Model   string  `json:"model"`
	Effort  string  `json:"effort"`
	CostUSD float64 `json:"costUsd"`
}

func toWeeklyModelEffortDTOs(points []store.WeeklyModelEffortPoint) []weeklyModelEffortPointDTO {
	out := make([]weeklyModelEffortPointDTO, len(points))
	for i, p := range points {
		out[i] = weeklyModelEffortPointDTO{
			Week:    p.Week.UTC().Format("2006-01-02"),
			Model:   p.Model,
			Effort:  p.Effort,
			CostUSD: p.CostUSD,
		}
	}
	return out
}

type reviewerRowDTO struct {
	Slot         string `json:"slot"`
	Experimental bool   `json:"experimental"`
	Description  string `json:"description"`

	Dispatches int `json:"dispatches"`
	Changes    int `json:"changes"`
	Critical   int `json:"critical"`
	Important  int `json:"important"`
	Minor      int `json:"minor"`

	CostUSD          float64 `json:"costUsd"`
	PricedDispatches int     `json:"pricedDispatches"`
	Withdrawn        int     `json:"withdrawn"`
}

func toReviewerDTOs(rows []store.ReviewerRow) []reviewerRowDTO {
	out := make([]reviewerRowDTO, len(rows))
	for i, r := range rows {
		out[i] = reviewerRowDTO{
			Slot: r.Slot, Experimental: r.Experimental, Description: r.Description,
			Dispatches: r.Dispatches, Changes: r.Changes,
			Critical: r.Critical, Important: r.Important, Minor: r.Minor,
			CostUSD: r.CostUSD, PricedDispatches: r.PricedDispatches, Withdrawn: r.Withdrawn,
		}
	}
	return out
}

// --- GET /api/v1/stage-runs ---

// stageRunDTO is the wire representation of a store.StageRun, matching
// changeDTO's own field-for-field style (internal/api/changes.go).
type stageRunDTO struct {
	StageRunID int64   `json:"stageRunId"`
	RepoRoot   *string `json:"repoRoot,omitempty"`
	Harness    string  `json:"harness"`
	SessionID  *string `json:"sessionId,omitempty"`
	// SessionToken is the session token the session's dispatch rows are begun under.
	SessionToken *string         `json:"sessionToken,omitempty"`
	Command      string          `json:"command"`
	Stage        string          `json:"stage"`
	Attempt      int             `json:"attempt"`
	StartedAt    string          `json:"startedAt"`
	EndedAt      *string         `json:"endedAt,omitempty"`
	Outcome      *string         `json:"outcome,omitempty"`
	Metrics      json.RawMessage `json:"metrics,omitempty"`
	// ChangeName and ProjectKey are the owning change's public identity, read
	// through the query's changes join. ChangeName is omitted for a run of no
	// change; ProjectKey falls back to the run's own project, the same COALESCE
	// the allowlist's project_key filter entry maps.
	ChangeName *string `json:"changeName,omitempty"`
	ProjectKey *string `json:"projectKey,omitempty"`
	// Request is the /flow-interactive request the run worked on, omitted for a
	// run of none.
	Request *int `json:"request,omitempty"`
}

func toStageRunDTO(r store.StageRun) stageRunDTO {
	dto := stageRunDTO{
		StageRunID:   r.ID,
		RepoRoot:     r.RepoRoot,
		Harness:      r.Harness,
		SessionID:    r.SessionID,
		SessionToken: r.SessionToken,
		Command:      r.Command,
		Stage:        r.Stage,
		Attempt:      r.Attempt,
		StartedAt:    r.StartedAt.UTC().Format(time.RFC3339Nano),
		Outcome:      r.Outcome,
		Metrics:      r.Metrics,
		ChangeName:   r.ChangeName,
		ProjectKey:   r.ProjectKey,
		Request:      r.RequestN,
	}
	if r.EndedAt != nil {
		endedAt := r.EndedAt.UTC().Format(time.RFC3339Nano)
		dto.EndedAt = &endedAt
	}
	return dto
}

type listStageRunsResponse struct {
	Total     int           `json:"total"`
	StageRuns []stageRunDTO `json:"stageRuns"`
}

// Page size for GET /api/v1/stage-runs: a request without "limit" gets
// defaultStageRunLimit rows, and none gets more than maxStageRunLimit.
const (
	defaultStageRunLimit = 50
	maxStageRunLimit     = 500
)

// listStageRuns serves GET /api/v1/stage-runs?<filters>&limit=&offset=,
// oldest first, or newest first for sort=-started_at. The equality filters
// are project (or project_key), name, command, stage and session_id, and
// open=true keeps only runs that have not ended; any other parameter but the
// ignored "q" is a 400.
func (h *statsHandler) listStageRuns(w http.ResponseWriter, r *http.Request) {
	f, err := parseStageRunFilter(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	runs, total, err := h.store.QueryStageRuns(r.Context(), f)
	if err != nil {
		status, msg := mapStoreError(h.logger, "list stage runs", err)
		writeError(w, status, msg)
		return
	}

	dtos := make([]stageRunDTO, len(runs))
	for i, run := range runs {
		dtos[i] = toStageRunDTO(run)
	}
	writeJSON(w, http.StatusOK, listStageRunsResponse{Total: total, StageRuns: dtos})
}

// parseStageRunFilter turns r's query string into a store.StageRunFilter.
func parseStageRunFilter(r *http.Request) (store.StageRunFilter, error) {
	values := r.URL.Query()
	f := store.StageRunFilter{Limit: defaultStageRunLimit}

	for param, vals := range values {
		if len(vals) == 0 || vals[0] == "" {
			continue
		}
		v := vals[0]
		switch param {
		case "project", "project_key":
			f.ProjectKey = v
		case "name":
			f.ChangeName = v
		case "command":
			f.Command = v
		case "stage":
			f.Stage = v
		case "session_id":
			f.SessionID = v
		case "open":
			if v != "true" {
				return store.StageRunFilter{}, fmt.Errorf("invalid open %q: must be true", v)
			}
			f.OpenOnly = true
		case "limit":
			n, err := parseLimit(v)
			if err != nil {
				return store.StageRunFilter{}, err
			}
			if n > 0 {
				f.Limit = min(n, maxStageRunLimit)
			}
		case "offset":
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return store.StageRunFilter{}, fmt.Errorf("invalid offset %q: must be a non-negative integer", v)
			}
			f.Offset = n
		case "sort":
			f.Newest = v == "-started_at"
		case "q":
		default:
			return store.StageRunFilter{}, fmt.Errorf("unknown parameter %q", param)
		}
	}
	return f, nil
}

type selfReviewRowDTO struct {
	ID          int64  `json:"id"`
	RecordedAt  string `json:"recordedAt"`
	Project     string `json:"project"`
	Change      string `json:"change"`
	Angle       string `json:"angle"`
	Note        string `json:"note"`
	Disposition string `json:"disposition"`
	Ref         string `json:"ref"`
	Severity    string `json:"severity"`
	// Detail is the finding's full markdown body; ReviewStatus is a suggestion's to-review, approved or declined.
	Detail       string `json:"detail"`
	ReviewStatus string `json:"reviewStatus"`
	// Reason is the operator's note on an approve or decline.
	Reason string `json:"reason"`
	// Theme and Effort are the finding's theme tag and S/M/L effort; "" when it carries none.
	Theme  string `json:"theme"`
	Effort string `json:"effort"`
	// CommitURL links a fixed finding's sha under commitBase; "" for a
	// filed, declined or noted finding, or when the daemon has no commit base.
	CommitURL string `json:"commitUrl"`
	// Kind through Recurrence are an enriched finding's decision fields; absent on an older row.
	Kind       string   `json:"kind,omitempty"`
	Impact     string   `json:"impact,omitempty"`
	Evidence   string   `json:"evidence,omitempty"`
	RootCause  string   `json:"rootCause,omitempty"`
	Proposal   string   `json:"proposal,omitempty"`
	Files      []string `json:"files,omitempty"`
	Recurrence int      `json:"recurrence,omitempty"`
}

func toSelfReviewDTOs(rows []store.SelfReviewFindingRow, commitBase string) []selfReviewRowDTO {
	out := make([]selfReviewRowDTO, len(rows))
	for i, r := range rows {
		out[i] = selfReviewRowDTO{
			ID:           r.ID,
			Severity:     r.Severity,
			Detail:       r.Detail,
			ReviewStatus: r.ReviewStatus,
			Reason:       r.Reason,
			Theme:        r.Theme,
			Effort:       r.Effort,
			RecordedAt:   r.RecordedAt.UTC().Format(time.RFC3339Nano),
			Project:      r.ProjectKey,
			Change:       r.Change,
			Angle:        r.Angle,
			Note:         r.Note,
			Disposition:  r.Disposition,
			Ref:          r.Ref,
			Kind:         r.Kind,
			Impact:       r.Impact,
			Evidence:     r.Evidence,
			RootCause:    r.RootCause,
			Proposal:     r.Proposal,
			Files:        r.Files,
			Recurrence:   r.Recurrence,
		}
		if r.Disposition == "fixed" && commitBase != "" {
			out[i].CommitURL = commitBase + "/" + r.Ref
		}
	}
	return out
}
