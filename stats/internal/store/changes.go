package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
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

// ErrInvalidState is returned by PutChange when c.State is not one of the
// three canonical pipeline states, or when a record carries Withdrawn with
// a State other than StateFinished (the withdrawn marker pairs with
// FINISHED and nothing else). It is distinct from
// ErrMonotonicViolation: an invalid state is malformed input, never a
// correct refusal of a backwards move, and callers must be able to tell the
// two apart.
var ErrInvalidState = errors.New("store: invalid state")

// ErrInvalidMainCheckoutPath is returned by PutChange when c.ProjectKey
// names a project that does not yet exist and c.MainCheckoutPath is empty.
// The project row cannot be bootstrapped without it, and accepting an empty
// value would permanently poison the row instead of surfacing the caller's
// mistake.
var ErrInvalidMainCheckoutPath = errors.New("store: main checkout path required to create a new project")

// ErrInvalidMergeBase is returned by PutChange when a c.Repos entry
// records a merge base that is neither absent -- a nil MergeBase, meaning
// none recorded -- nor a 40-character lowercase hexadecimal sha. Like
// ErrInvalidState it is a fault in the caller's own content rather than a
// correct refusal, and errors.Is must be able to tell it apart from both:
// from ErrInvalidState, because a different field of the same payload is
// what is malformed, and from ErrMonotonicViolation, which reports a
// well-formed write arriving out of order. Retrying the identical
// payload produces the identical refusal.
var ErrInvalidMergeBase = errors.New("store: invalid merge base")

// mergeBasePattern is the only shape a recorded merge base may take: a
// 40-character lowercase hexadecimal sha, exactly as git prints one.
// Uppercase is excluded deliberately rather than folded -- every producer
// in the pipeline is `git merge-base`, which emits lowercase, so an
// uppercase value is a hand-edit and worth reporting as one.
//
// stats/cmd/flow/state.go carries this same pattern for the CLI's own
// check, and the duplication is deliberate rather than an oversight: the
// two are independent defences at opposite ends of the write path
// (design.md, "Where a merge base is refused"), and sharing one constant
// would make cmd/flow import this package, pulling the store and pgx
// into the CLI's dependency graph for a single regular expression.
var mergeBasePattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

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

	Branch            *string
	Worktrees         json.RawMessage
	ArtifactURL       *string
	JiraIssue         *string
	PlanningEffort    *string
	Models            json.RawMessage
	ReviewPanelRoster *string
	PRURL             *string

	// Repos is the set of repositories this change affects. It follows the
	// same whole-object rule as every other field of Change: a repository
	// stored for this change but absent from Repos is removed on write. A
	// change confined to c.ProjectKey's own repository leaves this nil or
	// empty. c.ProjectKey itself names only the project whose state
	// directory owns this record -- it is not the list of affected
	// repositories, and Repos must not be mistaken for a derivative of it.
	Repos []Repo

	UpdatedAt time.Time
	UpdatedBy string
}

// ensureProject bootstraps the project row inside tx, refusing to create
// one with no checkout path. Shared by PutChange and insertPlanStageRun.
//
// INSERT ... ON CONFLICT DO NOTHING RETURNING tells us, in one round trip,
// whether *this* call was the one that created the row. A separate SELECT
// EXISTS followed by a conditional INSERT would be check-then-act -- two
// concurrent first-writers for the same brand-new project could both
// observe "absent" and both attempt the INSERT, and the loser would hit a
// bare unique-violation instead of a typed error. ON CONFLICT DO NOTHING
// makes the losing writer's INSERT a silent no-op at the database level,
// so no caller ever sees that violation.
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

// PutChange renders the whole record: every field of c is written, and a
// field c leaves at its zero value overwrites whatever was stored, exactly
// as a whole-object write must. The project row is created if absent, using
// c.MainCheckoutPath — which PutChange refuses with
// ErrInvalidMainCheckoutPath if empty and the project does not yet exist,
// rather than silently persisting an unusable row. The write is refused
// with ErrInvalidState if c.State is not one of the three canonical states,
// and with ErrInvalidMergeBase if any c.Repos entry records a merge base
// that is not a sha. Both content checks run before the transaction opens,
// so a refusal has nothing to roll back.
//
// A write is refused with ErrMonotonicViolation when it would move the
// record backwards in either dimension the design names: to a state
// earlier in the pipeline than the one stored, or — at the *same* state —
// to a c.UpdatedAt earlier than the one already recorded. c.UpdatedAt is
// the primary ordering and the pipeline state is only the tiebreaker
// (design.md, "conflicts resolve by updatedAt, with the monotonic-state
// rule as the tiebreaker"); a naive state-rank-only guard would let two
// same-state writes apply in either order and let the chronologically
// older one silently overwrite the newer record's fields -- exactly what a
// write re-run after a lost response, arriving out of order, would do. The
// one step
// back allowed is a later STARTED over a withdrawn record: a dropped loop
// started again under the same name.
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

	// Before the transaction opens, so a refusal cannot leave a partial
	// write behind to be rolled back. c.Repos already arrives sorted by
	// RepoRoot from internal/api's reposFromWorktrees, so a payload
	// carrying several bad values names the same one on every run without
	// this loop sorting anything itself.
	for _, r := range c.Repos {
		if r.MergeBase != nil && !mergeBasePattern.MatchString(*r.MergeBase) {
			return fmt.Errorf("%w: repo %s: %q is neither null nor a 40-character lowercase hex sha", ErrInvalidMergeBase, r.RepoRoot, *r.MergeBase)
		}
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
			project_key, name, state, withdrawn, branch, worktrees, artifact_url,
			jira_issue, planning_effort, models, review_panel_roster,
			pr_url, updated_at, updated_by
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14
		)
		ON CONFLICT (project_key, name) DO UPDATE SET
			state               = EXCLUDED.state,
			withdrawn           = EXCLUDED.withdrawn,
			branch              = EXCLUDED.branch,
			worktrees           = EXCLUDED.worktrees,
			artifact_url        = EXCLUDED.artifact_url,
			jira_issue          = EXCLUDED.jira_issue,
			planning_effort     = EXCLUDED.planning_effort,
			models              = EXCLUDED.models,
			review_panel_roster = EXCLUDED.review_panel_roster,
			pr_url              = EXCLUDED.pr_url,
			updated_at          = EXCLUDED.updated_at,
			updated_by          = EXCLUDED.updated_by
		WHERE state_rank(EXCLUDED.state) > state_rank(changes.state)
		   OR (state_rank(EXCLUDED.state) = state_rank(changes.state)
		       AND EXCLUDED.updated_at > changes.updated_at)
		   OR (changes.withdrawn AND EXCLUDED.state = 'STARTED'
		       AND EXCLUDED.updated_at > changes.updated_at)
		RETURNING id
	`,
		c.ProjectKey, c.Name, string(c.State), c.Withdrawn, c.Branch, worktrees, c.ArtifactURL,
		c.JiraIssue, c.PlanningEffort, c.Models, c.ReviewPanelRoster,
		c.PRURL, c.UpdatedAt, c.UpdatedBy,
	).Scan(&id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrMonotonicViolation
		}
		return fmt.Errorf("store: put change %s/%s: %w", c.ProjectKey, c.Name, err)
	}

	// A plan session (0023_plan_sessions.sql) recorded against this
	// change's jira_issue before this change existed attaches now -- the
	// backfill counterpart of insertPlanStageRun's own attach-at-insert
	// when the change already exists at BeginStage time.
	if c.JiraIssue != nil && *c.JiraIssue != "" {
		if _, err := tx.Exec(ctx, `
			UPDATE stage_runs SET change_id = $1
			WHERE change_id IS NULL AND project_key = $2 AND jira_key = $3
		`, id, c.ProjectKey, *c.JiraIssue); err != nil {
			return fmt.Errorf("store: attach plan sessions to %s/%s: %w", c.ProjectKey, c.Name, err)
		}
	}

	// The repository set is written on this same transaction, before
	// Commit, so a reader can never observe the change row with a
	// half-written -- or stale -- repository set: both land together or
	// neither does.
	if err := replaceChangeRepos(ctx, tx, id, c.Repos); err != nil {
		return fmt.Errorf("store: put change repos %s/%s: %w", c.ProjectKey, c.Name, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: commit PutChange: %w", err)
	}
	return nil
}

// GetChange returns the record for the given project and change name, or
// ErrChangeNotFound if none exists. The returned Change's Repos field is
// populated from change_repos exactly as PutChange wrote it.
func (s *Store) GetChange(ctx context.Context, projectKey, name string) (Change, error) {
	c, err := scanChange(s.pool.QueryRow(ctx, `
		SELECT project_key, name, state, withdrawn, branch, worktrees, artifact_url,
		       jira_issue, planning_effort, models, review_panel_roster,
		       pr_url, updated_at, updated_by
		FROM changes
		WHERE project_key = $1 AND name = $2
	`, projectKey, name))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Change{}, ErrChangeNotFound
		}
		return Change{}, fmt.Errorf("store: get change %s/%s: %w", projectKey, name, err)
	}

	repos, err := s.ListChangeRepos(ctx, projectKey, name)
	if err != nil {
		return Change{}, fmt.Errorf("store: get change repos %s/%s: %w", projectKey, name, err)
	}
	c.Repos = repos

	return c, nil
}

// FinishedAtByChange returns the finish instant for each of changeIDs whose
// change is FINISHED, withdrawn or not: the later of its updated_at and its
// last stage run's end (a still-open run counts its start), because
// /flow-fast writes FINISHED at kickoff and marks its stages after it
// (decision finish-instant-latest-of-state-and-runs, superseding
// finish-instant-store-lookup's updated_at alone). An unfinished or unknown
// id is absent from the map. Harvest attribution reads it to bound the
// last-begun-stage fallback at the change's finish. An empty list answers an
// empty map without a query.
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

// ListChanges returns every change recorded for projectKey, in name order,
// with no filtering, search or paging beyond that project scope -- every
// matching row, always. It exists only because tasks 2 and 2.1's tests
// already depend on this exact signature; it is a thin wrapper around
// QueryChanges (a project filter, a name sort, and Query.NoLimit) rather
// than a second SQL path, so the two can never drift against each other.
//
// New callers should reach for QueryChanges directly -- it is the one that
// filters, searches, sorts and pages, and this wrapper's unbounded result
// is very much the exception, not the model to copy.
func (s *Store) ListChanges(ctx context.Context, projectKey string) ([]Change, error) {
	changes, _, err := s.QueryChanges(ctx, Query{
		Filters: []Filter{{Field: "project", Op: OpEq, Value: projectKey}},
		Sort:    []SortKey{{Field: "name"}},
		Limit:   NoLimit,
	})
	if err != nil {
		return nil, fmt.Errorf("store: list changes for %s: %w", projectKey, err)
	}
	return changes, nil
}

// FindChangesByName returns every project's record named name. Records are
// keyed by project and name together (skills/flow-contracts/core.md), so one name may
// legitimately match more than one project's row and the answer is every
// matching row, never one -- a caller that cannot tolerate ambiguity
// refuses on a multi-record answer rather than picking one. Like
// ListChanges it is a thin wrapper around QueryChanges (a name filter with
// no project predicate, a project sort for deterministic output, NoLimit)
// rather than a second SQL path.
func (s *Store) FindChangesByName(ctx context.Context, name string) ([]Change, error) {
	changes, _, err := s.QueryChanges(ctx, Query{
		Filters: []Filter{{Field: "name", Op: OpEq, Value: name}},
		Sort:    []SortKey{{Field: "project"}},
		Limit:   NoLimit,
	})
	if err != nil {
		return nil, fmt.Errorf("store: find changes named %s: %w", name, err)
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

// ListChangeHeads lists projectKey's changes, newest update first. With
// prefix "" it returns the open (non-FINISHED) ones; otherwise every change,
// FINISHED included, named prefix or "<prefix>-...". One plain read of the
// changes table: the CLI's `state list` and its prefix resolver call this
// instead of LiveStateBoard, whose enrichment of every historic change is
// what the web board pays for.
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

// ProjectKeySuffixPattern is the regular expression, in POSIX/RE2 syntax
// (valid both as a Go regexp and as a PostgreSQL regexp_replace pattern),
// that matches the trailing "-" plus exactly eight lowercase hexadecimal
// characters a project key carries to disambiguate two same-named
// checkouts (The change record, skills/flow-contracts/core.md).
//
// This package's own SQL (below) and internal/api/stats.go's
// looksLikeProjectKey both build their pattern from this one constant
// (panel round 1, F1) rather than keeping a second, silently-driftable
// copy in the same Go module -- unlike stats/web/src/lib/projectLabel.ts,
// which is a real language boundary this constant cannot reach across:
// that TypeScript copy is the one duplicate that must stay a duplicate,
// and its own doc comment names this constant's Go twin by file path for
// exactly the reason this one names it back.
const ProjectKeySuffixPattern = `-[0-9a-f]{8}$`

// projectKeysByDisplayNameQuery is built from ProjectKeySuffixPattern via
// fmt.Sprintf, not a query parameter: PostgreSQL's regexp_replace takes its
// pattern as a plain SQL argument like any other, so binding it as $2
// alongside displayName's $1 would work equally well, but building the
// query text once here keeps the single source of truth visible next to
// the query it derives, without adding a second bound parameter whose
// only caller ever passes the same fixed literal.
var projectKeysByDisplayNameQuery = fmt.Sprintf(`
	SELECT project_key
	FROM projects
	WHERE regexp_replace(project_key, '%s', '') = $1
	ORDER BY project_key
`, ProjectKeySuffixPattern)

// ProjectKeysByDisplayName returns every project key whose display name --
// project_key with ProjectKeySuffixPattern's suffix removed -- equals
// displayName. It is the server-side twin of
// stats/web/src/lib/projectLabel.ts: the same suffix, anchored at the end
// the same way, trimmed here in SQL instead of in the client, so the two
// sides agree on what a key "displays as" by construction rather than by
// keeping a comment in sync.
//
// Zero results means no project has that display name. More than one
// means the name is ambiguous -- two projects share a basename and differ
// only in the disambiguating hash -- which internal/api's resolution
// helper (stats/internal/api/stats.go) turns into a 400 naming the
// candidates, rather than picking one silently.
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

// QueryChanges returns the page of changes matching q -- its filters,
// free-text search, sort and page -- against the fixed allowlist in
// query.go, along with the total count of matching rows (ignoring q's
// page, for a caller building pagination controls). A field named in q
// that query.go's allowlist does not recognise rejects the request with
// ErrUnknownField before any query runs, per the query-allowlist design
// decision: this is the entry point task 11 builds a Query from request
// parameters and calls.
//
// The count and the page are read inside one transaction, opened with
// queryTxOptions() -- see its doc comment for why REPEATABLE READ is
// load-bearing here (a write landing between the count and the page, even
// on the same still-open transaction, would otherwise make total disagree
// with what the page actually contains) and why the 40001 serialization
// failure that isolation level can raise cannot occur on this read-only
// transaction. Drift *across* separate calls is inherent to offset
// pagination and is not what this guards; drift *within* one is the bug
// this closes.
//
// Each returned Change's Repos field is populated inside that same
// transaction, from one extra query per distinct project represented in
// the page -- changeReposByName, exactly as the pre-QueryChanges ListChanges
// used it -- rather than one query per row, so a wide page never becomes an
// N+1.
func (s *Store) QueryChanges(ctx context.Context, q Query) ([]Change, int, error) {
	where, whereArgs, order, orderArgs, err := q.buildClauses(changeQueryable)
	if err != nil {
		return nil, 0, err
	}

	tx, err := s.pool.BeginTx(ctx, queryTxOptions())
	if err != nil {
		return nil, 0, fmt.Errorf("store: query changes: begin: %w", err)
	}
	// Rollback after a successful Commit is a documented no-op in pgx; its
	// error carries nothing actionable here, so it is discarded explicitly
	// rather than checked.
	defer func() { _ = tx.Rollback(ctx) }()

	var total int
	countSQL := "SELECT COUNT(*) FROM changes c " + where
	if err := tx.QueryRow(ctx, countSQL, whereArgs...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: query changes: count: %w", err)
	}

	args := append(append([]any{}, whereArgs...), orderArgs...)
	limitClause := ""
	if !q.unlimited() {
		limit, offset := q.limit(), q.offset()
		args = append(args, limit, offset)
		limitClause = fmt.Sprintf("LIMIT $%d OFFSET $%d", len(whereArgs)+len(orderArgs)+1, len(whereArgs)+len(orderArgs)+2)
	}

	sqlText := fmt.Sprintf(`
		SELECT c.project_key, c.name, c.state, c.withdrawn, c.branch, c.worktrees, c.artifact_url,
		       c.jira_issue, c.planning_effort, c.models, c.review_panel_roster,
		       c.pr_url, c.updated_at, c.updated_by
		FROM changes c
		%s
		%s
		%s
	`, where, order, limitClause)

	rows, err := tx.Query(ctx, sqlText, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: query changes: %w", err)
	}
	defer rows.Close()

	var changes []Change
	for rows.Next() {
		c, err := scanChange(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("store: query changes: scan: %w", err)
		}
		changes = append(changes, c)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("store: query changes: %w", err)
	}

	projectKeys := make(map[string]bool, len(changes))
	for _, c := range changes {
		projectKeys[c.ProjectKey] = true
	}
	for pk := range projectKeys {
		reposByName, err := changeReposByName(ctx, tx, pk)
		if err != nil {
			return nil, 0, fmt.Errorf("store: query changes: repos for %s: %w", pk, err)
		}
		for i := range changes {
			if changes[i].ProjectKey == pk {
				changes[i].Repos = reposByName[changes[i].Name]
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, 0, fmt.Errorf("store: query changes: commit: %w", err)
	}

	return changes, total, nil
}

// rowScanner is satisfied by both pgx.Row (QueryRow) and pgx.Rows (Query),
// so scanChange serves both GetChange and ListChanges.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanChange(row rowScanner) (Change, error) {
	var (
		c         Change
		state     string
		worktrees []byte
		models    []byte
	)
	if err := row.Scan(
		&c.ProjectKey, &c.Name, &state, &c.Withdrawn, &c.Branch, &worktrees, &c.ArtifactURL,
		&c.JiraIssue, &c.PlanningEffort, &models, &c.ReviewPanelRoster,
		&c.PRURL, &c.UpdatedAt, &c.UpdatedBy,
	); err != nil {
		return Change{}, err
	}
	c.State = State(state)
	c.Worktrees = json.RawMessage(worktrees)
	if models != nil {
		c.Models = json.RawMessage(models)
	}
	return c, nil
}
