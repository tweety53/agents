// Package client is the CLI's only means of reaching flowd over HTTP. Whatever is not the store
// answering (a dead port, a timeout, a malformed body, a status the API never uses as a refusal)
// collapses to ErrUnavailable, which the CLI reports as flowd unreachable.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/tweety53/agents/stats/internal/records"
)

// maxResponseBytes caps a response body this client reads. It is far above the daemon's
// request-body cap because a large change's self-review bundle is read whole and runs past 2 MiB.
// It is a var only so a test can lower it.
var maxResponseBytes int64 = 128 << 20

// daemonHeaderName and daemonHeaderValue must match internal/api's DaemonHeader and
// DaemonHeaderValue; they are copied because the CLI never imports the daemon's internal packages.
// No response without this exact header is trusted as a store answer: a 409 or 404 from another
// process squatting the port must not be reported as a refusal or a not-found.
const (
	daemonHeaderName  = "Flow-Daemon"
	daemonHeaderValue = "flowd/1"
)

// ErrUnavailable means the caller should treat the store as unreachable:
// a transport failure (dead port, timeout, DNS), a response the store's
// API never legitimately sends as an answer, or a response body that does
// not even parse as JSON. The CLI reports it as flowd unreachable.
var ErrUnavailable = errors.New("client: store unavailable")

// ErrDaemonAnswered marks an ErrUnavailable that the genuine daemon itself
// produced -- a non-200 status or an unparseable body carrying the daemon
// header. It wraps alongside ErrUnavailable, so callers checking
// ErrUnavailable are unchanged; a caller that may skip a read only when the
// store cannot be reached (the request-end guard) refuses on it instead.
var ErrDaemonAnswered = errors.New("client: the store answered")

// ErrRefused means the store was reached and refused the write because it would move the record's
// state backwards (HTTP 409, store.ErrMonotonicViolation; a benign duplicate retry gets the same
// status). The store answered, so this is not a fallback trigger.
var ErrRefused = errors.New("client: store refused the write: state would move backwards")

// ErrNotFound means the store was reached and correctly reports no record
// for the requested project and name (HTTP 404). Like ErrRefused, this is
// the store answering, not the store being unreachable -- so it is not
// wrapped in ErrUnavailable.
var ErrNotFound = errors.New("client: change not found")

// Client talks to flowd's state API, one request per call bounded by ctx. The one retry: a dial
// refused while a restart marker shows `make restart` swapping the daemon (see restarting) is
// retried every 100ms until ctx is done. A dead daemon with no fresh marker fails at once.
type Client struct {
	baseURL    string
	httpClient *http.Client
}

// New builds a Client against baseURL (e.g. "http://127.0.0.1:4173").
func New(baseURL string, httpClient *http.Client) *Client {
	return &Client{baseURL: strings.TrimRight(baseURL, "/"), httpClient: httpClient}
}

func (c *Client) changeURL(project, name string) string {
	return c.baseURL + "/api/v1/changes/" + url.PathEscape(project) + "/" + url.PathEscape(name)
}

// GetChange fetches the raw JSON change record the store holds for project/name, unmodified. A 404
// is ErrNotFound; anything else but a 200 with valid JSON, or any response without the daemon
// header, is ErrUnavailable.
func (c *Client) GetChange(ctx context.Context, project, name string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.changeURL(project, name), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: build request: %v", ErrUnavailable, err)
	}

	body, status, fromDaemon, err := c.do(req)
	if err != nil {
		return nil, err
	}
	if !fromDaemon {
		return nil, fmt.Errorf("%w: response missing %s header -- not trusted as a store answer", ErrUnavailable, daemonHeaderName)
	}

	switch status {
	case http.StatusOK:
		if !json.Valid(body) {
			return nil, fmt.Errorf("%w: response body is not valid JSON", ErrUnavailable)
		}
		return body, nil
	case http.StatusNotFound:
		return nil, fmt.Errorf("%w: %s/%s", ErrNotFound, project, name)
	default:
		return nil, fmt.Errorf("%w: unexpected status %d", ErrUnavailable, status)
	}
}

// PutChange sends body, the whole change record, as the record for project/name. A 200 is success,
// a 409 ErrRefused; every other outcome, a response without the daemon header included, is
// ErrUnavailable.
func (c *Client) PutChange(ctx context.Context, project, name string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.changeURL(project, name), bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%w: build request: %v", ErrUnavailable, err)
	}
	req.Header.Set("Content-Type", "application/json")

	respBody, status, fromDaemon, err := c.do(req)
	if err != nil {
		return err
	}
	if !fromDaemon {
		return fmt.Errorf("%w: response missing %s header -- not trusted as a store answer", ErrUnavailable, daemonHeaderName)
	}

	switch status {
	case http.StatusOK:
		if !json.Valid(respBody) {
			return fmt.Errorf("%w: response body is not valid JSON", ErrUnavailable)
		}
		return nil
	case http.StatusConflict:
		return fmt.Errorf("%w: %s", ErrRefused, string(respBody))
	default:
		return fmt.Errorf("%w: unexpected status %d", ErrUnavailable, status)
	}
}

// ChangeHead is one row of GET /api/v1/changes/heads: a change's name and current pipeline state,
// copied because the CLI never imports the daemon's internal packages.
type ChangeHead struct {
	Name      string `json:"name"`
	State     string `json:"state"`
	UpdatedAt string `json:"updatedAt"`
	UpdatedBy string `json:"updatedBy"`
}

type changeHeadsWireResponse struct {
	Rows []ChangeHead `json:"rows"`
}

// ListOpenChanges fetches project's open (non-FINISHED) changes via GET
// /api/v1/changes/heads.
func (c *Client) ListOpenChanges(ctx context.Context, project string) ([]ChangeHead, error) {
	return c.listChangeHeads(ctx, project, "")
}

// ListChangesByPrefix fetches every change of project, FINISHED included,
// named prefix or "<prefix>-...", via GET /api/v1/changes/heads.
func (c *Client) ListChangesByPrefix(ctx context.Context, project, prefix string) ([]ChangeHead, error) {
	return c.listChangeHeads(ctx, project, prefix)
}

// listChangeHeads calls GET /api/v1/changes/heads; anything but a 200 with a well-formed body and
// the daemon header is ErrUnavailable. Callers enumerate changes through it, never a hand-written
// HTTP request, which would skip the header check, error classification and timeout.
func (c *Client) listChangeHeads(ctx context.Context, project, prefix string) ([]ChangeHead, error) {
	q := url.Values{}
	q.Set("project", project)
	if prefix != "" {
		q.Set("prefix", prefix)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/changes/heads?"+q.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: build request: %v", ErrUnavailable, err)
	}

	body, status, fromDaemon, err := c.do(req)
	if err != nil {
		return nil, err
	}
	if !fromDaemon {
		return nil, fmt.Errorf("%w: response missing %s header -- not trusted as a store answer", ErrUnavailable, daemonHeaderName)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("%w: unexpected status %d", ErrUnavailable, status)
	}

	var wire changeHeadsWireResponse
	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, fmt.Errorf("%w: response body is not valid JSON", ErrUnavailable)
	}
	return wire.Rows, nil
}

// StateChange is one record of the find route's answer: the fields the
// state-record plan resolution reads, keyed by project and name together
// Worktrees stays raw: the CLI re-emits it verbatim.
type StateChange struct {
	ProjectKey string          `json:"projectKey"`
	Name       string          `json:"name"`
	State      string          `json:"state"`
	Worktrees  json.RawMessage `json:"worktrees"`
	UpdatedAt  string          `json:"updatedAt"`
	UpdatedBy  string          `json:"updatedBy"`
}

type stateFindWireResponse struct {
	Source   string        `json:"source"`
	Complete bool          `json:"complete"`
	Records  []StateChange `json:"records"`
}

// FindState fetches every project's record named name (GET /api/v1/changes/find), the one endpoint
// that crosses the project boundary. Anything but a 200 with a well-formed body and the daemon
// header is ErrUnavailable; an unknown name is an empty slice.
func (c *Client) FindState(ctx context.Context, name string) ([]StateChange, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.baseURL+"/api/v1/changes/find?name="+url.QueryEscape(name), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: build request: %v", ErrUnavailable, err)
	}

	body, status, fromDaemon, err := c.do(req)
	if err != nil {
		return nil, err
	}
	if !fromDaemon {
		return nil, fmt.Errorf("%w: response missing %s header -- not trusted as a store answer", ErrUnavailable, daemonHeaderName)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("%w: unexpected status %d", ErrUnavailable, status)
	}

	var wire stateFindWireResponse
	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, fmt.Errorf("%w: response body is not valid JSON", ErrUnavailable)
	}
	return wire.Records, nil
}

// StageRunRow is the fields of a GET /api/v1/stage-runs row the CLI reads:
// `flow state set`'s IN_PROGRESS gate the outcome.
type StageRunRow struct {
	// ID and Stage let the handoff's **Stages:** line name each open run.
	ID        int64   `json:"stageRunId"`
	Stage     string  `json:"stage"`
	SessionID *string `json:"sessionId,omitempty"`
	Outcome   *string `json:"outcome,omitempty"`
	// Request and StartedAt let a caller pick a request's latest run
	// (the request-end guard).
	Request   *int   `json:"request,omitempty"`
	StartedAt string `json:"startedAt"`
	// EndedAt lets the request-end guard refuse a chained UI check.
	EndedAt *string `json:"endedAt,omitempty"`
	// Metrics carries the UI check's screenshot the request-end guard reads.
	Metrics json.RawMessage `json:"metrics,omitempty"`
}

// ListStageRuns reads a change's stage runs of one command and stage
// (GET /api/v1/stage-runs, limit 1000); an empty command or stage is no filter.
func (c *Client) ListStageRuns(ctx context.Context, project, change, command, stage string) ([]StageRunRow, error) {
	q := url.Values{"project_key": {project}, "name": {change}, "command": {command}, "stage": {stage}, "limit": {"1000"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/stage-runs?"+q.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: build request: %v", ErrUnavailable, err)
	}
	body, status, fromDaemon, err := c.do(req)
	if err != nil {
		return nil, err
	}
	if !fromDaemon {
		return nil, fmt.Errorf("%w: response missing %s header -- not trusted as a store answer", ErrUnavailable, daemonHeaderName)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("%w: %w: unexpected status %d", ErrUnavailable, ErrDaemonAnswered, status)
	}
	var wire struct {
		StageRuns []StageRunRow `json:"stageRuns"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, fmt.Errorf("%w: %w: response body is not valid JSON", ErrUnavailable, ErrDaemonAnswered)
	}
	return wire.StageRuns, nil
}

// stagesBeginURL and stagesEndURL are flowd's stage-mark endpoints. A mark's identity (project,
// change, command, stage) travels in the request body, not the URL path.
func (c *Client) stagesBeginURL() string { return c.baseURL + "/api/v1/stages/begin" }
func (c *Client) stagesEndURL() string   { return c.baseURL + "/api/v1/stages/end" }

// BeginStageRequest is the wire shape `flow stage begin` sends, mirroring store.BeginStageInput.
// MainCheckoutPath bootstraps the project row, since a mark for an unknown change must still be
// stored.
type BeginStageRequest struct {
	ProjectKey       string
	MainCheckoutPath string
	ChangeName       string
	RepoRoot         *string
	Harness          string
	SessionID        *string
	// SessionToken is the unique correlator `stage begin` wrote into its own command text; with
	// Harness it is required, so a later harvest can find it in the session's transcript.
	SessionToken string
	Command      string
	Stage        string
	StartedAt    time.Time
	// Request tags the run with the /flow-interactive request it works on;
	// nil for every other run.
	Request *int
}

// BeginStageResult identifies the stage run the daemon created, so a later
// `stage end` -- and a future harvester attributing usage to it -- can
// address it.
type BeginStageResult struct {
	StageRunID int64
	Attempt    int
	// Superseded, on a begin, names the still-open runs the daemon closed
	// as superseded when this begin landed; empty when the
	// session had nothing still open.
	Superseded []SupersededRun
}

// SupersededRun describes one still-open stage run a begin mark closed as "superseded" (a session
// opening a stage while an earlier one was open), so the CLI can warn at write time.
type SupersededRun struct {
	ID      int64  `json:"id"`
	Command string `json:"command"`
	Stage   string `json:"stage"`
	Attempt int    `json:"attempt"`
}

// EndStageRequest is the wire shape `flow stage end` sends. It carries no numeric stage run id:
// the daemon resolves the open run for (ProjectKey, ChangeName, Command, Stage) itself.
type EndStageRequest struct {
	ProjectKey string
	ChangeName string
	Command    string
	Stage      string
	EndedAt    time.Time
	Outcome    string
	// Metrics, when non-nil, is merged into the stage run's metrics bag
	// (store.MergeMetrics) alongside recording the end instant and
	// outcome -- fix-rounds, panel-rounds and findings-by-severity travel
	// this way from `stage end`'s own flags.
	Metrics json.RawMessage
	// SessionToken, when set, makes the daemon close the open run begun
	// under it before falling back to the highest open attempt.
	SessionToken string
	// Request, when set, makes the daemon close only that
	// /flow-interactive request's open run.
	Request *int
}

type beginStageWireRequest struct {
	ProjectKey       string  `json:"projectKey"`
	MainCheckoutPath string  `json:"mainCheckoutPath,omitempty"`
	ChangeName       string  `json:"changeName"`
	RepoRoot         *string `json:"repoRoot,omitempty"`
	Harness          string  `json:"harness"`
	SessionID        *string `json:"sessionId,omitempty"`
	SessionToken     string  `json:"sessionToken"`
	Command          string  `json:"command"`
	Stage            string  `json:"stage"`
	StartedAt        string  `json:"startedAt"`
	Request          *int    `json:"request,omitempty"`
}

type stageRunWireResponse struct {
	StageRunID int64 `json:"stageRunId"`
	Attempt    int   `json:"attempt"`
	// Superseded is sent by a begin whose supersede closed still-open runs
	// of the same session; an end response never carries it.
	Superseded []SupersededRun `json:"superseded,omitempty"`
}

type endStageWireRequest struct {
	ProjectKey string          `json:"projectKey"`
	ChangeName string          `json:"changeName"`
	Command    string          `json:"command"`
	Stage      string          `json:"stage"`
	EndedAt    string          `json:"endedAt"`
	Outcome    string          `json:"outcome"`
	Metrics    json.RawMessage `json:"metrics,omitempty"`
	// SessionToken is omitted when empty, so a no-token end reads exactly
	// as before.
	SessionToken string `json:"sessionToken,omitempty"`
	Request      *int   `json:"request,omitempty"`
}

// ErrUndocumentedStage means the store refused the mark for naming a stage absent from README.md's
// documented Level 1 table (HTTP 400). The store answered, so it is never a fallback trigger.
var ErrUndocumentedStage = errors.New("client: store refused the mark: undocumented stage name")

// ErrStageMarkRejected means the store rejected a stage mark with a 400 for any other reason. The
// two are told apart by the body's code, never the status alone (classifyBadRequestBody).
var ErrStageMarkRejected = errors.New("client: store rejected the mark")

// undocumentedStageErrorCode must match internal/api's CodeUndocumentedStage; it is copied because
// the CLI never imports the daemon's internal packages.
const undocumentedStageErrorCode = "undocumented_stage"

// errorWireResponse is the JSON body a stage-mark 400 carries, the shape of internal/api's
// errorResponse, decoded only to read Code. Other endpoints' errors report the raw body text.
type errorWireResponse struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}

// classifyBadRequestBody maps a stage-mark 400 to ErrUndocumentedStage or ErrStageMarkRejected by
// the body's code. An unparseable body is still ErrStageMarkRejected, not ErrUnavailable: the
// daemon answered and refused.
func classifyBadRequestBody(respBody []byte) error {
	var wire errorWireResponse
	if err := json.Unmarshal(respBody, &wire); err != nil {
		return fmt.Errorf("%w: %s", ErrStageMarkRejected, string(respBody))
	}
	if wire.Code == undocumentedStageErrorCode {
		return fmt.Errorf("%w: %s", ErrUndocumentedStage, wire.Error)
	}
	return fmt.Errorf("%w: %s", ErrStageMarkRejected, wire.Error)
}

// BeginStage records the start of one stage run. A 400 is ErrUndocumentedStage or
// ErrStageMarkRejected by the body's code, a 409 ErrRefused; every other non-200, or a response
// without the daemon header, is ErrUnavailable.
func (c *Client) BeginStage(ctx context.Context, in BeginStageRequest) (BeginStageResult, error) {
	wire := beginStageWireRequest{
		ProjectKey:       in.ProjectKey,
		MainCheckoutPath: in.MainCheckoutPath,
		ChangeName:       in.ChangeName,
		RepoRoot:         in.RepoRoot,
		Harness:          in.Harness,
		SessionID:        in.SessionID,
		SessionToken:     in.SessionToken,
		Command:          in.Command,
		Stage:            in.Stage,
		StartedAt:        in.StartedAt.UTC().Format(time.RFC3339Nano),
		Request:          in.Request,
	}
	respBody, status, err := c.sendJSON(ctx, http.MethodPost, c.stagesBeginURL(), wire)
	if err != nil {
		return BeginStageResult{}, err
	}

	switch status {
	case http.StatusOK:
		var resp stageRunWireResponse
		if err := json.Unmarshal(respBody, &resp); err != nil {
			return BeginStageResult{}, fmt.Errorf("%w: response body is not valid JSON", ErrUnavailable)
		}
		return BeginStageResult{StageRunID: resp.StageRunID, Attempt: resp.Attempt, Superseded: resp.Superseded}, nil
	case http.StatusBadRequest:
		return BeginStageResult{}, classifyBadRequestBody(respBody)
	case http.StatusConflict:
		return BeginStageResult{}, fmt.Errorf("%w: %s", ErrRefused, string(respBody))
	default:
		return BeginStageResult{}, fmt.Errorf("%w: unexpected status %d", ErrUnavailable, status)
	}
}

// EndStage records the end of the open stage run matching project/change/command/stage. It maps
// answers as BeginStage does, plus ErrNotFound (404) when no open stage run matches.
func (c *Client) EndStage(ctx context.Context, in EndStageRequest) (BeginStageResult, error) {
	wire := endStageWireRequest{
		ProjectKey:   in.ProjectKey,
		ChangeName:   in.ChangeName,
		Command:      in.Command,
		Stage:        in.Stage,
		EndedAt:      in.EndedAt.UTC().Format(time.RFC3339Nano),
		Outcome:      in.Outcome,
		Metrics:      in.Metrics,
		SessionToken: in.SessionToken,
		Request:      in.Request,
	}
	respBody, status, err := c.sendJSON(ctx, http.MethodPost, c.stagesEndURL(), wire)
	if err != nil {
		return BeginStageResult{}, err
	}

	switch status {
	case http.StatusOK:
		var resp stageRunWireResponse
		if err := json.Unmarshal(respBody, &resp); err != nil {
			return BeginStageResult{}, fmt.Errorf("%w: response body is not valid JSON", ErrUnavailable)
		}
		return BeginStageResult{StageRunID: resp.StageRunID, Attempt: resp.Attempt}, nil
	case http.StatusBadRequest:
		return BeginStageResult{}, classifyBadRequestBody(respBody)
	case http.StatusNotFound:
		return BeginStageResult{}, fmt.Errorf("%w: %s", ErrNotFound, string(respBody))
	case http.StatusConflict:
		return BeginStageResult{}, fmt.Errorf("%w: %s", ErrRefused, string(respBody))
	default:
		return BeginStageResult{}, fmt.Errorf("%w: unexpected status %d", ErrUnavailable, status)
	}
}

// sendJSON is the prologue every bodied call shares: marshal, build, set Content-Type, send. It
// deliberately does not map statuses: stage marks and record writes answer with different error
// vocabularies, so each caller switches on the status.
func (c *Client) sendJSON(ctx context.Context, method, url string, body any) ([]byte, int, error) {
	reqBody, err := json.Marshal(body)
	if err != nil {
		return nil, 0, fmt.Errorf("%w: encode request: %v", ErrUnavailable, err)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(reqBody))
	if err != nil {
		return nil, 0, fmt.Errorf("%w: build request: %v", ErrUnavailable, err)
	}
	req.Header.Set("Content-Type", "application/json")
	return c.send(req)
}

// send executes req through do and refuses any answer that does not carry
// the daemon header, whatever its status -- a look-alike server on the
// configured port is not a store, and reading its answer as one is the
// failure the header exists to prevent.
func (c *Client) send(req *http.Request) ([]byte, int, error) {
	respBody, status, fromDaemon, err := c.do(req)
	if err != nil {
		return nil, 0, err
	}
	if !fromDaemon {
		return nil, 0, fmt.Errorf("%w: response missing %s header -- not trusted as a store answer", ErrUnavailable, daemonHeaderName)
	}
	return respBody, status, nil
}

// retryInterval is how often do re-dials a port restarting reports.
const retryInterval = 100 * time.Millisecond

// restartMarkerMaxAge bounds how long a restart marker is believed: a
// marker older than this was left by a restart that died before removing
// it, and a refused dial then fails at once again.
const restartMarkerMaxAge = 2 * time.Minute

// restarting reports whether a daemon swap is under way on port: the marker
// $TMPDIR/flowd-<port>.restarting exists and is fresh. Its writer is
// stats/Makefile's `restart`, which creates it before killing the old
// daemon and removes it once the new one answers or the restart fails.
func restarting(port string) bool {
	fi, err := os.Stat(filepath.Join(os.TempDir(), "flowd-"+port+".restarting"))
	return err == nil && time.Since(fi.ModTime()) < restartMarkerMaxAge
}

// do executes req and returns its body, status and whether the response
// carried the daemon header, or an error already wrapping ErrUnavailable
// for every transport-level failure: connection refused, DNS failure, a
// context deadline (timeout or cancellation), or a body that could not be
// fully read.
func (c *Client) do(req *http.Request) (body []byte, status int, fromDaemon bool, err error) {
	body, status, fromDaemon, _, err = c.doHeader(req)
	return
}

// doHeader is do that also returns the response headers.
func (c *Client) doHeader(req *http.Request) (body []byte, status int, fromDaemon bool, header http.Header, err error) {
	resp, err := c.httpClient.Do(req)
	for err != nil && errors.Is(err, syscall.ECONNREFUSED) && restarting(req.URL.Port()) && (req.Body == nil || req.GetBody != nil) {
		select {
		case <-req.Context().Done():
			return nil, 0, false, nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
		case <-time.After(retryInterval):
		}
		if req.GetBody != nil {
			body, gerr := req.GetBody()
			if gerr != nil {
				return nil, 0, false, nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
			}
			req.Body = body
		}
		resp, err = c.httpClient.Do(req)
	}
	if err != nil {
		return nil, 0, false, nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()

	fromDaemon = resp.Header.Get(daemonHeaderName) == daemonHeaderValue

	// One byte past the cap tells a complete cap-sized body from a cut
	// one: a body that filled exactly maxResponseBytes was served whole,
	// and refusing it would call a complete answer truncated.
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, 0, false, nil, fmt.Errorf("%w: read response body: %v", ErrUnavailable, err)
	}
	// A body that overflows the cap was cut off mid-read: whatever the
	// endpoint, the caller is looking at a truncated answer. Refusing it
	// loudly is strictly safer than every caller inventing its own
	// detection -- the decoders mostly catch it by accident, and the one
	// raw-markdown read (the self-review bundle) would not catch it at all.
	if int64(len(body)) > maxResponseBytes {
		return nil, 0, false, nil, fmt.Errorf("%w: response body overflows the %d-byte cap -- truncated, not served whole", ErrUnavailable, maxResponseBytes)
	}
	return body, resp.StatusCode, fromDaemon, resp.Header, nil
}

// --- run records ----------------------------------------------------------

// ErrRecordRejected means the daemon refused a record write because the call itself was wrong. A
// re-run would be refused identically, so it is not wrapped in ErrUnavailable.
var ErrRecordRejected = errors.New("client: store rejected the record write")

func (c *Client) recordsURL(project, change string) string {
	return c.baseURL + "/api/v1/records/" + url.PathEscape(project) + "/" + url.PathEscape(change)
}

// RecordDispatch opens a subagent dispatch's record as it starts and returns the stored row, with
// the id and the seq the daemon allocated. A 400 is ErrRecordRejected, a 404 ErrNotFound, anything
// else but 201, or a response without the daemon header, ErrUnavailable.
func (c *Client) RecordDispatch(ctx context.Context, project, change string, in records.Dispatch) (records.Dispatch, error) {
	var out records.Dispatch
	_, err := c.writeRecord(ctx, http.MethodPost, c.recordsURL(project, change)+"/dispatches", in,
		map[int]bool{http.StatusCreated: true}, &out)
	if err != nil {
		return records.Dispatch{}, err
	}
	return out, nil
}

// EndDispatch closes the dispatch recorded under in.SessionToken and in.Key, closing its
// attribution window, and returns the row. A key the change holds no dispatch under is ErrNotFound
// (404); other outcomes are classified as RecordDispatch's are.
func (c *Client) EndDispatch(ctx context.Context, project, change string, in records.DispatchEnd) (records.Dispatch, error) {
	var out records.Dispatch
	_, err := c.writeRecord(ctx, http.MethodPost, c.recordsURL(project, change)+"/dispatches/end", in,
		map[int]bool{http.StatusOK: true}, &out)
	if err != nil {
		return records.Dispatch{}, err
	}
	return out, nil
}

// RecordFinding records one review-panel finding, or replaces the one under the same ref. 201
// (inserted) and 200 (replaced) are both success, and created tells them apart, which no caller
// can work out: `flow record finding` prints "recorded: F<n>" or "updated: F<n>".
func (c *Client) RecordFinding(ctx context.Context, project, change string, in records.Finding) (out records.Finding, created bool, err error) {
	status, err := c.writeRecord(ctx, http.MethodPost, c.recordsURL(project, change)+"/findings", in,
		map[int]bool{http.StatusCreated: true, http.StatusOK: true}, &out)
	if err != nil {
		return records.Finding{}, false, err
	}
	return out, status == http.StatusCreated, nil
}

// SetFindingStatus rewrites one finding's status. An unknown ref is ErrNotFound; a
// `deferred <reason>` status on a finding whose severity is not Minor answers 409 and is
// ErrRecordRejected. Neither is ErrUnavailable, since the store answered.
func (c *Client) SetFindingStatus(ctx context.Context, project, change, ref, status string) error {
	body := findingStatusWireRequest{Status: status}
	_, err := c.writeRecord(ctx, http.MethodPatch,
		c.recordsURL(project, change)+"/findings/"+url.PathEscape(ref), body,
		map[int]bool{http.StatusNoContent: true}, nil)
	return err
}

// GetRunRecord fetches a change's whole derived record: dispatches in seq order, findings in ref
// number order. A change with no rows is an empty record; only an unknown change is ErrNotFound.
func (c *Client) GetRunRecord(ctx context.Context, project, change string) (records.Run, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.recordsURL(project, change), nil)
	if err != nil {
		return records.Run{}, fmt.Errorf("%w: build request: %v", ErrUnavailable, err)
	}

	respBody, status, err := c.send(req)
	if err != nil {
		return records.Run{}, err
	}
	var out records.Run
	if _, err := classifyRecordResponse(respBody, status, map[int]bool{http.StatusOK: true}, &out); err != nil {
		return records.Run{}, err
	}
	return out, nil
}

// RecordDecision records one run's dynamic decision, or replaces the one under the same session
// token, returning the stored row and whether it was created.
func (c *Client) RecordDecision(ctx context.Context, project, change string, in records.Decision) (out records.Decision, created bool, err error) {
	status, err := c.writeRecord(ctx, http.MethodPost, c.recordsURL(project, change)+"/decisions", in,
		map[int]bool{http.StatusCreated: true, http.StatusOK: true}, &out)
	if err != nil {
		return records.Decision{}, false, err
	}
	return out, status == http.StatusCreated, nil
}

// ListDecisions fetches project/change's recorded decisions, newest first, which a resumed run
// reads to recover a stopped run's choice. Anything but a 200 is classified as a record write's
// answer is.
func (c *Client) ListDecisions(ctx context.Context, project, change string) ([]records.Decision, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.recordsURL(project, change)+"/decisions", nil)
	if err != nil {
		return nil, fmt.Errorf("%w: build request: %v", ErrUnavailable, err)
	}
	respBody, status, err := c.send(req)
	if err != nil {
		return nil, err
	}
	var out []records.Decision
	if _, err := classifyRecordResponse(respBody, status, map[int]bool{http.StatusOK: true}, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// RecordPass records one entry of the review panel's pass log. Every insert is a new row, so the
// daemon always answers 201 and no created result is reported.
func (c *Client) RecordPass(ctx context.Context, project, change string, in records.Pass) (records.Pass, error) {
	var out records.Pass
	if _, err := c.writeRecord(ctx, http.MethodPost, c.recordsURL(project, change)+"/passes", in,
		map[int]bool{http.StatusCreated: true}, &out); err != nil {
		return records.Pass{}, err
	}
	return out, nil
}

// --- /flow-interactive requests ---------------------------------------------

// BeginRequest records a request's receipt for project/change -- an upsert
// by its n -- and returns the stored row.
func (c *Client) BeginRequest(ctx context.Context, project, change string, in records.RequestBegin) (records.Request, error) {
	var out records.Request
	if _, err := c.writeRecord(ctx, http.MethodPost, c.recordsURL(project, change)+"/requests", in,
		map[int]bool{http.StatusOK: true}, &out); err != nil {
		return records.Request{}, err
	}
	return out, nil
}

// EndRequest records a request's end for project/change and returns the
// stored row.
func (c *Client) EndRequest(ctx context.Context, project, change string, in records.RequestEnd) (records.Request, error) {
	var out records.Request
	if _, err := c.writeRecord(ctx, http.MethodPost, c.recordsURL(project, change)+"/requests/end", in,
		map[int]bool{http.StatusOK: true}, &out); err != nil {
		return records.Request{}, err
	}
	return out, nil
}

// findingStatusWireRequest is the body PATCH .../findings/{ref} carries:
// the status a fix rewrites.
type findingStatusWireRequest struct {
	Status string `json:"status"`
}

// writeRecord sends body as JSON and classifies the answer. It returns the daemon's status,
// meaningful only when the error is nil, so RecordFinding can tell 201 from 200.
func (c *Client) writeRecord(ctx context.Context, method, url string, body any, success map[int]bool, out any) (int, error) {
	respBody, status, err := c.sendJSON(ctx, method, url, body)
	if err != nil {
		return 0, err
	}
	return classifyRecordResponse(respBody, status, success, out)
}

// classifyRecordResponse maps a record route's answer onto this package's errors and decodes the
// body into out (nil for no body); the status is meaningful only when the error is nil.
// 409 is ErrRecordRejected like 400: left to the default it would read as ErrUnavailable, and a
// refusal must never be reported as an outage a re-run would fix.
func classifyRecordResponse(respBody []byte, status int, success map[int]bool, out any) (int, error) {
	switch {
	case success[status]:
		if out == nil {
			return status, nil
		}
		if err := json.Unmarshal(respBody, out); err != nil {
			return 0, fmt.Errorf("%w: response body is not valid JSON", ErrUnavailable)
		}
		return status, nil
	case status == http.StatusBadRequest, status == http.StatusConflict:
		return 0, fmt.Errorf("%w: %s", ErrRecordRejected, string(respBody))
	case status == http.StatusNotFound:
		return 0, fmt.Errorf("%w: %s", ErrNotFound, string(respBody))
	default:
		return 0, fmt.Errorf("%w: unexpected status %d", ErrUnavailable, status)
	}
}
