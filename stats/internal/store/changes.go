package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// State is one of the three pipeline states, in the order the monotonic
// rule allows them to advance.
type State string

const (
	StateStarted    State = "STARTED"
	StateInProgress State = "IN_PROGRESS"
	StateFinished   State = "FINISHED"
)

// ErrMonotonicViolation is returned by PutChange when the write's state is
// earlier in the pipeline than the state already stored. Callers must be
// able to tell this apart from a transport failure: it is a correct
// refusal, not an error to retry or fall back on.
var ErrMonotonicViolation = errors.New("store: refused: write would move state backwards")

// ErrChangeNotFound is returned by GetChange when no record exists for the
// given project and name.
var ErrChangeNotFound = errors.New("store: change not found")

// ErrInvalidState is returned by PutChange for a state other than the three
// canonical ones, or Withdrawn with a State other than StateFinished. It is
// malformed input, distinct from ErrMonotonicViolation, a refused backwards move.
var ErrInvalidState = errors.New("store: invalid state")

// ErrInvalidMainCheckoutPath is returned by PutChange when c.ProjectKey
// names a project that does not yet exist and c.MainCheckoutPath is empty.
// The project row cannot be bootstrapped without it, and accepting an empty
// value would permanently poison the row instead of surfacing the caller's
// mistake.
var ErrInvalidMainCheckoutPath = errors.New("store: main checkout path required to create a new project")

// validStates is the closed set State.IsValid checks c.State against.
var validStates = map[State]bool{
	StateStarted:    true,
	StateInProgress: true,
	StateFinished:   true,
}

// IsValid reports whether s is one of the three canonical pipeline states.
func (s State) IsValid() bool {
	return validStates[s]
}

// Change is the whole state record for one change. PutChange renders every
// field of it — a field left at its zero value is stored as absent, never
// treated as "leave the stored value alone".
type Change struct {
	ProjectKey string
	// MainCheckoutPath bootstraps the project row when it does not yet
	// exist. It is ignored once the project row is present.
	MainCheckoutPath string

	Name  string
	State State

	// Withdrawn marks a record the withdrawal route terminated: a change
	// abandoned before planning, closed FINISHED rather than archived.
	// Refused on any write whose State is not StateFinished — see
	// PutChange's invariant beside ErrInvalidState.
	Withdrawn bool

	Branch    *string
	Worktrees json.RawMessage
	JiraIssue *string
	PRURL     *string

	UpdatedAt time.Time
	UpdatedBy string
}

// ensureProject bootstraps the project row inside tx, refusing one with no
// checkout path. ON CONFLICT DO NOTHING makes a losing concurrent first writer a
// silent no-op, where check-then-insert would hit a unique violation.
func ensureProject(ctx context.Context, tx pgx.Tx, projectKey, mainCheckoutPath string) error {
	var createdProjectKey string
	err := tx.QueryRow(ctx, `
		INSERT INTO projects (project_key, main_checkout_path)
		VALUES ($1, $2)
		ON CONFLICT (project_key) DO NOTHING
		RETURNING project_key
	`, projectKey, mainCheckoutPath).Scan(&createdProjectKey)
	switch {
	case err == nil:
		// This call created the project row. Refuse it -- rolling back the
		// whole transaction, including this insert -- if it did so with no
		// usable checkout path.
		if mainCheckoutPath == "" {
			return fmt.Errorf("%w: project %q", ErrInvalidMainCheckoutPath, projectKey)
		}
		return nil
	case errors.Is(err, pgx.ErrNoRows):
		// The project already existed (or another concurrent writer just
		// created it); this call's mainCheckoutPath, if any, is ignored.
		return nil
	default:
		return fmt.Errorf("store: create project %s: %w", projectKey, err)
	}
}

// PutChange writes the whole record: a field c leaves zero overwrites the stored
// value. It creates the project row if absent (ErrInvalidMainCheckoutPath if the
// path is empty) and refuses a non-canonical state with ErrInvalidState.
// ErrMonotonicViolation refuses an earlier pipeline state, or the same state with
// an earlier UpdatedAt: UpdatedAt orders first, state breaks ties, so a late
// re-run never overwrites a newer record. The one step back allowed is a later
// STARTED over a withdrawn record.
func (s *Store) PutChange(ctx context.Context, c Change) error {
	if !c.State.IsValid() {
		return fmt.Errorf("%w: %q", ErrInvalidState, c.State)
	}
	// The withdrawal marker pairs with FINISHED and nothing else: the only
	// writer is the withdrawal route, whose single write moves the record
	// to FINISHED with the flag set. Same refusal class as an invalid
	// state — malformed input, definitive on retry — so it reuses the
	// sentinel rather than minting a third one.
	if c.Withdrawn && c.State != StateFinished {
		return fmt.Errorf("%w: withdrawn requires state %q, got %q", ErrInvalidState, StateFinished, c.State)
	}

	worktrees := c.Worktrees
	if worktrees == nil {
		worktrees = json.RawMessage(`{}`)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: begin PutChange: %w", err)
	}
	// Rollback after a successful Commit is a documented no-op in pgx; its
	// error carries nothing actionable here, so it is discarded explicitly
	// rather than checked.
	defer func() { _ = tx.Rollback(ctx) }()

	// Bootstrap the project row atomically -- see ensureProject's own doc
	// comment for why this is a single INSERT ... ON CONFLICT DO NOTHING
	// RETURNING rather than a separate SELECT EXISTS.
	if err := ensureProject(ctx, tx, c.ProjectKey, c.MainCheckoutPath); err != nil {
		return err
	}

	var id int64
	err = tx.QueryRow(ctx, `
		INSERT INTO changes (
			project_key, name, state, withdrawn, branch, worktrees,
			jira_issue, pr_url, updated_at, updated_by
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8, $9, $10
		)
		ON CONFLICT (project_key, name) DO UPDATE SET
			state      = EXCLUDED.state,
			withdrawn  = EXCLUDED.withdrawn,
			branch     = EXCLUDED.branch,
			worktrees  = EXCLUDED.worktrees,
			jira_issue = EXCLUDED.jira_issue,
			pr_url     = EXCLUDED.pr_url,
			updated_at = EXCLUDED.updated_at,
			updated_by = EXCLUDED.updated_by
		WHERE state_rank(EXCLUDED.state) > state_rank(changes.state)
		   OR (state_rank(EXCLUDED.state) = state_rank(changes.state)
		       AND EXCLUDED.updated_at > changes.updated_at)
		   OR (changes.withdrawn AND EXCLUDED.state = 'STARTED'
		       AND EXCLUDED.updated_at > changes.updated_at)
		RETURNING id
	`,
		c.ProjectKey, c.Name, string(c.State), c.Withdrawn, c.Branch, worktrees,
		c.JiraIssue, c.PRURL, c.UpdatedAt, c.UpdatedBy,
	).Scan(&id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrMonotonicViolation
		}
		return fmt.Errorf("store: put change %s/%s: %w", c.ProjectKey, c.Name, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: commit PutChange: %w", err)
	}
	return nil
}

// GetChange returns the record for the given project and change name, or
// ErrChangeNotFound if none exists.
func (s *Store) GetChange(ctx context.Context, projectKey, name string) (Change, error) {
	c, err := scanChange(s.pool.QueryRow(ctx, `
		SELECT project_key, name, state, withdrawn, branch, worktrees,
		       jira_issue, pr_url, updated_at, updated_by
		FROM changes
		WHERE project_key = $1 AND name = $2
	`, projectKey, name))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Change{}, ErrChangeNotFound
		}
		return Change{}, fmt.Errorf("store: get change %s/%s: %w", projectKey, name, err)
	}

	return c, nil
}

// FinishedAtByChange returns each FINISHED change's finish instant: the later of
// updated_at and its last stage run's end (an open run counts its start), because
// retired /flow-fast runs wrote FINISHED at kickoff. Unfinished or unknown ids are
// absent; an empty list answers an empty map without a query.
func (s *Store) FinishedAtByChange(ctx context.Context, changeIDs []int64) (map[int64]time.Time, error) {
	finished := make(map[int64]time.Time)
	if len(changeIDs) == 0 {
		return finished, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT c.id, GREATEST(c.updated_at, MAX(COALESCE(s.ended_at, s.started_at)))
		   FROM changes c LEFT JOIN stage_runs s ON s.change_id = c.id
		  WHERE c.id = ANY($1) AND c.state = 'FINISHED'
		  GROUP BY c.id`, changeIDs)
	if err != nil {
		return nil, fmt.Errorf("store: finished at by change: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id int64
			at time.Time
		)
		if err := rows.Scan(&id, &at); err != nil {
			return nil, fmt.Errorf("store: finished at by change: %w", err)
		}
		finished[id] = at
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: finished at by change: %w", err)
	}
	return finished, nil
}

// ListChanges returns every change of every project, ordered by project
// then name.
func (s *Store) ListChanges(ctx context.Context) ([]Change, error) {
	return s.changesWhere(ctx, "", "list changes")
}

// FindChangesByName returns every project's record named name. Records are
// keyed by project and name together, so one name may
// legitimately match more than one project's row and the answer is every
// matching row, never one -- a caller that cannot tolerate ambiguity
// refuses on a multi-record answer rather than picking one.
func (s *Store) FindChangesByName(ctx context.Context, name string) ([]Change, error) {
	return s.changesWhere(ctx, "WHERE c.name = $1", "find changes named "+name, name)
}

func (s *Store) changesWhere(ctx context.Context, where, what string, args ...any) ([]Change, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.project_key, c.name, c.state, c.withdrawn, c.branch, c.worktrees,
		       c.jira_issue, c.pr_url, c.updated_at, c.updated_by
		FROM changes c
		`+where+`
		ORDER BY c.project_key, c.name`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: %s: %w", what, err)
	}
	defer rows.Close()

	var changes []Change
	for rows.Next() {
		c, err := scanChange(rows)
		if err != nil {
			return nil, fmt.Errorf("store: %s: scan: %w", what, err)
		}
		changes = append(changes, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: %s: %w", what, err)
	}
	return changes, nil
}

// ChangeHead is one change's identity and pipeline state -- what a caller
// enumerating changes by name needs, without the live board's per-change
// task, dispatch and cost enrichment.
type ChangeHead struct {
	ProjectKey string
	Name       string
	State      State
	UpdatedAt  time.Time
	UpdatedBy  string
}

// ListChangeHeads lists projectKey's changes, newest update first: the open ones
// with prefix "", else all, FINISHED included, named prefix or "<prefix>-...".
// It is one plain read, without LiveStateBoard's per-change enrichment.
func (s *Store) ListChangeHeads(ctx context.Context, projectKey, prefix string) ([]ChangeHead, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT project_key, name, state, updated_at, updated_by
		FROM changes
		WHERE project_key = $1
		  AND CASE WHEN $2 = '' THEN state <> 'FINISHED'
		           ELSE name = $2 OR starts_with(name, $2 || '-') END
		ORDER BY updated_at DESC, name
	`, projectKey, prefix)
	if err != nil {
		return nil, fmt.Errorf("store: list change heads for %s: %w", projectKey, err)
	}
	defer rows.Close()

	var out []ChangeHead
	for rows.Next() {
		var h ChangeHead
		var state string
		if err := rows.Scan(&h.ProjectKey, &h.Name, &state, &h.UpdatedAt, &h.UpdatedBy); err != nil {
			return nil, fmt.Errorf("store: list change heads for %s: scan: %w", projectKey, err)
		}
		h.State = State(state)
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list change heads for %s: %w", projectKey, err)
	}
	return out, nil
}

// ProjectKeySuffixPattern matches the "-" plus eight lowercase hex characters
// that disambiguate same-named checkouts, valid in both Go and PostgreSQL.
// This package's SQL and internal/api/stats.go's looksLikeProjectKey build from
// it; stats/web/src/lib/projectLabel.ts must keep its own copy in step.
const ProjectKeySuffixPattern = `-[0-9a-f]{8}$`

// projectKeysByDisplayNameQuery is built from ProjectKeySuffixPattern, keeping
// the single source of truth visible next to the query.
var projectKeysByDisplayNameQuery = fmt.Sprintf(`
	SELECT project_key
	FROM projects
	WHERE regexp_replace(project_key, '%s', '') = $1
	ORDER BY project_key
`, ProjectKeySuffixPattern)

// ProjectKeysByDisplayName returns every project key equal to displayName once
// ProjectKeySuffixPattern's suffix is removed, as projectLabel.ts does in the
// client. None means no such project; more than one is ambiguous, which
// internal/api turns into a 400 naming the candidates.
func (s *Store) ProjectKeysByDisplayName(ctx context.Context, displayName string) ([]string, error) {
	rows, err := s.pool.Query(ctx, projectKeysByDisplayNameQuery, displayName)
	if err != nil {
		return nil, fmt.Errorf("store: project keys by display name %q: %w", displayName, err)
	}
	defer rows.Close()

	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("store: project keys by display name %q: scan: %w", displayName, err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: project keys by display name %q: %w", displayName, err)
	}
	return keys, nil
}

func scanChange(row pgx.Row) (Change, error) {
	var (
		c         Change
		state     string
		worktrees []byte
	)
	if err := row.Scan(
		&c.ProjectKey, &c.Name, &state, &c.Withdrawn, &c.Branch, &worktrees,
		&c.JiraIssue, &c.PRURL, &c.UpdatedAt, &c.UpdatedBy,
	); err != nil {
		return Change{}, err
	}
	c.State = State(state)
	c.Worktrees = json.RawMessage(worktrees)
	return c, nil
}
