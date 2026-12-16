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
// GET and PUT exchange. Field names match the change record contract's own
// vocabulary (design.md: "changes carries the current change record field for
// field, which is what makes the contract rewrite mechanical").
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

// validateWorktrees refuses a worktrees value that is not the change record
// contract's `{"<absolute worktree path>": "<merge base or null>"}` object,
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

// put serves PUT /api/v1/changes/{project}/{name}. It sends the whole
// record to the store -- store.Change.PutChange already renders every
// field, so a field this handler leaves at its zero value overwrites
// whatever was stored, exactly as the change record contract's whole-object
// write rule requires.
//
// A client-side timeout on this call is not knowable to the client -- the
// write may have landed in the store before the response was lost, so
// re-running the same write has to be safe. It is, but not because the retry silently re-applies:
// store.PutChange's guard (see its own doc comment) orders writes by
// state and, at equal state, strictly by UpdatedAt, so a *second*
// application of the exact same Change -- same state, same UpdatedAt -- is
// itself refused with ErrMonotonicViolation, exactly as a write superseded
// by someone else's later change would be. That refusal is the safe
// outcome, not a failure: the record is already correct, nothing was lost,
// and there is nothing left to apply.
//
// ErrMonotonicViolation therefore covers two situations a caller cannot
// tell apart from the error alone, and must not need to:
//   - a genuinely superseded write, where some other, later write already
//     moved the record forward;
//   - a benign duplicate, where this exact entry already landed and is
//     being retried.
//
// Both leave the record correct, which is why one sentinel for both cases
// is the right design rather than a gap -- neither case is an error the
// caller needs to act on.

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

// find serves GET /api/v1/changes/find?name=<name> -- the one route that
// crosses the project boundary. Records are keyed by project and name
// together (skills/flow-contracts/core.md), so the answer is every
// project's record for that name, never one, and a caller that cannot
// tolerate ambiguity refuses on a multi-record answer rather than picking.
// An unknown name is an empty records array at 200 -- never a 404, which
// here would mean "no such route" rather than "no such record". A request
// carrying no name at all is a 400.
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
// "<prefix>-...", FINISHED included -- names and states only
// (store.ListChangeHeads). It is the CLI's enumeration route; the web
// board's enriched rows stay on GET /api/v1/stats/state-board. A request
// without project is a 400.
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
