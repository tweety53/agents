package api

// runs.go serves GET /api/v1/runs/{project}/{change}: everything the run page
// polls, in one response. Each source is read once -- a fixed number of store
// reads whatever the change holds -- and the cost attribution, step list and
// run timings are computed from those rows. Only the change, its stage runs,
// cost totals and run record fail the request; any other read failing leaves
// its section empty, logged and named in degraded. Parent transcripts are re-parsed only when
// they change (transcriptGaps).

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

const selfReviewPrefix = "self-review-"

// RunStore is what the run route reads.
type RunStore interface {
	GetChange(ctx context.Context, projectKey, name string) (store.Change, error)
	FindChangesByName(ctx context.Context, name string) ([]store.Change, error)
	QueryStageRuns(ctx context.Context, f store.StageRunFilter) ([]store.StageRun, int, error)
	CostPerChange(ctx context.Context, period store.Period, project, change *string) ([]store.CostPerChangeRow, error)
	LiveStateBoard(ctx context.Context, period store.Period, project, change *string) ([]store.LiveStateRow, error)
	RunRecord(ctx context.Context, projectKey, change string) (records.Run, error)
	ChangeHeadless(ctx context.Context, projectKey, change string) ([]store.HeadlessRow, error)
	ListDecisions(ctx context.Context, projectKey, change string) ([]records.Decision, error)
	ListRequests(ctx context.Context, projectKey, change string) ([]records.Request, error)
	ListSelfReviewFindings(ctx context.Context, projectKey, change string) ([]records.SelfReviewFinding, error)
	RolePairs(ctx context.Context) (map[string]store.RolePolicy, error)
	RunFiles(ctx context.Context, projectKey, change string) (map[string]string, error)
	ChangeGuardRuns(ctx context.Context, ws []store.GuardWindow) ([]store.ChangeGuards, error)
}

var _ RunStore = (*store.Store)(nil)

type runDTO struct {
	StageRuns []stageRunDTO `json:"stageRuns"`
	Summary   runSummary    `json:"summary"`
	// StateBoard is null while the board does not carry the change.
	StateBoard *stateBoardRowDTO           `json:"stateBoard"`
	Decisions  []records.Decision          `json:"decisions"`
	Steps      []StepDTO                   `json:"steps"`
	Dispatches []records.Dispatch          `json:"dispatches"`
	Headless   []store.HeadlessRow         `json:"headless"`
	Findings   []records.SelfReviewFinding `json:"findings"`
	// SelfReviewRun is the self-review-<change> sub-change's rows, absent
	// when there is none.
	SelfReviewRun *subRunDTO `json:"selfReviewRun,omitempty"`
	Costs         runCosts   `json:"costs"`
	Timings       RunTimings `json:"timings"`
	// Degraded names each secondary read that failed and left its section
	// empty, so the client keeps polling a finished change until none is.
	Degraded []string `json:"degraded"`
}

type subRunDTO struct {
	Project    string                      `json:"project"`
	Name       string                      `json:"name"`
	StageRuns  []stageRunDTO               `json:"stageRuns"`
	Dispatches []records.Dispatch          `json:"dispatches"`
	Findings   []records.SelfReviewFinding `json:"findings"`
}

// subRun is a sub-change's stored rows.
type subRun struct {
	project, name string
	runs          []store.StageRun
	dispatches    []records.Dispatch
	findings      []records.SelfReviewFinding
	finishedAt    time.Time
}

type runHandler struct {
	store       RunStore
	transcripts string
	now         func() time.Time
	log         *slog.Logger
	// gaps caches parent transcripts' gaps across polls.
	gaps transcriptGaps
}

func (h *runHandler) get(w http.ResponseWriter, r *http.Request) {
	project, change := r.PathValue("project"), r.PathValue("change")
	out, err := h.run(r.Context(), project, change)
	if err != nil {
		status, msg := mapStoreError(h.log, fmt.Sprintf("read the run for %s/%s", project, change), err)
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *runHandler) run(ctx context.Context, project, change string) (runDTO, error) {
	var none runDTO
	now := h.now()
	ch, err := h.store.GetChange(ctx, project, change)
	if err != nil {
		return none, err
	}
	runs, _, err := h.store.QueryStageRuns(ctx, store.StageRunFilter{ProjectKey: project, ChangeName: change})
	if err != nil {
		return none, err
	}
	epoch := time.Unix(0, 0)
	totals, err := h.store.CostPerChange(ctx, store.Period{From: epoch, To: now}, &project, &change)
	if err != nil {
		return none, err
	}
	record, err := h.store.RunRecord(ctx, project, change)
	if err != nil {
		return none, err
	}
	// The rest are secondary: one failing leaves its section empty, logged,
	// rather than failing the page.
	key := project + "/" + change
	degraded := []string{}
	// The period is half-open: ending a day past now keeps a change updated
	// at this very instant in it.
	board, err := h.store.LiveStateBoard(ctx, store.Period{From: epoch, To: now.Add(24 * time.Hour)}, &project, &change)
	secondary(h, &degraded, &board, err, "state board", key)
	headless, err := h.store.ChangeHeadless(ctx, project, change)
	secondary(h, &degraded, &headless, err, "headless", key)
	decisions, err := h.store.ListDecisions(ctx, project, change)
	secondary(h, &degraded, &decisions, err, "decisions", key)
	requests, err := h.store.ListRequests(ctx, project, change)
	secondary(h, &degraded, &requests, err, "requests", key)
	findings, err := h.store.ListSelfReviewFindings(ctx, project, change)
	secondary(h, &degraded, &findings, err, "self-review findings", key)
	files, err := h.store.RunFiles(ctx, project, change)
	secondary(h, &degraded, &files, err, "saved files", key)
	rolePairs, err := h.store.RolePairs(ctx)
	secondary(h, &degraded, &rolePairs, err, "role pairs", key)
	sub, err := h.subRun(ctx, change)
	secondary(h, &degraded, &sub, err, "self-review sub-run", key)
	if ch.State == store.StateFinished {
		// A finished change has nothing running: whatever main or its
		// self-review left open is closed at its finish.
		runs, record.Dispatches = closeOpenRows(runs, record.Dispatches, ch.UpdatedAt)
		if sub != nil {
			sub.close()
		}
	}
	timings := h.timings(ctx, store.ChangeRef{ProjectKey: project, Name: change}, worktreeRoots(ch), record, runs, files, now, &degraded)

	saved := savedOf(change, files)
	var row *stateBoardRowDTO
	if i := slices.IndexFunc(board, func(b store.LiveStateRow) bool { return b.Name == change }); i >= 0 {
		row = &toStateBoardDTOs(board[i:i+1], saved)[0]
	}
	steps := deriveSteps(stepsInput{
		Change: ch, StageRuns: runs, Run: record, Decisions: decisions, Requests: requests,
		Tasks: loadPlanTasks(ch, record, saved),
	}).Steps

	policy := make(map[string][]string, len(rolePairs))
	for role, p := range rolePairs {
		policy[role] = p.Base
	}
	in := runCostInput{change: change, runs: runs, dispatches: record.Dispatches, headless: headless, policy: policy}
	var subDTO *subRunDTO
	if sub != nil {
		in.subRuns, in.subDispatches = sub.runs, sub.dispatches
		subDTO = &subRunDTO{
			Project: sub.project, Name: sub.name,
			StageRuns: toStageRunDTOs(sub.runs), Dispatches: nonNil(sub.dispatches), Findings: nonNil(sub.findings),
		}
	}
	return runDTO{
		StageRuns: toStageRunDTOs(runs), Summary: summarizeCosts(totals), StateBoard: row,
		Decisions: nonNil(decisions), Steps: steps, Dispatches: nonNil(record.Dispatches),
		Headless: nonNil(headless), Findings: nonNil(findings), SelfReviewRun: subDTO,
		Costs: attributeRunCosts(in), Timings: timings, Degraded: degraded,
	}, nil
}

// savedOf serves change's already-read saved files to the plan readers;
// any other change has none here.
func savedOf(change string, files map[string]string) savedFile {
	return func(_, name, path string) ([]byte, bool) {
		b, ok := files[path]
		return []byte(b), ok && name == change
	}
}

// subRun reads change's self-review sub-change, nil when there is none or
// change is itself one.
func (h *runHandler) subRun(ctx context.Context, change string) (*subRun, error) {
	if strings.HasPrefix(change, selfReviewPrefix) {
		return nil, nil
	}
	found, err := h.store.FindChangesByName(ctx, selfReviewPrefix+change)
	if err != nil || len(found) == 0 {
		return nil, err
	}
	out := &subRun{project: found[0].ProjectKey, name: found[0].Name}
	record, err := h.store.RunRecord(ctx, out.project, out.name)
	if err != nil {
		return nil, err
	}
	out.dispatches = record.Dispatches
	if out.runs, _, err = h.store.QueryStageRuns(ctx, store.StageRunFilter{ProjectKey: out.project, ChangeName: out.name}); err != nil {
		return nil, err
	}
	if out.findings, err = h.store.ListSelfReviewFindings(ctx, out.project, out.name); err != nil {
		return nil, err
	}
	out.finishedAt = found[0].UpdatedAt
	return out, nil
}

// close ends every run and dispatch still open at the sub-change's finish.
func (s *subRun) close() {
	s.runs, s.dispatches = closeOpenRows(s.runs, s.dispatches, s.finishedAt)
}

// closeOpenRows returns clones of runs and dispatches with any nil EndedAt set to
// at, clamped to each row's StartedAt so closed intervals never invert.
func closeOpenRows(runs []store.StageRun, dispatches []records.Dispatch, at time.Time) ([]store.StageRun, []records.Dispatch) {
	runs = slices.Clone(runs)
	for i := range runs {
		if runs[i].EndedAt == nil {
			end := at
			if end.Before(runs[i].StartedAt) {
				end = runs[i].StartedAt
			}
			runs[i].EndedAt = &end
		}
	}
	dispatches = slices.Clone(dispatches)
	for i := range dispatches {
		if dispatches[i].EndedAt == nil {
			end := at
			if end.Before(dispatches[i].StartedAt) {
				end = dispatches[i].StartedAt
			}
			dispatches[i].EndedAt = &end
		}
	}
	return runs, dispatches
}

// timings is computeRun over the rows the run route already read; a failed
// guard-run read leaves the guards out, logged.
func (h *runHandler) timings(ctx context.Context, ref store.ChangeRef, roots []string, record records.Run, runs []store.StageRun, files map[string]string, now time.Time, degraded *[]string) RunTimings {
	// The per-run computation reads stage runs in id order (timings ties break on it).
	stages := slices.Clone(runs)
	slices.SortStableFunc(stages, func(a, b store.StageRun) int { return cmp.Compare(a.ID, b.ID) })
	in := store.RunInputs{Dispatches: record.Dispatches, Findings: record.Findings, Stages: stages, Files: files}
	wall, _ := wallClock(in.Stages, in.Dispatches, now)
	var guards store.ChangeGuards
	gs, err := h.store.ChangeGuardRuns(ctx, []store.GuardWindow{{ProjectKey: ref.ProjectKey, Change: ref.Name, From: time.UnixMilli(wall.from), To: time.UnixMilli(wall.to)}})
	if secondary(h, degraded, &gs, err, "guard runs", ref.ProjectKey+"/"+ref.Name); len(gs) > 0 {
		guards = gs[0]
	}
	return computeTimings(ref, roots, in, guards, parentGaps(h.transcripts, in.Stages, &h.gaps, h.log), now)
}

// secondary leaves a secondary read's value as read, or logs its failure,
// adds it to degraded and zeroes *v so its section shows empty.
func secondary[T any](h *runHandler, degraded *[]string, v *T, err error, what, key string) {
	if err != nil {
		*degraded = append(*degraded, what)
		h.log.Warn("flowd: run page section left empty", "read", what, "change", key, "error", err)
		var zero T
		*v = zero
	}
}

func toStageRunDTOs(runs []store.StageRun) []stageRunDTO {
	out := make([]stageRunDTO, len(runs))
	for i, r := range runs {
		out[i] = toStageRunDTO(r)
	}
	return out
}

// nonNil serves an empty list as [], never null.
func nonNil[T any](xs []T) []T {
	if xs == nil {
		return []T{}
	}
	return xs
}
