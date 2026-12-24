package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/tweety53/agents/stats/internal/store"
)

// changeHandler serves the three change endpoints. It holds only what it
// needs -- the ChangeStore interface, never store.Store itself -- so a test
// can supply a fake with no database.
type changeHandler struct {
	store  ChangeStore
	logger *slog.Logger
}

// changeDTO is the wire representation of a store.Change: the JSON shape
// GET and PUT exchange, carrying the change record field for field.
type changeDTO struct {
	ProjectKey string          `json:"projectKey"`
	Name       string          `json:"name"`
	State      string          `json:"state"`
	Withdrawn  bool            `json:"withdrawn,omitempty"`
	Branch     *string         `json:"branch,omitempty"`
	Worktrees  json.RawMessage `json:"worktrees,omitempty"`
	JiraIssue  *string         `json:"jiraIssue,omitempty"`
	PRURL      *string         `json:"prUrl,omitempty"`
	// MainCheckoutPath bootstraps the project row when it does not yet
	// exist (store.Change.MainCheckoutPath); it is ignored by the store
	// once the project row is present.
	MainCheckoutPath string `json:"mainCheckoutPath,omitempty"`
	UpdatedAt        string `json:"updatedAt"`
	UpdatedBy        string `json:"updatedBy"`
}

type listChangesResponse struct {
	Total   int         `json:"total"`
	Changes []changeDTO `json:"changes"`
}

// toDTO renders a store.Change as its wire shape.
func toDTO(c store.Change) changeDTO {
	dto := changeDTO{
		ProjectKey: c.ProjectKey,
		Name:       c.Name,
		State:      string(c.State),
		Withdrawn:  c.Withdrawn,
		Branch:     c.Branch,
		Worktrees:  c.Worktrees,
		JiraIssue:  c.JiraIssue,
		PRURL:      c.PRURL,
		UpdatedAt:  c.UpdatedAt.UTC().Format(time.RFC3339Nano),
		UpdatedBy:  c.UpdatedBy,
	}
	return dto
}

// toChange builds a store.Change from dto, taking the record's identity --
// project and name -- from the URL path rather than the request body. The
// path is canonical: a body naming a different projectKey or name would
// otherwise let a client silently write into a record its own URL did not
// name.
func (dto changeDTO) toChange(projectKey, name string) (store.Change, error) {
	c := store.Change{
		ProjectKey:       projectKey,
		MainCheckoutPath: dto.MainCheckoutPath,
		Name:             name,
		State:            store.State(dto.State),
		Withdrawn:        dto.Withdrawn,
		Branch:           dto.Branch,
		Worktrees:        dto.Worktrees,
		JiraIssue:        dto.JiraIssue,
		PRURL:            dto.PRURL,
		UpdatedBy:        dto.UpdatedBy,
	}
	if dto.UpdatedAt != "" {
		t, err := time.Parse(time.RFC3339, dto.UpdatedAt)
		if err != nil {
			return store.Change{}, fmt.Errorf("updatedAt: %q is not RFC 3339: %w", dto.UpdatedAt, err)
		}
		c.UpdatedAt = t
	}
	return c, nil
}

// mergeBasePattern is the only shape a recorded merge base may take: a
// 40-character lowercase hexadecimal sha, exactly as git prints one.
// stats/cmd/flow/state.go checks the same pattern at the CLI end of the
// write path; this is the daemon's own check.
var mergeBasePattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// validateWorktrees refuses a worktrees value that is not a
// `{"<absolute worktree path>": "<merge base or null>"}` object,
// or whose merge base is neither null nor a sha. Absent or empty is valid.
// Paths are checked in sorted order so a body with several bad values
// always names the same one.
func validateWorktrees(worktrees json.RawMessage) error {
	if len(worktrees) == 0 {
		return nil
	}
	var m map[string]*string
	if err := json.Unmarshal(worktrees, &m); err != nil {
		return fmt.Errorf("worktrees: %w", err)
	}
	for _, root := range slices.Sorted(maps.Keys(m)) {
		if mb := m[root]; mb != nil && !mergeBasePattern.MatchString(*mb) {
			return fmt.Errorf("worktrees: %s: %q is neither null nor a 40-character lowercase hex sha", root, *mb)
		}
	}
	return nil
}

// DecodeChangeBody decodes body -- a PUT request's wire JSON -- into a
// store.Change for project/name, refusing a malformed worktrees field.
func DecodeChangeBody(project, name string, body []byte) (store.Change, error) {
	var in struct {
		changeDTO
		// LegacyReviewBeforeLanding is the key an old CLI may still
		// send; it is accepted and never read.
		LegacyReviewBeforeLanding json.RawMessage `json:"reviewBeforeLanding,omitempty"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return store.Change{}, fmt.Errorf("malformed change body: %w", err)
	}
	dto := in.changeDTO

	c, err := dto.toChange(project, name)
	if err != nil {
		return store.Change{}, err
	}

	if err := validateWorktrees(c.Worktrees); err != nil {
		return store.Change{}, err
	}
	return c, nil
}

// get serves GET /api/v1/changes/{project}/{name}.
func (h *changeHandler) get(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("project")
	name := r.PathValue("name")

	c, err := h.store.GetChange(r.Context(), project, name)
	if err != nil {
		status, msg := mapStoreError(h.logger, fmt.Sprintf("get change %s/%s", project, name), err)
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusOK, toDTO(c))
}

// put serves PUT /api/v1/changes/{project}/{name}: a write replaces the whole
// record, zero values included. Re-running a write is safe: store.PutChange
// orders writes by state, then strictly by UpdatedAt, so a replay is refused
// with ErrMonotonicViolation, as a superseded write is; the record is correct.

func (h *changeHandler) put(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("project")
	name := r.PathValue("name")

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)

	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "read request body: "+err.Error())
		return
	}

	c, err := DecodeChangeBody(project, name, body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "malformed request body: "+err.Error())
		return
	}

	if err := h.store.PutChange(r.Context(), c); err != nil {
		status, msg := mapStoreError(h.logger, fmt.Sprintf("put change %s/%s", project, name), err)
		writeError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusOK, toDTO(c))
}

// list serves GET /api/v1/changes: every change of every project, unfiltered.
func (h *changeHandler) list(w http.ResponseWriter, r *http.Request) {
	changes, err := h.store.ListChanges(r.Context())
	if err != nil {
		status, msg := mapStoreError(h.logger, "list changes", err)
		writeError(w, status, msg)
		return
	}

	dtos := make([]changeDTO, len(changes))
	for i, c := range changes {
		dtos[i] = toDTO(c)
	}
	writeJSON(w, http.StatusOK, listChangesResponse{Total: len(dtos), Changes: dtos})
}

// stateFindResponse is the one JSON object the find route prints: the same
// source/complete pair the CLI's state-list output carries, with full
// change DTOs as records -- worktrees included, the field the guards'
// state-record plan resolution (stats/internal/guard/plans/changeplan.go) reads.
type stateFindResponse struct {
	Source   string      `json:"source"`
	Complete bool        `json:"complete"`
	Records  []changeDTO `json:"records"`
}

// find serves GET /api/v1/changes/find?name=<name>, the one route that
// crosses the project boundary: every project's record of that name, so a
// caller that cannot tolerate ambiguity refuses a multi-record answer. An
// unknown name is empty records at 200, never 404; no name is a 400.
func (h *changeHandler) find(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "missing name parameter")
		return
	}

	changes, err := h.store.FindChangesByName(r.Context(), name)
	if err != nil {
		status, msg := mapStoreError(h.logger, "find changes by name", err)
		writeError(w, status, msg)
		return
	}

	dtos := make([]changeDTO, len(changes))
	for i, c := range changes {
		dtos[i] = toDTO(c)
	}
	writeJSON(w, http.StatusOK, stateFindResponse{Source: "store", Complete: true, Records: dtos})
}

// changeHeadDTO is one row of the heads route's answer.
type changeHeadDTO struct {
	ProjectKey string `json:"projectKey"`
	Name       string `json:"name"`
	State      string `json:"state"`
	UpdatedAt  string `json:"updatedAt"`
	UpdatedBy  string `json:"updatedBy"`
}

type changeHeadsResponse struct {
	Rows []changeHeadDTO `json:"rows"`
}

// heads serves GET /api/v1/changes/heads?project=<project>[&prefix=<name>]:
// the project's open changes, or with prefix every change named prefix or
// "<prefix>-...", FINISHED included, names and states only. A request without
// project is a 400.
func (h *changeHandler) heads(w http.ResponseWriter, r *http.Request) {
	values := r.URL.Query()
	project := values.Get("project")
	if project == "" {
		writeError(w, http.StatusBadRequest, "missing project parameter")
		return
	}
	projectKey, err := resolveProjectParam(r.Context(), h.store, project)
	if err != nil {
		writeParseOrStoreError(w, h.logger, "resolve project for change heads", err)
		return
	}

	heads, err := h.store.ListChangeHeads(r.Context(), projectKey, values.Get("prefix"))
	if err != nil {
		status, msg := mapStoreError(h.logger, "list change heads", err)
		writeError(w, status, msg)
		return
	}

	rows := make([]changeHeadDTO, len(heads))
	for i, c := range heads {
		rows[i] = changeHeadDTO{
			ProjectKey: c.ProjectKey,
			Name:       c.Name,
			State:      string(c.State),
			UpdatedAt:  c.UpdatedAt.UTC().Format(time.RFC3339Nano),
			UpdatedBy:  c.UpdatedBy,
		}
	}
	writeJSON(w, http.StatusOK, changeHeadsResponse{Rows: rows})
}
