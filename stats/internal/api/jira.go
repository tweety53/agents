package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"

	"github.com/tweety53/agents/stats/internal/jira"
	"github.com/tweety53/agents/stats/internal/records"
)

// jiraHandler serves POST /api/v1/jira/transition: the pipeline's
// four-position forward-only Jira status transition, performed by this
// daemon rather than in the calling session, so a transient outage is
// ridden out by internal/jira's retry budget instead of stranding a
// landing run (KAN-571).
//
// The handler is thin in the usual way -- decode, validate shape,
// delegate to the JiraTransitioner, map its typed errors -- and its
// dependency is nil exactly when the daemon has no FLOWD_JIRA_* block, a
// normal state reported per request (503), never a startup failure.
type jiraHandler struct {
	transitions JiraTransitioner
	// older, nil exactly when transitions' client is, files older defects
	// (fileOlder); changes and records are the rows it reads and marks.
	older   JiraOlderFiler
	changes ChangeStore
	records RecordStore
	logger  *slog.Logger
}

// JiraOlderFiler is the jira dependency POST /api/v1/jira/older needs:
// *jira.Client's one filing method.
type JiraOlderFiler interface {
	FileOlder(ctx context.Context, project string, lines []string) ([]string, error)
}

var _ JiraOlderFiler = (*jira.Client)(nil)

// JiraTransitioner is the jira dependency the transition endpoint needs,
// defined here at the consumer per go-interface-design: exactly the one
// method the handler calls, so *jira.Client satisfies it and a test can
// exercise the endpoint through api.New by pointing cfg.Jira at a
// scripted Atlassian stand-in.
type JiraTransitioner interface {
	Transition(ctx context.Context, issueKey string, target jira.Position) (jira.Result, error)
}

// var _ JiraTransitioner = (*jira.Client)(nil) verifies at compile time
// that the real client satisfies the interface this package depends on.
var _ JiraTransitioner = (*jira.Client)(nil)

// jiraTransitionRequest is the wire shape of POST /api/v1/jira/transition.
// Target is a position name in any of its accepted spellings ("In
// Progress", "code review", ...); the vocabulary lives in internal/jira
// and is not restated here.
type jiraTransitionRequest struct {
	Key    string `json:"key"`
	Target string `json:"target"`
}

// jiraTransitionResponse is the wire shape of the answer: the status the
// issue actually carries, and whether this call moved it. Moved false is
// the already-at-or-past-target no-op, which is a success here -- the
// caller reports it as "already <status> (no transition)".
type jiraTransitionResponse struct {
	Key    string `json:"key"`
	Status string `json:"status"`
	Moved  bool   `json:"moved"`
}

// transition serves POST /api/v1/jira/transition.
func (h *jiraHandler) transition(w http.ResponseWriter, r *http.Request) {
	if h.transitions == nil {
		writeError(w, http.StatusServiceUnavailable,
			"jira transitions are not configured on this daemon (set FLOWD_JIRA_SITE, FLOWD_JIRA_EMAIL and FLOWD_JIRA_TOKEN)")
		return
	}
	var req jiraTransitionRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Key == "" {
		writeError(w, http.StatusBadRequest, "key is required")
		return
	}
	target, err := jira.ParseTarget(req.Target)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	result, err := h.transitions.Transition(r.Context(), req.Key, target)
	if err != nil {
		status, msg := mapJiraError(h.logger, err)
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusOK, jiraTransitionResponse{Key: result.Key, Status: result.Status, Moved: result.Moved})
}

// mapJiraError turns a typed jira error into the HTTP status and message
// this daemon reports, with the same reachability logic mapStoreError
// documents: every status below 500 is the upstream having answered, and
// 504 (the retry budget exhausted on 429/5xx/transport failures) plus the
// unmapped default are the failures a caller may treat as "try again or
// give up for now".
//
// The statuses are chosen by what each failure is:
//   - 422 Unprocessable Entity: the issue's current status matches no
//     name mapped onto the four positions. The request and the credentials
//     were fine; the answer needs an operator decision, which is why the
//     message names the status verbatim.
//   - 409 Conflict: the workflow currently offers no transition to the
//     requested position -- the issue sits at a state whose allowed moves
//     cannot reach it, an upstream conflict rather than a malformed
//     request.
//   - 404 Not Found: no such issue.
//   - 502 Bad Gateway: Jira rejected the credentials -- this daemon's
//     configuration problem, reported upstream so the CLI can print it.
//   - 504 Gateway Timeout: internal/jira's retry budget ran out on
//     transient failures.
func mapJiraError(logger *slog.Logger, err error) (status int, msg string) {
	switch {
	case errors.Is(err, jira.ErrUnrecognizedStatus):
		return http.StatusUnprocessableEntity, err.Error()
	case errors.Is(err, jira.ErrNoTransition):
		return http.StatusConflict, err.Error()
	case errors.Is(err, jira.ErrIssueNotFound):
		return http.StatusNotFound, err.Error()
	case errors.Is(err, jira.ErrAuth):
		return http.StatusBadGateway, err.Error()
	case errors.Is(err, jira.ErrTransientExhausted):
		return http.StatusGatewayTimeout, err.Error()
	default:
		if logger != nil {
			logger.Error("jira transition", "error", err)
		}
		return http.StatusInternalServerError, "internal error"
	}
}

// jiraOlderRequest is the wire shape of POST /api/v1/jira/older: the
// landing change, whose Jira issue names the Jira project, and its flowd
// project, whose unfiled older defects -- of every change -- are filed.
type jiraOlderRequest struct {
	Project string `json:"project"`
	Change  string `json:"change"`
}

// jiraProjectRE takes the project key off a Jira issue key.
var jiraProjectRE = regexp.MustCompile(`^([A-Z][A-Z0-9_]*)-[0-9]+$`)

// fileOlder serves POST /api/v1/jira/older: every unfiled older defect of
// the project goes into the change's Jira project's "Older issues" buckets
// (jira.Client.FileOlder), one "- <text> (<change>)" line each, and each
// row is marked with its bucket's key, so a rerun files nothing twice. No
// unfiled row answers 200 with nothing filed, before Jira is asked. Every
// refusal leaves the rows unfiled for the next landing: 503 when the
// daemon has no Jira block, 422 when the change carries no Jira issue, and
// mapJiraError's statuses for a Jira failure.
func (h *jiraHandler) fileOlder(w http.ResponseWriter, r *http.Request) {
	var req jiraOlderRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Project == "" {
		writeError(w, http.StatusBadRequest, "project is required")
		return
	}
	if req.Change == "" {
		writeError(w, http.StatusBadRequest, "change is required")
		return
	}
	ctx := r.Context()
	rows, err := h.records.ListOlder(ctx, req.Project, true)
	if err != nil {
		status, msg := mapStoreError(h.logger, "list unfiled older for "+req.Project, err)
		writeError(w, status, msg)
		return
	}
	if len(rows) == 0 {
		writeJSON(w, http.StatusOK, records.OlderFiling{Keys: []string{}})
		return
	}
	if h.older == nil {
		writeError(w, http.StatusServiceUnavailable,
			"jira is not configured on this daemon (set FLOWD_JIRA_SITE, FLOWD_JIRA_EMAIL and FLOWD_JIRA_TOKEN)")
		return
	}
	change, err := h.changes.GetChange(ctx, req.Project, req.Change)
	if err != nil {
		status, msg := mapStoreError(h.logger, fmt.Sprintf("read %s/%s", req.Project, req.Change), err)
		writeError(w, status, msg)
		return
	}
	var m []string
	if change.JiraIssue != nil {
		m = jiraProjectRE.FindStringSubmatch(*change.JiraIssue)
	}
	if m == nil {
		writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf("change %s has no Jira issue: %d older defects stay unfiled", req.Change, len(rows)))
		return
	}

	lines := make([]string, len(rows))
	ids := make([]int64, len(rows))
	for i, o := range rows {
		lines[i] = fmt.Sprintf("- %s (%s)", o.Text, o.Change)
		ids[i] = o.ID
	}
	keys, err := h.older.FileOlder(ctx, m[1], lines)
	if err != nil {
		status, msg := mapJiraError(h.logger, err)
		writeError(w, status, msg)
		return
	}
	if err := h.records.MarkOlderFiled(ctx, ids, keys); err != nil {
		status, msg := mapStoreError(h.logger, "mark older filed for "+req.Project, err)
		writeError(w, status, msg)
		return
	}
	out := records.OlderFiling{Filed: len(rows), Keys: []string{}}
	for _, k := range keys {
		if !slices.Contains(out.Keys, k) {
			out.Keys = append(out.Keys, k)
		}
	}
	writeJSON(w, http.StatusOK, out)
}
