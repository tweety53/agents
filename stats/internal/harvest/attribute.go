package harvest

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Window is one stage run's identity and attribution interval, and nothing else.
// A message belongs to it when its SessionID matches and its Timestamp falls in
// the half-open [StartedAt, EndedAt), so a message on the seam of two
// back-to-back windows goes to the one starting; EndedAt nil means still open.
// A message no window contains is fallbackWindow's to place.
type Window struct {
	StageRunID int64
	// Attempt breaks a tie between open windows of one session that start at
	// the same instant.
	Attempt   int
	SessionID string
	StartedAt time.Time
	EndedAt   *time.Time
	// ChangeFinishedAt is the owning change's finish instant -- its
	// updated_at once FINISHED -- which bounds the last-begun-stage
	// fallback (fallbackWindow). Nil while the change is unfinished or the
	// run belongs to no change, and then the fallback is unbounded.
	ChangeFinishedAt *time.Time
	// Abandoned is true for a run SweepAbandoned closed (outcome 'abandoned').
	Abandoned bool
}

// intervalContains reports whether ts falls in the half-open [startedAt,
// endedAt), a nil endedAt meaning still open. Both window grains share it
// because they must agree. The end is exclusive so a record on the seam of two
// back-to-back windows resolves to the one starting.
func intervalContains(startedAt time.Time, endedAt *time.Time, ts time.Time) bool {
	if ts.Before(startedAt) {
		return false
	}
	if endedAt != nil && !ts.Before(*endedAt) {
		return false
	}
	return true
}

// contains reports whether ts falls inside w's half-open attribution
// interval [StartedAt, EndedAt), as intervalContains defines it.
func (w Window) contains(ts time.Time) bool {
	return intervalContains(w.StartedAt, w.EndedAt, ts)
}

// WindowSource answers which stage windows exist for a session, open and closed:
// a harvest batch can lag behind an end mark. A run the sweeper closed as
// "abandoned" is as eligible as any other, or a crashed session's spend is lost.
// Defined at the consumer: this package never imports internal/store, so it is
// testable with no database.
type WindowSource interface {
	WindowsForSession(ctx context.Context, sessionID string) ([]Window, error)
}

// Bucket is one accumulation of token figures. CacheCreation is the collapsed
// total and always equals CacheCreation5m + CacheCreation1h +
// CacheCreationUnknown. CacheCreationUnknown holds messages whose split was not
// known: store.Store.Price records it but never prices it. The three split fields
// are omitted when zero, which jsonb_deep_add sums the same as zero.
type Bucket struct {
	Input                int64 `json:"input"`
	Output               int64 `json:"output"`
	CacheCreation        int64 `json:"cache_creation"`
	CacheCreation5m      int64 `json:"cache_creation_5m,omitempty"`
	CacheCreation1h      int64 `json:"cache_creation_1h,omitempty"`
	CacheCreationUnknown int64 `json:"cache_creation_unknown,omitempty"`
	CacheRead            int64 `json:"cache_read"`
	Thinking             int64 `json:"thinking"`
}

func (b *Bucket) add(u Usage) {
	b.Input += u.InputTokens
	b.Output += u.OutputTokens
	b.Thinking += u.ThinkingTokens
	b.CacheCreation += u.CacheCreationInputTokens
	if u.CacheSplitKnown {
		b.CacheCreation5m += u.CacheCreation5mTokens
		b.CacheCreation1h += u.CacheCreation1hTokens
	} else {
		b.CacheCreationUnknown += u.CacheCreationInputTokens
	}
	b.CacheRead += u.CacheReadInputTokens
}

// TokenDelta is the usage found in one batch of newly read records, split into
// main-thread and sidechain buckets. It is never a running total:
// store.Store.CommitHarvestBatch adds it to what Postgres holds, in the same
// transaction that advances the transcript's consumed byte offset.
type TokenDelta struct {
	Main      Bucket `json:"main"`
	Sidechain Bucket `json:"sidechain"`
}

func (t *TokenDelta) bucket(sidechain bool) *Bucket {
	if sidechain {
		return &t.Sidechain
	}
	return &t.Main
}

// upsertBucket replaces the value at key in *m with combine's result, allocating
// the map if nil. combine receives V's zero value when key was absent.
func upsertBucket[K comparable, V any](m *map[K]V, key K, combine func(V) V) {
	if *m == nil {
		*m = make(map[K]V)
	}
	(*m)[key] = combine((*m)[key])
}

// Delta is what Attribute computes for one touched stage run. Total is the
// whole-run token delta, the source of the metrics bag's top-level "tokens" key.
// Models breaks the same records out by model ("models.<model>.tokens"). A record
// with no model counts in Total only, never under an "unknown" or "" key, so
// Models sums to at most Total.
type Delta struct {
	Total  TokenDelta
	Models map[string]TokenDelta
	// Dispatches is the same records broken out by agentId, feeding
	// "dispatches.<agentId>"; encodePatches adds the descriptors. A record
	// with no agentId has no entry here, never a "" key.
	Dispatches map[string]TokenDelta
	// Signals is the same batch's records, signal or usage alike, folded into
	// observability counters split main/sidechain as Total is. It feeds the
	// metrics bag's top-level "signals" key.
	Signals SignalsDelta
	// DispatchSignals is the signals of each agentId-carrying record, keyed by
	// agentId and feeding "dispatches.<agentId>.signals".
	DispatchSignals map[string]Signals
	// DispatchModels is each dispatch's exact model ID in this batch, by
	// agentId -- its newest record's message.model, last-write-wins like
	// Speed -- so a dispatch row reads "opus-5.5", not the recorded intent
	// "opus" alone.
	DispatchModels map[string]string
	// Speed is the last non-empty Usage.Speed among this stage run's records in
	// this batch, last-write-wins; empty when none carried one.
	Speed string
	// Effort is the last non-empty Record.Effort among this stage run's
	// main-session records in this batch, last-write-wins like Speed.
	// Sidechain records are skipped: a dispatch's effort is its own, read
	// from its served_efforts signal, never the session's.
	Effort string
}

// ModelBucket is one model's contribution to a stage run's metrics bag, under
// "models.<model>". store.Store.Price adds a "cost_usd" sibling later; the
// harvester never writes cost.
type ModelBucket struct {
	Tokens TokenDelta `json:"tokens"`
}

// DispatchBucket is one dispatch's contribution under "dispatches.<agentId>".
// Tokens sum under jsonb_deep_add; the descriptors come from the transcript's
// meta sidecar and are omitted when there is none. A descriptor must never be a
// JSON number: jsonb_deep_add would sum it on every re-send. So SpawnDepth is a
// *string, nil meaning no sidecar and "0" a real top-level dispatch.
type DispatchBucket struct {
	Tokens      TokenDelta `json:"tokens"`
	AgentType   string     `json:"agent_type,omitempty"`
	Description string     `json:"description,omitempty"`
	Model       string     `json:"model,omitempty"`
	// ModelVersion is the exact model ID the dispatch's records carried
	// (Delta.DispatchModels): a string leaf, last-write-wins.
	ModelVersion string  `json:"modelVersion,omitempty"`
	SpawnDepth   *string `json:"spawn_depth,omitempty"`
	// Signals is a dispatch's own observability counters.
	Signals *Signals `json:"signals,omitempty"`
}

// MetricsPatch is the JSON shape a harvest batch is added into a stage run's
// metrics bag as, by jsonb_deep_add: numeric leaves sum (tokens overall, per
// model and per dispatch) and every other leaf, such as Effort, is
// last-write-wins. A run's model is whichever keys Models carries.
type MetricsPatch struct {
	Tokens TokenDelta `json:"tokens"`
	// ModelVersion is a dispatch's exact model ID, from its newest
	// attributed line's message.model (model-version-split): a string leaf,
	// so jsonb_deep_add keeps the last write.
	ModelVersion string                    `json:"modelVersion,omitempty"`
	Models       map[string]ModelBucket    `json:"models,omitempty"`
	Dispatches   map[string]DispatchBucket `json:"dispatches,omitempty"`
	// Signals is a stage run's or a dispatch's own observability counters,
	// nested under "signals" alongside "tokens".
	Signals *SignalsDelta `json:"signals,omitempty"`
	Effort  string        `json:"effort,omitempty"`
	// Speed is the top-level "speed" key, which store.Store.Price reads to
	// price a run's models at fast-mode rates. Last-write-wins, like Effort.
	Speed string `json:"speed,omitempty"`
}

// Attributor assigns parsed transcript records to open stage windows and
// computes the per-stage-run token delta each one contributes. It never
// writes anywhere -- see Watcher (watcher.go) for how a computed delta
// reaches Postgres, atomically alongside the offset that makes it safe
// to compute the same way twice.
type Attributor struct {
	windows WindowSource
}

// NewAttributor builds an Attributor over windows -- a narrow,
// consumer-defined interface, so a caller can pass a fake with no database at all.
func NewAttributor(windows WindowSource) *Attributor {
	return &Attributor{windows: windows}
}

// Attribute assigns each record to the window of its session containing its
// timestamp, else to the one fallbackWindow picks, and returns one Delta per
// touched stage run. A record with neither is not attributed. It keeps no state
// between calls: not double-counting is the caller's job, by committing deltas
// and the consumed offset in one transaction.
func (a *Attributor) Attribute(ctx context.Context, records []Record) (map[int64]Delta, error) {
	deltas := make(map[int64]Delta)
	if len(records) == 0 {
		return deltas, nil
	}

	bySession, sessionOrder := groupBySession(records)

	for _, sessionID := range sessionOrder {
		windows, err := a.windows.WindowsForSession(ctx, sessionID)
		if err != nil {
			return nil, fmt.Errorf("harvest: windows for session %s: %w", sessionID, err)
		}
		for _, r := range bySession[sessionID] {
			w, ok := bestWindow(windows, r.Timestamp)
			if !ok {
				if w, ok = fallbackWindow(windows, r.Timestamp); !ok {
					continue
				}
			}
			d := deltas[w.StageRunID]
			d.Signals.bucket(r.IsSidechain).add(r)
			if r.AgentID != "" {
				upsertBucket(&d.DispatchSignals, r.AgentID, func(s Signals) Signals { s.add(r); return s })
			}
			if r.Signal != nil {
				deltas[w.StageRunID] = d
				continue
			}
			d.Total.bucket(r.IsSidechain).add(r.Usage)
			if r.Usage.Speed != "" {
				d.Speed = r.Usage.Speed
			}
			if r.Effort != "" && !r.IsSidechain {
				d.Effort = r.Effort
			}
			if r.Model != "" {
				// The key is canonical lowercase: rollout files carry both
				// "GLM-5.3-Flash" and "glm-5.3-flash" within one session, and a
				// spelling with no pricing row withholds the run's total cost.
				upsertBucket(&d.Models, strings.ToLower(r.Model), func(td TokenDelta) TokenDelta {
					td.bucket(r.IsSidechain).add(r.Usage)
					return td
				})
			}
			if r.AgentID != "" {
				upsertBucket(&d.Dispatches, r.AgentID, func(td TokenDelta) TokenDelta {
					td.bucket(r.IsSidechain).add(r.Usage)
					return td
				})
				if r.Model != "" {
					upsertBucket(&d.DispatchModels, r.AgentID, func(string) string { return strings.ToLower(r.Model) })
				}
			}
			deltas[w.StageRunID] = d
		}
	}

	return deltas, nil
}

// groupBySession indexes records by session id, skipping any record with no
// session at all -- a record whose session is unknown belongs to no window
// by definition. It returns the index together with the order the sessions
// were first seen, so the caller iterates deterministically rather than
// over Go's randomised map order.
func groupBySession(records []Record) (map[string][]Record, []string) {
	bySession := make(map[string][]Record)
	var sessionOrder []string
	for _, r := range records {
		if r.SessionID == "" {
			continue
		}
		if _, ok := bySession[r.SessionID]; !ok {
			sessionOrder = append(sessionOrder, r.SessionID)
		}
		bySession[r.SessionID] = append(bySession[r.SessionID], r)
	}
	return bySession, sessionOrder
}

// bestWindow returns the window containing ts with the latest StartedAt, the
// higher Attempt breaking a same-instant tie, so the result does not depend on
// input order. Latest start wins so that a stale open window left by a dropped
// end mark does not outrank the stage actually running. It decides before
// fallbackWindow, even over a later-started window that already ended.
func bestWindow(windows []Window, ts time.Time) (Window, bool) {
	return latestWindow(windows, func(w Window) bool { return w.contains(ts) })
}

// fallbackWindow returns, for a message no window contains, the window that
// began last at or before ts (higher Attempt on a tie), provided ts is before
// that window's change finished. A message before every window's start finds
// none: what a session did before its first mark is not the run's.
func fallbackWindow(windows []Window, ts time.Time) (Window, bool) {
	return latestWindow(windows, func(w Window) bool {
		return !w.StartedAt.After(ts) && (w.ChangeFinishedAt == nil || ts.Before(*w.ChangeFinishedAt))
	})
}

// latestWindow returns, among the windows eligible accepts, the one with
// the latest StartedAt, the higher Attempt on a same-instant tie -- the one
// ordering bestWindow and fallbackWindow share. A window that is neither
// later nor higher never replaces the current best, so the result does not
// depend on input order.
func latestWindow(windows []Window, eligible func(Window) bool) (Window, bool) {
	var (
		best  Window
		found bool
	)
	for _, w := range windows {
		if !eligible(w) {
			continue
		}
		if !found || w.StartedAt.After(best.StartedAt) ||
			(w.StartedAt.Equal(best.StartedAt) && w.Attempt > best.Attempt) {
			best = w
			found = true
		}
	}
	return best, found
}

// DispatchWindow is one recorded subagent dispatch's identity and span, as
// the row carries it. AgentID is the harness's own identifier for the
// subagent; it alone decides which rows an agent's usage can go to, and
// StartedAt splits that usage where a resumed agent has several rows
// (attributeAgentFileRecords). EndedAt nil means the dispatch is still open.
type DispatchWindow struct {
	DispatchID int64
	AgentID    string
	StartedAt  time.Time
	EndedAt    *time.Time
}

// DispatchDelta is one dispatch's contribution from a single agent-file
// batch: its token delta and its observability counters, both summed over
// the sidechain records credited to it.
type DispatchDelta struct {
	Tokens  TokenDelta
	Signals Signals
	// ModelVersion is the newest attributed record's model, "" when no
	// record named one (model-version-split).
	ModelVersion string
	// Effort is an Antigravity child's served model suffix (EffortServed).
	// A Claude dispatch's effort is its subagent type's, and stays "".
	Effort  string
	modelAt time.Time
}

// noteModel keeps the newest non-empty model among the records credited
// to d.
func (d *DispatchDelta) noteModel(r Record) {
	if r.Model != "" && !r.Timestamp.Before(d.modelAt) {
		d.ModelVersion, d.modelAt = r.Model, r.Timestamp
		if r.EffortServed && r.Effort != "" {
			d.Effort = r.Effort
		}
	}
}

// patch is d's metrics patch, the one shape every dispatch merge writes.
func (d DispatchDelta) patch() MetricsPatch {
	return MetricsPatch{Tokens: d.Tokens, Signals: &SignalsDelta{Sidechain: d.Signals}, ModelVersion: d.ModelVersion, Effort: d.Effort}
}

// attributeAgentFileRecords sums an agent file's sidechain records onto that
// agent's dispatch windows, keyed by dispatch row id; windows must be ordered by
// (started_at, id). A record joins the latest window starting at or before it,
// and one before every start goes to the first, so a late hand-typed start loses
// no spend. Non-sidechain records and an empty window list contribute nothing.
func attributeAgentFileRecords(windows []DispatchWindow, records []Record) map[int64]DispatchDelta {
	deltas := make(map[int64]DispatchDelta)
	if len(windows) == 0 || len(records) == 0 {
		return deltas
	}

	for _, r := range records {
		if !r.IsSidechain {
			continue
		}
		row := windows[0]
		for _, w := range windows {
			if !w.StartedAt.After(r.Timestamp) {
				row = w
			}
		}
		d := deltas[row.DispatchID]
		d.Signals.add(r)
		if r.Signal == nil {
			d.Tokens.Sidechain.add(r.Usage)
			d.noteModel(r)
		}
		deltas[row.DispatchID] = d
	}

	return deltas
}
