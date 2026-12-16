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

// jiraHandler serves POST /api/v1/jira/older: it files older defects in
// Jira from this daemon rather than the calling session, so a transient
// outage is ridden out by internal/jira's retry budget.
//
// The handler is thin in the usual way -- decode, validate shape, delegate
// to the JiraOlderFiler, map its typed errors -- and its dependency is nil
// exactly when the daemon has no FLOWD_JIRA_* block, a normal state
// reported per request (503), never a startup failure.
type jiraHandler struct {
	// older files older defects (fileOlder); changes and records are the
	// rows it reads and marks.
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

// mapJiraError turns a typed jira error into the HTTP status and message
// this daemon reports, with the same reachability logic mapStoreError
// documents: every status below 500 is the upstream having answered, and
// 504 (the retry budget exhausted on 429/5xx/transport failures) plus the
// unmapped default are the failures a caller may treat as "try again or
// give up for now".
//
// The statuses are chosen by what each failure is:
//   - 404 Not Found: no such issue.
//   - 502 Bad Gateway: Jira rejected the credentials -- this daemon's
//     configuration problem, reported upstream so the CLI can print it.
//   - 504 Gateway Timeout: internal/jira's retry budget ran out on
//     transient failures.
func mapJiraError(logger *slog.Logger, err error) (status int, msg string) {
	switch {
	case errors.Is(err, jira.ErrIssueNotFound):
		return http.StatusNotFound, err.Error()
	case errors.Is(err, jira.ErrAuth):
		return http.StatusBadGateway, err.Error()
	case errors.Is(err, jira.ErrTransientExhausted):
		return http.StatusGatewayTimeout, err.Error()
	default:
		if logger != nil {
			logger.Error("jira", "error", err)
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
