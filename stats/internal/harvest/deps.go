package harvest

import (
	"context"
	"encoding/json"
	"time"
)

// DispatchAgentStamper fills an empty agent_id on the dispatch row a launch
// names -- the automatic capture of the id the harness reports at launch.
// The store implementation fills only a row whose agent_id is empty and
// reports whether it stamped, so a hand-typed id always wins and a
// launch whose row is absent or already named changes nothing.
//
// Defined here, at the consumer, per go-interface-design, like every
// other interface in this file: internal/harvest never imports
// internal/store, and *store.Store satisfies this with no adapter once
// the store's stamp methods exist.
type DispatchAgentStamper interface {
	// StampLoopDispatchAgent fills an empty agent_id on the latest row
	// recorded under a fix-loop key alone (AgentLaunch.LoopKey): a loop
	// row's begin is never a transcript command, so no session token
	// reaches the watcher with it.
	StampLoopDispatchAgent(ctx context.Context, key, agentID string) (stamped bool, err error)
	// StampSessionDispatchAgent fills an empty agent_id on the latest row
	// recorded under key in session sessionID -- the row a launch's
	// description names (AgentLaunch.Key).
	StampSessionDispatchAgent(ctx context.Context, sessionID, key, agentID string) (stamped bool, err error)
	// EndAgentDispatch ends, outcome completed at endedAt, every row
	// carrying agentID begun by endedAt that is open or ended earlier -- an
	// Antigravity subagent's rows, which no hook ever ends
	// (Watcher.syncAntigravityAgent).
	EndAgentDispatch(ctx context.Context, agentID string, endedAt time.Time) (ended bool, err error)
	// ReopenAgentDispatch clears the end of every row carrying agentID that
	// ended before at: the agent acted again after its final response.
	ReopenAgentDispatch(ctx context.Context, agentID string, at time.Time) (reopened bool, err error)
	// OpenAgentDispatchIDs lists, in id order, up to limit distinct
	// Antigravity agent ids after the id after that open rows carry
	// (Watcher.sweepAntigravityEnds pages through them).
	OpenAgentDispatchIDs(ctx context.Context, after string, limit int) ([]string, error)
}

// Deps is everything a Watcher needs beyond its root, its sink and its
// Attributor. It is one required parameter rather than a set of
// functional options: each of the interfaces it composes
// is optional in a type signature but mandatory in practice --
// production supplies exactly one real implementation of each, and all
// of them come from the same *store.Store -- so an omitted option
// compiled, tested green, and ran inert. Twice.
//
// Composing the interfaces rather than restating their methods is what makes
// a missing dependency a compile error too: adding a method to any
// constituent breaks every implementation that has not grown it.
type Deps interface {
	Pricer
	DispatchMetricsSink
	AgentWindowSource
	DispatchAgentStamper
	// MarkDispatchUnattributed stamps the one row id with reason, never a
	// row carrying tokens -- the dispatch-meta give-up.
	MarkDispatchUnattributed(ctx context.Context, id int64, reason string) error
}

// AgentWindowSource answers which dispatch rows carry an agentId -- the
// agent-file attribution pass's source (attributeAgentFileRecords). One
// resumed agent shares its agentId across several dispatch rows, and the
// split that separates their usage reads the rows back ordered by
// (started_at, id); the store query carrying that contract is
// store.Store.DispatchWindowsForAgent (internal/store/records.go).
//
// Returned directly as harvest.DispatchWindow, so *store.Store satisfies
// this interface with no adapter, and internal/harvest keeps importing nothing
// from internal/store.
type AgentWindowSource interface {
	DispatchWindowsForAgent(ctx context.Context, agentID string) ([]DispatchWindow, error)
}

// NoDeps satisfies Deps with a no-op for every method: zero values,
// nil errors, nothing recorded. It is exported for tests -- a test
// that needs no dependency passes NoDeps{}, and a test that needs one
// embeds NoDeps and overrides that single method.
//
// A daemon must never wire this. cmd/flowd/wiring_test.go's
// TestDaemonWiresTheRealStore is what says so.
type NoDeps struct{}

// Price is a no-op: it prices nothing and never fails.
func (NoDeps) Price(ctx context.Context, stageRunID int64) error {
	return nil
}

// MergeDispatchMetrics merges nothing and never fails.
func (NoDeps) MergeDispatchMetrics(ctx context.Context, dispatchID int64, patch json.RawMessage) error {
	return nil
}

// MarkDispatchUnattributed stamps nothing and never fails.
func (NoDeps) MarkDispatchUnattributed(ctx context.Context, id int64, reason string) error {
	return nil
}

// DispatchWindowsForAgent always reports no dispatch windows.
func (NoDeps) DispatchWindowsForAgent(ctx context.Context, agentID string) ([]DispatchWindow, error) {
	return nil, nil
}

// StampLoopDispatchAgent stamps nothing and reports false.
func (NoDeps) StampLoopDispatchAgent(ctx context.Context, key, agentID string) (stamped bool, err error) {
	return false, nil
}

// StampSessionDispatchAgent stamps nothing and reports false.
func (NoDeps) StampSessionDispatchAgent(ctx context.Context, sessionID, key, agentID string) (stamped bool, err error) {
	return false, nil
}

// EndAgentDispatch never ends a row.
func (NoDeps) EndAgentDispatch(ctx context.Context, agentID string, endedAt time.Time) (ended bool, err error) {
	return false, nil
}

// ReopenAgentDispatch never reopens a row.
func (NoDeps) ReopenAgentDispatch(ctx context.Context, agentID string, at time.Time) (reopened bool, err error) {
	return false, nil
}

// OpenAgentDispatchIDs lists no agent.
func (NoDeps) OpenAgentDispatchIDs(ctx context.Context, after string, limit int) ([]string, error) {
	return nil, nil
}
