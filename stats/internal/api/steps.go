package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

// maxAbstractSteps caps the derived step list so harnesses with a fixed
// checklist limit (Antigravity's update_steps accepts at most 12 items)
// can mirror flowd's answer verbatim.
const maxAbstractSteps = 12

// StepDTO is one item of a change's derived abstract task list. Status uses
// the closed set pending | in_progress | done | skipped | failed so both the
// RunDetail panel and terminal harnesses render the same vocabulary.
type StepDTO struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Status  string `json:"status"`
	Detail  string `json:"detail,omitempty"`
	Dynamic bool   `json:"dynamic,omitempty"`
}

// StepsResponse is the wire shape GET /api/v1/changes/{project}/{name}/steps answers.
type StepsResponse struct {
	ProjectKey  string    `json:"projectKey"`
	Name        string    `json:"name"`
	State       string    `json:"state"`
	Interactive bool      `json:"interactive"`
	Steps       []StepDTO `json:"steps"`
}

type stepsHandler struct {
	changes     ChangeStore
	stats       StatsStore
	records     RecordStore
	changeFiles ChangeFileStore
	logger      *slog.Logger
}

func (h *stepsHandler) get(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("project")
	name := r.PathValue("name")
	if project == "" || name == "" {
		writeError(w, http.StatusBadRequest, "project and change name are required")
		return
	}

	ctx := r.Context()
	ch, err := h.changes.GetChange(ctx, project, name)
	if err != nil {
		if errors.Is(err, store.ErrChangeNotFound) {
			writeError(w, http.StatusNotFound, fmt.Sprintf("change %s/%s not found", project, name))
			return
		}
		h.logger.Error("get change for steps failed", "project", project, "change", name, "err", err)
		writeError(w, http.StatusInternalServerError, "failed to load change")
		return
	}

	stageRuns, _, err := h.stats.QueryStageRuns(ctx, store.Query{
		Filters: []store.Filter{
			{Field: "project_key", Op: store.OpEq, Value: project},
			{Field: "name", Op: store.OpEq, Value: name},
		},
		Sort:  []store.SortKey{{Field: "started_at", Desc: false}},
		Limit: store.NoLimit,
	})
	if err != nil {
		h.logger.Error("query stage runs for steps failed", "project", project, "change", name, "err", err)
		writeError(w, http.StatusInternalServerError, "failed to load stage runs")
		return
	}

	runRec, err := h.records.RunRecord(ctx, project, name)
	if err != nil && !errors.Is(err, store.ErrChangeNotFound) {
		h.logger.Error("load run record for steps failed", "project", project, "change", name, "err", err)
		writeError(w, http.StatusInternalServerError, "failed to load run record")
		return
	}

	decisions, err := h.records.ListDecisions(ctx, project, name)
	if err != nil && !errors.Is(err, store.ErrChangeNotFound) {
		h.logger.Error("list decisions for steps failed", "project", project, "change", name, "err", err)
		writeError(w, http.StatusInternalServerError, "failed to load decisions")
		return
	}

	requests, err := h.records.ListRequests(ctx, project, name)
	if err != nil && !errors.Is(err, store.ErrChangeNotFound) {
		h.logger.Error("list requests for steps failed", "project", project, "change", name, "err", err)
		writeError(w, http.StatusInternalServerError, "failed to load requests")
		return
	}

	tasks := h.loadPlanTasks(ctx, ch, runRec)

	resp := deriveSteps(stepsInput{
		Change:    ch,
		StageRuns: stageRuns,
		Run:       runRec,
		Decisions: decisions,
		Requests:  requests,
		Tasks:     tasks,
	})
	writeJSON(w, http.StatusOK, resp)
}

func (h *stepsHandler) loadPlanTasks(ctx context.Context, ch store.Change, runRec records.Run) []taskDTO {
	roots := worktreeRoots(ch)
	var committed []string
	var active []store.ActiveDispatch
	for _, d := range runRec.Dispatches {
		if d.TaskID != "" && d.CommitSHA != "" && !slices.Contains(committed, d.TaskID) {
			committed = append(committed, d.TaskID)
		}
		if d.EndedAt == nil && d.TaskID != "" {
			tid := d.TaskID
			active = append(active, store.ActiveDispatch{Role: d.Role, TaskID: &tid})
		}
	}
	row := store.LiveStateRow{
		ProjectKey:     ch.ProjectKey,
		Name:           ch.Name,
		State:          ch.State,
		RepoRoots:      roots,
		CommittedTasks: committed,
		Subagents:      active,
	}
	var saved savedFile
	if h.changeFiles != nil {
		saved = func(project, change, path string) ([]byte, bool) {
			b, err := h.changeFiles.GetChangeFile(ctx, project, change, path)
			if err != nil {
				return nil, false
			}
			return []byte(b), true
		}
	}
	return planTasks(row, saved)
}

func worktreeRoots(ch store.Change) []string {
	var roots []string
	seen := map[string]bool{}
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			roots = append(roots, p)
		}
	}
	if len(ch.Worktrees) > 0 {
		var wt map[string]any
		if json.Unmarshal(ch.Worktrees, &wt) == nil {
			keys := make([]string, 0, len(wt))
			for k := range wt {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				add(k)
			}
		}
	}
	for _, r := range ch.Repos {
		add(r.RepoRoot)
	}
	return roots
}

type stepsInput struct {
	Change    store.Change
	StageRuns []store.StageRun
	Run       records.Run
	Decisions []records.Decision
	Requests  []records.Request
	Tasks     []taskDTO
}

var (
	stepPanelKeyRE     = regexp.MustCompile(`^panel-(\d+)-`)
	stepPanelFixKeyRE  = regexp.MustCompile(`^(?:(?:panel-fix|minor-fix)-(\d+)|panel-(\d+)-minor-fix)(?:-\d+)?$`)
	stepPanelMergerRE  = regexp.MustCompile(`^panel-\d+-merger(?:-\d+)?$`)
	stepStoppedKeyRE   = regexp.MustCompile(`-stopped-\d+$`)
	stepRecommitKeyRE  = regexp.MustCompile(`^recommit-(\d+)-`)
	stepTestFixKeyRE   = regexp.MustCompile(`^test-fix-`)
	stepVisualKeyRE    = regexp.MustCompile(`^visual-verify-\d+(?:-[a-z0-9]+)?$`)
	stepVerifyFixKeyRE = regexp.MustCompile(`^(?:fix|fix-review)-(\d+)$`)
)

func deriveSteps(in stepsInput) StepsResponse {
	interactive := len(in.Requests) > 0 || slices.ContainsFunc(in.StageRuns, func(r store.StageRun) bool {
		return r.Command == "/flow-interactive"
	})
	resp := StepsResponse{
		ProjectKey:  in.Change.ProjectKey,
		Name:        in.Change.Name,
		State:       string(in.Change.State),
		Interactive: interactive,
	}
	if interactive {
		resp.Steps = capSteps(deriveInteractiveSteps(in), maxAbstractSteps)
		return resp
	}
	resp.Steps = capSteps(deriveFlowSteps(in), maxAbstractSteps)
	return resp
}

func deriveInteractiveSteps(in stepsInput) []StepDTO {
	finished := in.Change.State == store.StateFinished && !in.Change.Withdrawn
	planSt := stageStatus(in.StageRuns, "flow.plan", finished || len(in.Requests) > 0)
	if planSt == "pending" && len(in.StageRuns) == 0 {
		planSt = "in_progress"
	}
	steps := []StepDTO{{
		ID:     "session",
		Title:  "Session kickoff",
		Status: planSt,
	}}

	for _, req := range in.Requests {
		st := "done"
		detail := req.Outcome
		switch {
		case req.State == "in progress":
			st = "in_progress"
			detail = ""
		case req.State == "queued":
			st = "pending"
			detail = ""
		case req.Outcome == "dropped":
			st = "skipped"
			detail = req.Reason
		case req.Outcome == "failed":
			st = "failed"
		case req.Outcome == "landed" && len(req.CommitSHA) >= 7:
			detail = req.CommitSHA[:7]
		}
		title := fmt.Sprintf("Request %d: %s", req.N, req.Title)
		steps = append(steps, StepDTO{
			ID:      fmt.Sprintf("request-%d", req.N),
			Title:   title,
			Status:  st,
			Detail:  detail,
			Dynamic: true,
		})
	}

	srSt := stageStatus(in.StageRuns, "flow.self-review", finished)
	clSt := stageStatus(in.StageRuns, "flow.cleanup", finished)
	steps = append(steps,
		StepDTO{ID: "self-review", Title: "Self-review", Status: srSt},
		StepDTO{ID: "cleanup", Title: "Cleanup & Jira", Status: clSt},
	)
	return steps
}

func deriveFlowSteps(in stepsInput) []StepDTO {
	finished := in.Change.State == store.StateFinished && !in.Change.Withdrawn
	hasStage := func(s string) bool {
		return slices.ContainsFunc(in.StageRuns, func(r store.StageRun) bool {
			return canonicalStepStage(r.Stage) == s
		})
	}
	stageStartedAfter := func(target string) bool {
		order := []string{"flow.plan", "flow.implement", "flow.review", "flow.verify", "flow.land", "flow.self-review", "flow.cleanup"}
		idx := slices.Index(order, target)
		if idx < 0 {
			return false
		}
		for _, later := range order[idx+1:] {
			if hasStage(later) {
				return true
			}
		}
		return false
	}

	// 1. Plan & plan-check
	planPassed := finished || stageStartedAfter("flow.plan") || in.Change.State == store.StateInProgress
	planSt := stageStatus(in.StageRuns, "flow.plan", planPassed)
	if planSt == "pending" && in.Change.State == store.StateStarted && len(in.Tasks) == 0 {
		planSt = "in_progress"
	}
	planDetail := ""
	if len(in.Tasks) > 0 {
		planDetail = fmt.Sprintf("%d tasks", len(in.Tasks))
	} else if len(in.Decisions) > 0 {
		planDetail = "decided"
	}
	steps := []StepDTO{{
		ID:     "plan",
		Title:  "Plan & plan-check",
		Status: planSt,
		Detail: planDetail,
	}}

	// 2. Implement tasks
	implPassed := finished || stageStartedAfter("flow.implement") || in.Change.State == store.StateInProgress
	implSt := stageStatus(in.StageRuns, "flow.implement", implPassed)
	doneTasks := 0
	inProgTasks := 0
	for _, t := range in.Tasks {
		switch t.State {
		case "done":
			doneTasks++
		case "in progress":
			inProgTasks++
		}
	}
	implTitle := "Implement tasks"
	implDetail := ""
	if len(in.Tasks) > 0 {
		implTitle = fmt.Sprintf("Implement tasks (%d/%d)", doneTasks, len(in.Tasks))
		if inProgTasks > 0 && implSt == "pending" {
			implSt = "in_progress"
		}
		if doneTasks == len(in.Tasks) && implSt != "in_progress" && implSt != "failed" && (hasStage("flow.implement") || implPassed) {
			implSt = "done"
		}
	}
	implIdx := len(steps)
	steps = append(steps, StepDTO{
		ID:     "implement",
		Title:  implTitle,
		Status: implSt,
		Detail: implDetail,
	})

	// 3. Dynamic: Redo tasks (recommit-*)
	if redoStep, ok := deriveRedoStep(in.Run.Dispatches); ok {
		steps = append(steps, redoStep)
	}

	// 4. Dynamic: Pre-panel check fixes (test-fix-*) and visual check
	// (visual-verify-*), both of which run inside the open implement stage.
	laterActive := false
	if tfStep, ok := deriveTestFixStep(in.Run.Dispatches); ok {
		steps = append(steps, tfStep)
		laterActive = laterActive || tfStep.Status == "in_progress"
	}
	if vcStep, ok := deriveVisualCheckStep(in.Run.Dispatches, in.StageRuns); ok {
		steps = append(steps, vcStep)
		laterActive = laterActive || vcStep.Status == "in_progress"
	}
	// All tasks done and a later implement-phase step is running: that step
	// is the single active item.
	if laterActive && len(in.Tasks) > 0 && doneTasks == len(in.Tasks) && steps[implIdx].Status == "in_progress" {
		steps[implIdx].Status = "done"
	}

	// 5. Review panel (+ dynamic review fix & re-review rounds)
	reviewPassed := finished || stageStartedAfter("flow.review")
	steps = append(steps, deriveReviewSteps(in.StageRuns, in.Run, reviewPassed)...)

	// 6. Verify (& visual check)
	verifyPassed := finished || stageStartedAfter("flow.verify")
	verifySt := stageStatus(in.StageRuns, "flow.verify", verifyPassed)
	verifyTitle := "Verify & visual check"
	verifyDetail := ""
	if visualVerifySkipped(in.Decisions) {
		verifyTitle = "Verify"
		verifyDetail = "visual skipped"
	}
	steps = append(steps, StepDTO{
		ID:     "verify",
		Title:  verifyTitle,
		Status: verifySt,
		Detail: verifyDetail,
	})

	// 7. Dynamic: Verify fix loops (fix-<k> / fix-review-<k>)
	steps = append(steps, deriveVerifyFixSteps(in.Run.Dispatches)...)

	// 8. Land
	landPassed := finished || stageStartedAfter("flow.land")
	landSt := stageStatus(in.StageRuns, "flow.land", landPassed)
	landTitle := "Land"
	if in.Change.PRURL != nil && *in.Change.PRURL != "" {
		landTitle = "Land (PR)"
	}
	steps = append(steps, StepDTO{
		ID:     "land",
		Title:  landTitle,
		Status: landSt,
	})

	// 9. Self-review
	srPassed := finished || stageStartedAfter("flow.self-review")
	srSt := stageStatus(in.StageRuns, "flow.self-review", srPassed)
	steps = append(steps, StepDTO{
		ID:     "self-review",
		Title:  "Self-review",
		Status: srSt,
	})

	// 10. Cleanup & Jira
	clSt := stageStatus(in.StageRuns, "flow.cleanup", finished)
	steps = append(steps, StepDTO{
		ID:     "cleanup",
		Title:  "Cleanup & Jira",
		Status: clSt,
	})

	return steps
}

func deriveRedoStep(dispatches []records.Dispatch) (StepDTO, bool) {
	var matched []records.Dispatch
	seenTasks := map[string]bool{}
	var taskIDs []string
	for _, d := range dispatches {
		if m := stepRecommitKeyRE.FindStringSubmatch(d.Key); m != nil {
			matched = append(matched, d)
			if !seenTasks[m[1]] {
				seenTasks[m[1]] = true
				taskIDs = append(taskIDs, m[1])
			}
		}
	}
	if len(matched) == 0 {
		return StepDTO{}, false
	}
	title := "Redo tasks"
	if len(taskIDs) == 1 {
		title = "Redo task " + taskIDs[0]
	}
	return StepDTO{
		ID:      "redo",
		Title:   title,
		Status:  dispatchesStatus(matched),
		Detail:  fmt.Sprintf("%d attempts", len(matched)),
		Dynamic: true,
	}, true
}

func deriveTestFixStep(dispatches []records.Dispatch) (StepDTO, bool) {
	var matched []records.Dispatch
	for _, d := range dispatches {
		if stepTestFixKeyRE.MatchString(d.Key) {
			matched = append(matched, d)
		}
	}
	if len(matched) == 0 {
		return StepDTO{}, false
	}
	return StepDTO{
		ID:      "test-fix",
		Title:   "Fix pre-panel checks",
		Status:  dispatchesStatus(matched),
		Dynamic: true,
	}, true
}

// deriveVisualCheckStep covers the pre-panel visual verification that runs
// inside flow.implement. Dispatches started once flow.review or flow.verify
// began belong to those stages and are not counted here.
func deriveVisualCheckStep(dispatches []records.Dispatch, stageRuns []store.StageRun) (StepDTO, bool) {
	var cutoff *time.Time
	for _, r := range stageRuns {
		if c := canonicalStepStage(r.Stage); c == "flow.review" || c == "flow.verify" {
			if cutoff == nil || r.StartedAt.Before(*cutoff) {
				t := r.StartedAt
				cutoff = &t
			}
		}
	}
	var matched []records.Dispatch
	for _, d := range dispatches {
		if !stepVisualKeyRE.MatchString(d.Key) || (cutoff != nil && !d.StartedAt.Before(*cutoff)) {
			continue
		}
		matched = append(matched, d)
	}
	if len(matched) == 0 {
		return StepDTO{}, false
	}
	return StepDTO{
		ID:      "visual-check",
		Title:   "Visual check",
		Status:  dispatchesStatus(matched),
		Dynamic: true,
	}, true
}

func deriveReviewSteps(stageRuns []store.StageRun, run records.Run, reviewPassed bool) []StepDTO {
	reviewStageSt := stageStatus(stageRuns, "flow.review", reviewPassed)

	panelByRound := map[int][]records.Dispatch{}
	fixByRound := map[int][]records.Dispatch{}
	findingsByRound := map[int][]records.Finding{}
	roundSet := map[int]bool{}

	for _, d := range run.Dispatches {
		if stepStoppedKeyRE.MatchString(d.Key) {
			continue
		}
		if m := stepPanelFixKeyRE.FindStringSubmatch(d.Key); m != nil {
			rawRound := m[1]
			if rawRound == "" {
				rawRound = m[2]
			}
			r, _ := strconv.Atoi(rawRound)
			fixByRound[r] = append(fixByRound[r], d)
			roundSet[r] = true
		} else if stepPanelMergerRE.MatchString(d.Key) {
			continue
		} else if m := stepPanelKeyRE.FindStringSubmatch(d.Key); m != nil {
			r, _ := strconv.Atoi(m[1])
			panelByRound[r] = append(panelByRound[r], d)
			roundSet[r] = true
		}
	}
	for _, f := range run.Findings {
		findingsByRound[f.Round] = append(findingsByRound[f.Round], f)
		roundSet[f.Round] = true
	}

	if len(roundSet) == 0 {
		return []StepDTO{{
			ID:     "review",
			Title:  "Review panel",
			Status: reviewStageSt,
		}}
	}

	rounds := make([]int, 0, len(roundSet))
	for r := range roundSet {
		rounds = append(rounds, r)
	}
	sort.Ints(rounds)

	var out []StepDTO
	multiRound := len(rounds) > 1
	for i, r := range rounds {
		displayNum := i + 1
		panelTitle := "Review panel"
		if multiRound {
			if i == 0 {
				panelTitle = "Review panel (round 1)"
			} else {
				panelTitle = fmt.Sprintf("Re-run review panel (round %d)", displayNum)
			}
		}
		pDispatches := panelByRound[r]
		var pStatus string
		if len(pDispatches) > 0 {
			pStatus = dispatchesStatus(pDispatches)
			if reviewPassed && pStatus == "pending" {
				pStatus = "done"
			}
		} else if reviewPassed {
			pStatus = "done"
		} else {
			pStatus = reviewStageSt
		}

		fList := findingsByRound[r]
		pDetail := ""
		if len(fList) > 0 {
			pDetail = fmt.Sprintf("%d findings", len(fList))
		}
		out = append(out, StepDTO{
			ID:      fmt.Sprintf("review-%d", displayNum),
			Title:   panelTitle,
			Status:  pStatus,
			Detail:  pDetail,
			Dynamic: i > 0,
		})

		fDispatches := fixByRound[r]
		openCI := 0
		for _, f := range fList {
			if strings.EqualFold(f.Status, "open") && (strings.EqualFold(f.Severity, "Critical") || strings.EqualFold(f.Severity, "Important")) {
				openCI++
			}
		}
		if len(fDispatches) > 0 || openCI > 0 {
			var fStatus string
			if len(fDispatches) > 0 {
				fStatus = dispatchesStatus(fDispatches)
				if fStatus == "done" && openCI > 0 && !reviewPassed {
					fStatus = "in_progress"
				}
			} else if reviewPassed {
				fStatus = "done"
			} else {
				fStatus = "pending"
			}
			fTitle := fmt.Sprintf("Fix review findings (round %d)", displayNum)
			fDetail := ""
			if openCI > 0 {
				fDetail = fmt.Sprintf("%d open", openCI)
			}
			out = append(out, StepDTO{
				ID:      fmt.Sprintf("review-fix-%d", displayNum),
				Title:   fTitle,
				Status:  fStatus,
				Detail:  fDetail,
				Dynamic: true,
			})
		}
	}
	return out
}

func deriveVerifyFixSteps(dispatches []records.Dispatch) []StepDTO {
	byRound := map[int][]records.Dispatch{}
	for _, d := range dispatches {
		if m := stepVerifyFixKeyRE.FindStringSubmatch(d.Key); m != nil {
			k, _ := strconv.Atoi(m[1])
			byRound[k] = append(byRound[k], d)
		}
	}
	if len(byRound) == 0 {
		return nil
	}
	ks := make([]int, 0, len(byRound))
	for k := range byRound {
		ks = append(ks, k)
	}
	sort.Ints(ks)
	out := make([]StepDTO, 0, len(ks))
	for _, k := range ks {
		out = append(out, StepDTO{
			ID:      fmt.Sprintf("fix-%d", k),
			Title:   fmt.Sprintf("Fix loop (fix-%d)", k),
			Status:  dispatchesStatus(byRound[k]),
			Dynamic: true,
		})
	}
	return out
}

func dispatchesStatus(ds []records.Dispatch) string {
	var live []records.Dispatch
	for _, d := range ds {
		if stepStoppedKeyRE.MatchString(d.Key) {
			continue
		}
		live = append(live, d)
	}
	if len(live) == 0 {
		return "pending"
	}
	for _, d := range live {
		if d.EndedAt == nil {
			return "in_progress"
		}
	}
	for _, d := range live {
		switch strings.ToLower(d.Outcome) {
		case "failed", "blocked", "aborted", "timed-out", "cancelled", "stopped":
			return "failed"
		}
	}
	return "done"
}

func stageStatus(runs []store.StageRun, canonical string, passed bool) string {
	var matched []store.StageRun
	for _, r := range runs {
		if canonicalStepStage(r.Stage) == canonical {
			matched = append(matched, r)
		}
	}
	if len(matched) == 0 {
		if passed {
			return "done"
		}
		return "pending"
	}
	for _, r := range matched {
		if r.EndedAt == nil {
			return "in_progress"
		}
	}
	last := matched[len(matched)-1]
	outcome := ""
	if last.Outcome != nil {
		outcome = strings.ToLower(*last.Outcome)
	}
	switch outcome {
	case "completed":
		return "done"
	case "failed", "aborted":
		return "failed"
	case "stopped", "abandoned":
		if passed {
			return "done"
		}
		return "failed"
	}
	return "done"
}

func visualVerifySkipped(decisions []records.Decision) bool {
	if len(decisions) == 0 {
		return false
	}
	// ListDecisions returns newest-first (decisions[0] is the latest).
	latest := decisions[0]
	var body struct {
		Visual struct {
			Verify string `json:"verify"`
		} `json:"visual"`
	}
	if json.Unmarshal(latest.Decision, &body) == nil && strings.EqualFold(body.Visual.Verify, "skipped") {
		return true
	}
	return false
}

// canonicalStepStage normalizes historical retired stage names to the slim
// pipeline stages (matching stats/web/src/lib/phase.ts).
func canonicalStepStage(stage string) string {
	switch stage {
	case "plan.session", "flow.design-approval", "flow.plan-review", "flow.kickoff", "flow.brainstorm", "flow.create-artifacts", "flow.writing-plans", "flow.decide":
		return "flow.plan"
	case "flow.load-context", "flow.isolate-workspace", "flow.document-fix", "flow.pipeline-fix", "flow.sdd-tdd":
		return "flow.implement"
	case "flow.review-panel":
		return "flow.review"
	case "flow.visual-verify", "flow.stage-diff", "flow.run-instructions", "flow.write-in-progress":
		return "flow.verify"
	case "flow.preflight", "flow.unfinished-work-gate", "flow.landing-question", "flow.preserve-sessions", "flow.commit-two", "flow.landing-routes", "flow.commit-archive":
		return "flow.land"
	case "flow.verify-merge", "flow.write-finished", "flow.refresh-main-checkout", "flow.verify-cleanup":
		return "flow.cleanup"
	default:
		return stage
	}
}

// capSteps bounds the list to limit items without reordering or truncating
// active/failed/upcoming tail steps. It folds contiguous runs of completed
// dynamic items first, then contiguous runs of any completed/skipped steps.
func capSteps(steps []StepDTO, limit int) []StepDTO {
	if len(steps) <= limit {
		return steps
	}
	isDone := func(s StepDTO) bool {
		return s.Status == "done" || s.Status == "skipped"
	}
	foldSeq := 0
	foldContiguous := func(in []StepDTO, match func(StepDTO) bool, idPrefix, label string) []StepDTO {
		for len(in) > limit {
			bestStart, bestLen := -1, 0
			for i := 0; i < len(in); {
				if !match(in[i]) {
					i++
					continue
				}
				j := i
				for j < len(in) && match(in[j]) {
					j++
				}
				if j-i > bestLen {
					bestStart, bestLen = i, j-i
				}
				i = j
			}
			if bestLen < 2 {
				break
			}
			needDrop := len(in) - limit + 1
			if needDrop > bestLen {
				needDrop = bestLen
			}
			foldSeq++
			id := idPrefix
			if foldSeq > 1 {
				id = fmt.Sprintf("%s-%d", idPrefix, foldSeq)
			}
			summary := StepDTO{
				ID:      id,
				Title:   fmt.Sprintf("%s (%d done)", label, needDrop),
				Status:  "done",
				Dynamic: in[bestStart].Dynamic,
			}
			next := make([]StepDTO, 0, len(in)-needDrop+1)
			next = append(next, in[:bestStart]...)
			next = append(next, summary)
			next = append(next, in[bestStart+needDrop:]...)
			in = next
		}
		return in
	}

	steps = foldContiguous(steps, func(s StepDTO) bool { return s.Dynamic && isDone(s) && !strings.HasPrefix(s.ID, "prior-") }, "prior-dynamic", "Prior rounds/requests")
	steps = foldContiguous(steps, func(s StepDTO) bool { return isDone(s) && !strings.HasPrefix(s.ID, "prior-") }, "prior-steps", "Prior steps")
	if len(steps) > limit {
		// Last resort: keep the tail (active/upcoming) rather than dropping land/cleanup.
		drop := len(steps) - limit + 1
		out := make([]StepDTO, 0, limit)
		out = append(out, StepDTO{
			ID:     "prior-steps-tail",
			Title:  fmt.Sprintf("Prior steps (%d)", drop),
			Status: "done",
		})
		out = append(out, steps[drop:]...)
		steps = out
	}
	return steps
}
