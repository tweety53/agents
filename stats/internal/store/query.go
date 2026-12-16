package store

import (
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/tweety53/agents/stats/internal/records"
)

// projectKeyExpr is the store's one spelling of a stage run's project key:
// the owning change's key. Every site that spells this expression references
// this constant, so the filter path and the reported path cannot drift.
const projectKeyExpr = "c.project_key"

// reviewerRoleSQL, implementerRoleSQL and panelFixRoleSQL test whether
// dispatch d's role folds to that records.Class.
var (
	reviewerRoleSQL    = roleClassSQL("reviewer")
	implementerRoleSQL = roleClassSQL("implementer")
	panelFixRoleSQL    = roleClassSQL("panel-fix")
)

// roleClassSQL is "d.role IN (...)" over records.ClassRoles(class); the roles
// are package constants, never request text.
func roleClassSQL(class string) string {
	roles := records.ClassRoles(class)
	for i, r := range roles {
		roles[i] = "'" + r + "'"
	}
	return "d.role IN (" + strings.Join(roles, ", ") + ")"
}

// stageRunCostExpr is a stage run's cost: its metrics' cost_usd when that is
// a JSON number, else NULL -- never a cast error on a malformed bag. Every
// whole-life and period cost total (LiveStateBoard) reads it.
const stageRunCostExpr = "CASE WHEN jsonb_typeof(sr.metrics->'cost_usd') = 'number' THEN (sr.metrics->>'cost_usd')::float8 END"

// StageRunFilter selects stage runs by equality on the fields it names; a
// zero field is no constraint. Results are ordered by start time, then id.
// Every column is a package-authored constant and every value is a bound
// parameter, so no request text reaches SQL.
type StageRunFilter struct {
	// ProjectKey matches the run's effective project (projectKeyExpr).
	ProjectKey string
	// ChangeName matches the owning change's name.
	ChangeName   string
	Command      string
	Stage        string
	SessionID    string
	SessionToken string
	// RequestN matches the /flow-interactive request the run worked on.
	RequestN *int
	// OpenOnly keeps only runs with no ended_at.
	OpenOnly bool
	// Newest orders newest first (started_at, then id, descending), so a
	// bounded page holds the latest runs; otherwise oldest first.
	Newest bool
	// Limit and Offset page the result; Limit 0 returns every match.
	Limit  int
	Offset int
}

// where renders f's conditions and their bound arguments.
func (f StageRunFilter) where() (string, []any) {
	var conds []string
	var args []any
	eq := func(expr string, v any) {
		args = append(args, v)
		conds = append(conds, fmt.Sprintf("%s = $%d", expr, len(args)))
	}
	if f.ProjectKey != "" {
		eq(projectKeyExpr, f.ProjectKey)
	}
	if f.ChangeName != "" {
		eq("c.name", f.ChangeName)
	}
	if f.Command != "" {
		eq("sr.command", f.Command)
	}
	if f.Stage != "" {
		eq("sr.stage", f.Stage)
	}
	if f.SessionID != "" {
		eq("sr.session_id", f.SessionID)
	}
	if f.SessionToken != "" {
		eq("sr.session_token", f.SessionToken)
	}
	if f.RequestN != nil {
		eq("sr.request_n", *f.RequestN)
	}
	if f.OpenOnly {
		conds = append(conds, "sr.ended_at IS NULL")
	}
	if len(conds) == 0 {
		return "", nil
	}
	return "WHERE " + strings.Join(conds, " AND "), args
}

// queryTxOptions is the transaction every count-then-page read opens.
// REPEATABLE READ gives the count and the page one snapshot, so a write
// landing between the two statements cannot make total disagree with the
// page; read-only rules out the 40001 serialization failure that level can
// raise for a writing transaction.
func queryTxOptions() pgx.TxOptions {
	return pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
}
