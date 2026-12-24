package api

// runs.go serves GET /api/v1/runs/{project}/{change}: everything the run page
// polls, in one response. Each source is read once -- a fixed number of store
// reads whatever the change holds -- and the cost attribution and step list
// are computed from those rows. Only the change, its stage runs, cost totals
// and run record fail the request; any other read failing leaves its section
// empty, logged and named in degraded.

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

// RunStore is what the run route reads.
type RunStore interface {
	GetChange(ctx context.Context, projectKey, name string) (store.Change, error)
	QueryStageRuns(ctx context.Context, f store.StageRunFilter) ([]store.StageRun, int, error)
	CostPerChange(ctx context.Context, period store.Period, project, change *string) ([]store.CostPerChangeRow, error)
	LiveStateBoard(ctx context.Context, period store.Period, project, change *string) ([]store.LiveStateRow, error)
	RunRecord(ctx context.Context, projectKey, change string) (records.Run, error)
	ChangeHeadless(ctx context.Context, projectKey, change string) ([]store.HeadlessRow, error)
	ListDecisions(ctx context.Context, projectKey, change string) ([]records.Decision, error)
	ListRequests(ctx context.Context, projectKey, change string) ([]records.Request, error)
	ListSelfReviewFindings(ctx context.Context, projectKey, change string) ([]records.SelfReviewFinding, error)
	RunFiles(ctx context.Context, projectKey, change string) (map[string]string, error)
}

var _ RunStore = (*store.Store)(nil)

type runDTO struct {
	StageRuns []stageRunDTO `json:"stageRuns"`
	Summary   runSummary    `json:"summary"`
	// StateBoard is null while the board does not carry the change.
	StateBoard *stateBoardRowDTO           `json:"stateBoard"`
	Decisions  []records.Decision          `json:"decisions"`
	Steps      []StepDTO                   `json:"steps"`
	Dispatches []dispatchDTO               `json:"dispatches"`
	Headless   []store.HeadlessRow         `json:"headless"`
	Findings   []records.SelfReviewFinding `json:"findings"`
	Costs      runCosts                    `json:"costs"`
	// Degraded names each secondary read that failed and left its section
	// empty, so the client keeps polling a finished change until none is.
	Degraded []string `json:"degraded"`
}

type runHandler struct {
	store RunStore
	now   func() time.Time
	log   *slog.Logger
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
	if ch.State == store.StateFinished {
		// A finished change has nothing running: whatever was
		// left open is closed at its finish.
		runs, record.Dispatches = closeOpenRows(runs, record.Dispatches, ch.UpdatedAt)
	}

	saved := savedOf(change, files)
	var row *stateBoardRowDTO
	if i := slices.IndexFunc(board, func(b store.LiveStateRow) bool { return b.Name == change }); i >= 0 {
		row = &toStateBoardDTOs(board[i:i+1], saved)[0]
	}
	steps := deriveSteps(stepsInput{
		Change: ch, StageRuns: runs, Run: record, Decisions: decisions, Requests: requests,
		Tasks: loadPlanTasks(ch, record, saved),
	})

	return runDTO{
		StageRuns: toStageRunDTOs(runs), Summary: summarizeCosts(totals), StateBoard: row,
		Decisions: nonNil(decisions), Steps: steps, Dispatches: toDispatchDTOs(record.Dispatches),
		Headless: nonNil(headless), Findings: nonNil(findings),
		Costs:    attributeRunCosts(runCostInput{runs: runs, dispatches: record.Dispatches, headless: headless}),
		Degraded: degraded,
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
