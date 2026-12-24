package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/stages"
	"github.com/tweety53/agents/stats/internal/store"
)

// StageStore is the store dependency the stage-mark endpoints need, defined
// at the consumer. PutChange is here only to bootstrap the synthetic change
// row a mark for an unknown change is stored against.
type StageStore interface {
	BeginStage(ctx context.Context, in store.BeginStageInput) (store.StageRun, error)
	EndStage(ctx context.Context, stageRunID int64, endedAt time.Time, outcome string) error
	MergeMetrics(ctx context.Context, stageRunID int64, patch json.RawMessage) error
	QueryStageRuns(ctx context.Context, f store.StageRunFilter) ([]store.StageRun, int, error)
	PutChange(ctx context.Context, c store.Change) error
	// FindChangesByName backs ChangeProject: a mark sent from another
	// project's checkout lands on the change's own row.
	FindChangesByName(ctx context.Context, name string) ([]store.Change, error)
}

// var _ StageStore = (*store.Store)(nil) verifies at compile time that the
// real store satisfies the interface this package actually depends on.
var _ StageStore = (*store.Store)(nil)

// stageHandler serves the two stage-mark endpoints. Both are thin: they
// decode the wire request, build a typed mark, and hand it to
// ApplyBeginStageMark/ApplyEndStageMark, which hold the actual begin/end
// logic.
type stageHandler struct {
	store  StageStore
	logger *slog.Logger
}

// stageBeginRequest is the wire shape POST /api/v1/stages/begin accepts,
// matching internal/client.BeginStageRequest's JSON field for field.
type stageBeginRequest struct {
	ProjectKey       string  `json:"projectKey"`
	MainCheckoutPath string  `json:"mainCheckoutPath,omitempty"`
	ChangeName       string  `json:"changeName"`
	RepoRoot         *string `json:"repoRoot,omitempty"`
	Harness          string  `json:"harness"`
	SessionID        *string `json:"sessionId,omitempty"`
	// SessionToken is the literal, unique correlator `stage begin` wrote into its
	// own command text, required so a later harvest cycle can find it in a
	// transcript.
	SessionToken string `json:"sessionToken"`
	Command      string `json:"command"`
	Stage        string `json:"stage"`
	StartedAt    string `json:"startedAt"`
	// Request tags the run with the /flow-interactive request it works on,
	// refused with any other command (ApplyBeginStageMark).
	Request *int `json:"request,omitempty"`
}

// stageEndRequest is the wire shape POST /api/v1/stages/end accepts. It
// carries no stage run id: the daemon resolves the open run itself.
type stageEndRequest struct {
	ProjectKey string          `json:"projectKey"`
	ChangeName string          `json:"changeName"`
	Command    string          `json:"command"`
	Stage      string          `json:"stage"`
	EndedAt    string          `json:"endedAt"`
	Outcome    string          `json:"outcome"`
	Metrics    json.RawMessage `json:"metrics,omitempty"`
	// SessionToken is the ending caller's token: the open run begun under
	// it is the one closed (findOpenStageRun).
	SessionToken string `json:"sessionToken,omitempty"`
	// Request, when set, limits the close to that /flow-interactive
	// request's open run (findOpenStageRun).
	Request *int `json:"request,omitempty"`
}

// stageRunResponse is the wire shape both endpoints answer with on
// success: the stage run's identity, which a caller (a future harvester,
// an operator re-running `stage end`) can use to address it.
type stageRunResponse struct {
	StageRunID int64 `json:"stageRunId"`
	Attempt    int   `json:"attempt"`
	// Superseded, on a begin success only, names the still-open runs the begin
	// closed as superseded, so the CLI can warn at write time; an end never sets
	// it.
	Superseded []supersededRunJSON `json:"superseded,omitempty"`
}

// supersededRunJSON is the wire shape of one superseded run of the begin
// response: the store's SupersededRun restated for the wire.
type supersededRunJSON struct {
	ID      int64  `json:"id"`
	Command string `json:"command"`
	Stage   string `json:"stage"`
	Attempt int    `json:"attempt"`
}

// supersededRunJSONList converts the store's closed-run list into its wire
// shape; nil stays nil so an ordinary begin carries no "superseded" key.
func supersededRunJSONList(runs []store.SupersededRun) []supersededRunJSON {
	if len(runs) == 0 {
		return nil
	}
	out := make([]supersededRunJSON, 0, len(runs))
	for _, r := range runs {
		out = append(out, supersededRunJSON{ID: r.ID, Command: r.Command, Stage: r.Stage, Attempt: r.Attempt})
	}
	return out
}

// StageMarkResult is the identity ApplyBeginStageMark/ApplyEndStageMark
// return on success, rendered as the HTTP wire response
// (stageRunResponse).
type StageMarkResult struct {
	StageRunID int64
	Attempt    int
	// Superseded, on a begin, names the still-open runs the begin closed
	// as superseded (store.BeginStage); always empty on an end.
	Superseded []store.SupersededRun
}

// BeginStageMark is the typed, transport-agnostic shape of a begin mark:
// what the HTTP handler decodes from stageBeginRequest before calling
// ApplyBeginStageMark.
type BeginStageMark struct {
	ProjectKey       string
	MainCheckoutPath string
	ChangeName       string
	RepoRoot         *string
	Harness          string
	SessionID        *string
	// SessionToken is the literal correlator `stage begin` recorded;
	// ApplyBeginStageMark validates its shape before it reaches the store.
	SessionToken string
	Command      string
	Stage        string
	StartedAt    time.Time
	// Request is the /flow-interactive request the run works on.
	Request *int
}

// EndStageMark is the typed, transport-agnostic shape of an end mark.
type EndStageMark struct {
	ProjectKey string
	ChangeName string
	Command    string
	Stage      string
	EndedAt    time.Time
	Outcome    string
	Metrics    json.RawMessage
	// SessionToken, when set, picks the open run begun under it
	// (findOpenStageRun).
	SessionToken string
	// Request, when set, limits the close to that request's open run
	// (findOpenStageRun).
	Request *int
}

// harvestedHarnesses are the harness values whose transcripts
// internal/harvest reads. ApplyEndStageMark checks the harness BeginStage
// recorded on the run, never one from the end mark, which could be omitted or
// resolve differently on each call.
var harvestedHarnesses = map[string]bool{
	"claude-code": true,
	"antigravity": true,
}

// stages.SyntheticChangeUpdatedBy marks a change row created only to give an
// otherwise-unknown mark somewhere to attach, never a value a real
// `state set` writes. It lives in internal/stages so this file and
// cmd/flow/state.go test the same constant.

// ErrInvalidSessionToken is returned by ApplyBeginStageMark for an empty
// sessionToken or one holding a shell-substitution shape. A caller mistake:
// the handler answers 400 with the reason, and internal/client classifies it
// as ErrStageMarkRejected, never ErrUnavailable.
var ErrInvalidSessionToken = errors.New("api: invalid sessionToken")

// ErrInvalidMark is returned by ApplyBeginStageMark when the mark's request
// field is invalid for its command or value, or names a request branch
// instead of the session's change. Like ErrInvalidSessionToken, this is a
// caller mistake, never a store failure: mapped to 400 in both handlers.
var ErrInvalidMark = errors.New("api: invalid stage mark")

// sessionTokenShellVarPattern matches "$" followed by a shell variable name.
// A bare "$" or "$$" is deliberately not matched: the rejected shapes are
// "$(", a backtick, and "$name".
var sessionTokenShellVarPattern = regexp.MustCompile(`\$[A-Za-z_]`)

// validateSessionTokenShape rejects an empty sessionToken or one with a
// shell-substitution shape: the transcript records the command text before
// the shell expands it, so every caller would record the identical literal.
// cmd/flow/stage.go's runStageBegin runs the identical check (cmd/flow knows
// only HTTP); a change to one must be mirrored in the other.
func validateSessionTokenShape(sessionToken string) error {
	switch {
	case sessionToken == "":
		return fmt.Errorf("%w: a sessionToken is required", ErrInvalidSessionToken)
	case strings.Contains(sessionToken, "$("):
		return fmt.Errorf("%w: %q contains a command substitution \"$(...)\" -- "+
			"the transcript records the command text before the shell expands it, "+
			"so this value would be recorded identically by every caller and identify nothing; "+
			"write a literal token instead", ErrInvalidSessionToken, sessionToken)
	case strings.Contains(sessionToken, "`"):
		return fmt.Errorf("%w: %q contains a backtick -- backtick command substitution is expanded by "+
			"the shell after the transcript already recorded the unexpanded text, "+
			"so this value would be recorded identically by every caller and identify nothing; "+
			"write a literal token instead", ErrInvalidSessionToken, sessionToken)
	case sessionTokenShellVarPattern.MatchString(sessionToken):
		return fmt.Errorf("%w: %q contains a shell variable reference ($VAR) -- "+
			"the transcript records the command text before the shell expands it, "+
			"so this value would be recorded identically by every caller and identify nothing; "+
			"write a literal token instead", ErrInvalidSessionToken, sessionToken)
	}
	return nil
}

// ErrNoOpenStageRun is ApplyEndStageMark's own not-found condition: no
// stage run matching the requested identity is currently open. It is
// distinct from store.ErrStageRunNotFound (which names a specific,
// already-known id) -- an end mark never carries an id, so this is what it
// reports instead when nothing matches.
var ErrNoOpenStageRun = errors.New("api: no open stage run for that change, command and stage")

// decodeJSONBody reads r's body (capped at maxRequestBodyBytes) and
// decodes it into v, rejecting unknown fields -- the same discipline
// DecodeChangeBody already applies to a change's wire shape.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, v any) error {
	return decodeJSONBodyMax(w, r, v, maxRequestBodyBytes)
}

// decodeJSONBodyMax is decodeJSONBody under the cap max.
func decodeJSONBodyMax(w http.ResponseWriter, r *http.Request, v any, max int64) error {
	r.Body = http.MaxBytesReader(w, r.Body, max)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return fmt.Errorf("read request body: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("malformed request body: %w", err)
	}
	return nil
}

// parseMarkTime parses s as RFC 3339, defaulting to now (UTC) when s is
// empty -- a mark's CLI caller always supplies an instant in practice, but
// an empty value is treated as "now" rather than a 400, since a caller
// timing a mark from its own clock and one timing it from the request's
// arrival differ by, at most, the fallback timeout's own short budget.
func parseMarkTime(s string) (time.Time, error) {
	if s == "" {
		return time.Now().UTC(), nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%q is not RFC 3339: %w", s, err)
	}
	return t, nil
}

// begin serves POST /api/v1/stages/begin: decode, validate shape, delegate
// to ApplyBeginStageMark.
func (h *stageHandler) begin(w http.ResponseWriter, r *http.Request) {
	var req stageBeginRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.ProjectKey == "" || (req.ChangeName == "") || req.Command == "" || req.Stage == "" || req.Harness == "" {
		writeError(w, http.StatusBadRequest, "projectKey, changeName, command, stage and harness are all required")
		return
	}
	startedAt, err := parseMarkTime(req.StartedAt)
	if err != nil {
		writeError(w, http.StatusBadRequest, "startedAt: "+err.Error())
		return
	}

	result, err := ApplyBeginStageMark(r.Context(), h.store, h.logger, BeginStageMark{
		ProjectKey:       req.ProjectKey,
		MainCheckoutPath: req.MainCheckoutPath,
		ChangeName:       req.ChangeName,
		RepoRoot:         req.RepoRoot,
		Harness:          req.Harness,
		SessionID:        req.SessionID,
		SessionToken:     req.SessionToken,
		Command:          req.Command,
		Stage:            req.Stage,
		StartedAt:        startedAt,
		Request:          req.Request,
	})
	if err != nil {
		var unknownStage *stages.ErrUnknownStage
		switch {
		case errors.As(err, &unknownStage):
			writeErrorWithCode(w, http.StatusBadRequest, CodeUndocumentedStage, err.Error())
			return
		case errors.Is(err, ErrInvalidSessionToken), errors.Is(err, ErrInvalidMark):
			// A caller mistake, not a store failure -- mapStoreError's
			// generic default (500 "internal error") would swallow the
			// reason this is rejected, exactly the failure mode
			// CodeUndocumentedStage exists to avoid for a stage name.
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		status, msg := mapStoreError(h.logger, fmt.Sprintf("begin stage %s/%s for %s/%s", req.Command, req.Stage, req.ProjectKey, req.ChangeName), err)
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusOK, stageRunResponse{StageRunID: result.StageRunID, Attempt: result.Attempt, Superseded: supersededRunJSONList(result.Superseded)})
}

// ApplyBeginStageMark records the start of one stage run against ss, checking
// the stage name (internal/stages) and sessionToken shape before the store. A
// mark for an unknown change bootstraps a synthetic STARTED row
// (stages.SyntheticChangeUpdatedBy) and retries once; a -request mark does not.
func ApplyBeginStageMark(ctx context.Context, ss StageStore, logger *slog.Logger, mark BeginStageMark) (StageMarkResult, error) {
	if err := stages.Validate(stages.Command(mark.Command), mark.Stage); err != nil {
		return StageMarkResult{}, err
	}
	if err := validateSessionTokenShape(mark.SessionToken); err != nil {
		return StageMarkResult{}, err
	}
	if mark.Request != nil {
		if mark.Command != string(stages.FlowInteractive) {
			return StageMarkResult{}, fmt.Errorf("%w: request is only valid for %s, not %s", ErrInvalidMark, stages.FlowInteractive, mark.Command)
		}
		if *mark.Request <= 0 {
			return StageMarkResult{}, fmt.Errorf("%w: request must be a positive integer, got %d", ErrInvalidMark, *mark.Request)
		}
	}

	projectKey, err := ChangeProject(ctx, ss, mark.ProjectKey, mark.ChangeName)
	if err != nil {
		return StageMarkResult{}, err
	}
	mark.ProjectKey = projectKey

	var sessionToken *string
	if mark.SessionToken != "" {
		sessionToken = &mark.SessionToken
	}
	in := store.BeginStageInput{
		ProjectKey:   mark.ProjectKey,
		ChangeName:   mark.ChangeName,
		RepoRoot:     mark.RepoRoot,
		Harness:      mark.Harness,
		SessionID:    mark.SessionID,
		SessionToken: sessionToken,
		Command:      mark.Command,
		Stage:        mark.Stage,
		StartedAt:    mark.StartedAt,
		RequestN:     mark.Request,
	}

	run, err := ss.BeginStage(ctx, in)
	if errors.Is(err, store.ErrChangeNotFound) && mark.Request != nil {
		// A request mark works on a session already started, so an unknown
		// change is a misnamed one -- most often the request branch
		// "<name>-r<n>" -- never a change to bootstrap.
		return StageMarkResult{}, fmt.Errorf("%w: no change %q in project %s for request %d -- "+
			"a -request mark names the session's change name (the session worktree's branch, "+
			"without a request branch's -r<n> suffix), not the request branch", ErrInvalidMark, mark.ChangeName, mark.ProjectKey, *mark.Request)
	}
	if errors.Is(err, store.ErrChangeNotFound) && mark.ChangeName != "" {
		bootstrap := store.Change{
			ProjectKey:       mark.ProjectKey,
			MainCheckoutPath: mark.MainCheckoutPath,
			Name:             mark.ChangeName,
			State:            store.StateStarted,
			UpdatedAt:        time.Now().UTC(),
			UpdatedBy:        stages.SyntheticChangeUpdatedBy,
		}
		if bootstrapErr := ss.PutChange(ctx, bootstrap); bootstrapErr != nil &&
			!errors.Is(bootstrapErr, store.ErrMonotonicViolation) {
			// A monotonic refusal here means a real change row landed
			// (via a genuine `state set`) between BeginStage's failed
			// lookup and this bootstrap attempt -- a benign race, not a
			// reason to fail the mark: the retry below now finds the
			// change BeginStage originally could not.
			if logger != nil {
				logger.Error("api: bootstrap synthetic change for stage mark failed",
					"project", mark.ProjectKey, "change", mark.ChangeName, "error", bootstrapErr)
			}
			return StageMarkResult{}, bootstrapErr
		}
		run, err = ss.BeginStage(ctx, in)
	}
	if err != nil {
		return StageMarkResult{}, err
	}
	if len(run.SupersededRuns) > 0 && logger != nil {
		// A supersession is a marking slip: this session opened a stage while an
		// earlier one of its own was still open. Warn at write time.
		logger.Warn("api: stage begin superseded still-open run(s) of the same session",
			"project", mark.ProjectKey, "change", mark.ChangeName,
			"command", mark.Command, "stage", mark.Stage,
			"superseded", supersededSummaries(run.SupersededRuns))
	}
	return StageMarkResult{StageRunID: run.ID, Attempt: run.Attempt, Superseded: run.SupersededRuns}, nil
}

// supersededSummaries renders closed runs as "command/stage attempt N
// (id M)" strings for the daemon log line.
func supersededSummaries(runs []store.SupersededRun) []string {
	out := make([]string, 0, len(runs))
	for _, r := range runs {
		out = append(out, fmt.Sprintf("%s/%s attempt %d (id %d)", r.Command, r.Stage, r.Attempt, r.ID))
	}
	return out
}

// end serves POST /api/v1/stages/end: decode, validate shape, delegate to
// ApplyEndStageMark.
func (h *stageHandler) end(w http.ResponseWriter, r *http.Request) {
	var req stageEndRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.ProjectKey == "" || (req.ChangeName == "") || req.Command == "" || req.Stage == "" || req.Outcome == "" {
		writeError(w, http.StatusBadRequest, "projectKey, changeName, command, stage and outcome are all required")
		return
	}
	endedAt, err := parseMarkTime(req.EndedAt)
	if err != nil {
		writeError(w, http.StatusBadRequest, "endedAt: "+err.Error())
		return
	}

	result, err := ApplyEndStageMark(r.Context(), h.store, EndStageMark{
		ProjectKey:   req.ProjectKey,
		ChangeName:   req.ChangeName,
		Command:      req.Command,
		Stage:        req.Stage,
		EndedAt:      endedAt,
		Outcome:      req.Outcome,
		Metrics:      req.Metrics,
		SessionToken: req.SessionToken,
		Request:      req.Request,
	})
	if err != nil {
		var unknownStage *stages.ErrUnknownStage
		switch {
		case errors.As(err, &unknownStage):
			writeErrorWithCode(w, http.StatusBadRequest, CodeUndocumentedStage, err.Error())
		case errors.Is(err, ErrInvalidMark):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, ErrNoOpenStageRun):
			writeError(w, http.StatusNotFound, err.Error())
		default:
			status, msg := mapStoreError(h.logger, fmt.Sprintf("end stage %s/%s for %s/%s", req.Command, req.Stage, req.ProjectKey, req.ChangeName), err)
			writeError(w, status, msg)
		}
		return
	}
	writeJSON(w, http.StatusOK, stageRunResponse{StageRunID: result.StageRunID, Attempt: result.Attempt})
}

// ApplyEndStageMark records the end of the open stage run matching mark's
// identity; mark carries no run id and no harness (the run's recorded one
// decides tokens_available).
//
// It returns ErrNoOpenStageRun when no run is open: already ended, swept as
// abandoned, or closed by a concurrent begin's supersede between the lookup
// and the write (store.ErrStageRunAlreadyClosed). Retrying cannot reopen it.
func ApplyEndStageMark(ctx context.Context, ss StageStore, mark EndStageMark) (StageMarkResult, error) {
	if err := stages.Validate(stages.Command(mark.Command), mark.Stage); err != nil {
		return StageMarkResult{}, err
	}

	projectKey, err := ChangeProject(ctx, ss, mark.ProjectKey, mark.ChangeName)
	if err != nil {
		return StageMarkResult{}, err
	}
	mark.ProjectKey = projectKey

	openRun, err := findOpenStageRun(ctx, ss, mark.ProjectKey, mark.ChangeName, mark.Command, mark.Stage, mark.SessionToken, mark.Request)
	if err != nil {
		return StageMarkResult{}, err
	}
	if openRun == nil {
		return StageMarkResult{}, noOpenStageRunErr(mark)
	}

	// /flow-interactive sets no state of its own during a run, so its change
	// row is the synthetic STARTED one bootstrapped at begin; its
	// completed flow.cleanup mark is the only signal that the change landed,
	// and moves that row to FINISHED -- before the run is ended, so a failed
	// write leaves the run open for the retry.
	if mark.Command == string(stages.FlowInteractive) && mark.Stage == "flow.cleanup" && mark.Outcome == stages.OutcomeCompleted && mark.ChangeName != "" {
		finished := store.Change{
			ProjectKey: mark.ProjectKey,
			Name:       mark.ChangeName,
			State:      store.StateFinished,
			UpdatedAt:  time.Now().UTC(),
			UpdatedBy:  stages.SyntheticChangeUpdatedBy,
		}
		if err := ss.PutChange(ctx, finished); err != nil && !errors.Is(err, store.ErrMonotonicViolation) {
			return StageMarkResult{}, err
		}
	}
	if err := ss.EndStage(ctx, openRun.ID, mark.EndedAt, mark.Outcome); err != nil {
		if errors.Is(err, store.ErrStageRunAlreadyClosed) {
			return StageMarkResult{}, noOpenStageRunErr(mark)
		}
		return StageMarkResult{}, err
	}

	metrics := mark.Metrics
	if !harvestedHarnesses[openRun.Harness] {
		merged, err := withTokensUnavailable(metrics)
		if err != nil {
			return StageMarkResult{}, fmt.Errorf("api: mark tokens unavailable for stage run %d: %w", openRun.ID, err)
		}
		metrics = merged
	}
	if len(metrics) > 0 {
		if err := ss.MergeMetrics(ctx, openRun.ID, metrics); err != nil {
			return StageMarkResult{}, err
		}
	}
	return StageMarkResult{StageRunID: openRun.ID, Attempt: openRun.Attempt}, nil
}

// noOpenStageRunErr wraps ErrNoOpenStageRun with mark's identity, for both
// not-found paths of ApplyEndStageMark.
func noOpenStageRunErr(mark EndStageMark) error {
	return fmt.Errorf("%w: %s/%s %s/%s", ErrNoOpenStageRun, mark.ProjectKey, mark.ChangeName, mark.Command, mark.Stage)
}

// withTokensUnavailable adds "tokens_available": false, a JSON boolean and
// never 0, to the caller's metrics patch (possibly empty). Merged here so an
// end mark issues at most one MergeMetrics call.
func withTokensUnavailable(metrics json.RawMessage) (json.RawMessage, error) {
	patch := map[string]json.RawMessage{}
	if len(metrics) > 0 {
		if err := json.Unmarshal(metrics, &patch); err != nil {
			return nil, fmt.Errorf("decode metrics patch: %w", err)
		}
		// json.Unmarshal into a map pointer sets the map itself to nil when
		// the source is the JSON literal `null` (len(metrics) > 0 but the
		// value is still "no object") -- reinitialize rather than assign
		// into a nil map below.
		if patch == nil {
			patch = map[string]json.RawMessage{}
		}
	}
	patch["tokens_available"] = json.RawMessage("false")
	out, err := json.Marshal(patch)
	if err != nil {
		return nil, fmt.Errorf("encode metrics patch: %w", err)
	}
	return out, nil
}

// findOpenStageRun returns the highest-attempt open stage run matching the
// identity, or nil. More than one can be open: a begin retried after a lost
// response supersedes the earlier attempt, and two sessions of one
// /flow-interactive change can share a stage.
//
// So a non-empty sessionToken picks among that token's open runs first,
// falling back to any open run when it has none. A non-nil request narrows
// every lookup to that request's runs; with none open, nothing is closed.
func findOpenStageRun(ctx context.Context, ss StageStore, projectKey, changeName, command, stage, sessionToken string, request *int) (*store.StageRun, error) {
	f := store.StageRunFilter{
		ProjectKey: projectKey,
		ChangeName: changeName,
		Command:    command,
		Stage:      stage,
		RequestN:   request,
		OpenOnly:   true,
	}
	if sessionToken != "" {
		withToken := f
		withToken.SessionToken = sessionToken
		run, err := highestOpenRun(ctx, ss, withToken)
		if run != nil || err != nil {
			return run, err
		}
	}
	return highestOpenRun(ctx, ss, f)
}

// highestOpenRun is the highest-attempt stage run f matches, or nil.
func highestOpenRun(ctx context.Context, ss StageStore, f store.StageRunFilter) (*store.StageRun, error) {
	runs, _, err := ss.QueryStageRuns(ctx, f)
	if err != nil {
		return nil, err
	}
	var best *store.StageRun
	for i := range runs {
		if best == nil || runs[i].Attempt >= best.Attempt {
			best = &runs[i]
		}
	}
	return best, nil
}
