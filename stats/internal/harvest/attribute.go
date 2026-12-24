package harvest

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Window is one stage run's identity and attribution interval -- exactly
// as much as attribution needs to know, and nothing about metrics
// already recorded or the owning change's other fields. A message
// belongs to a Window when its SessionID matches and its Timestamp falls
// in the half-open interval [StartedAt, EndedAt) -- EndedAt nil means
// "still open", per design.md's "Harvesting" section. A message no window
// of its session contains belongs to the window that began last before it,
// up to ChangeFinishedAt -- fallbackWindow's rule.
//
// The interval is deliberately half-open, not closed on both ends: a
// message timestamped exactly at one window's EndedAt, which also equals
// the next window's StartedAt (the ordinary case for two back-to-back
// stages with no gap), must resolve to exactly one window, not both.
// Closed-on-both-ends would let it match either, with the tie falling to
// whatever order WindowsForSession happened to return -- an incidental
// SQL ORDER BY, never a stated rule (task 9's post-commit review, finding
// F4). Half-open assigns that boundary message to the window that is
// *starting*, which matches the convention design.md's statistics API
// already commits to for a different boundary (period edges): "a stage
// run straddling a period boundary is attributed by its start instant".
// Treating a window's own start instant as the one that claims a tie is
// the same rule applied one level down, so the two conventions cannot
// disagree with each other once the statistics API inherits this one.
type Window struct {
	StageRunID int64
	// Attempt breaks a tie when a message's timestamp falls inside more
	// than one *open* window for the same session simultaneously -- see
	// bestWindow's own doc comment for when that can happen (design.md,
	// "A replayed begin mark can open a second attempt"). This is a
	// different situation from the boundary case above: two genuinely
	// concurrent open windows, not two adjacent closed ones, so the
	// half-open interval does not resolve it by itself.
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

// intervalContains reports whether ts falls inside the half-open
// attribution interval [startedAt, endedAt), with a nil endedAt meaning the
// interval is still open and so contains every instant at or after its
// start.
//
// THIS IS THE ONLY STATEMENT OF THAT RULE, and it is shared by both window
// grains on purpose rather than by coincidence. Window.contains and
// DispatchWindow.contains were byte-for-byte identical, including the
// open-interval case, and the two must agree: an open stage window and an
// open dispatch window are the same claim about the same transcript, and a
// correction applied to one grain but not the other would leave attribution
// answering the same question two ways. Elsewhere in this file duplication
// is defended (bestDispatchWindow says why it is not bestWindow), because
// those two rules genuinely differ. This one does not differ at all.
//
// The end is exclusive so that a record timestamped exactly on the seam
// between two back-to-back windows resolves to exactly one of them -- the
// one that is starting. Window's own doc comment carries the full reasoning
// and the convention it inherits from; DispatchWindow's says why the case
// is if anything more routine at that grain.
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
// interval [StartedAt, EndedAt) -- see Window's own doc comment for why
// the end is exclusive, and intervalContains for the rule itself.
func (w Window) contains(ts time.Time) bool {
	return intervalContains(w.StartedAt, w.EndedAt, ts)
}

// WindowSource answers which stage windows exist for a session -- both
// still-open ones (EndedAt nil) and ones that have since closed, because
// a harvest batch can lag behind an end mark and a message's timestamp
// can still fall inside a window that closed before this batch ran.
//
// This is a deliberate choice, not an oversight, for task 10's sweeper
// too: a stage run the sweeper has already closed with outcome
// "abandoned" is exactly as eligible a target for a late-arriving harvest
// batch as one closed by a genuine `stage end`, because closing either
// way sets the same EndedAt this interface's contains() check reads --
// SweepAbandoned (internal/store) sets ended_at to the next stage of the
// change's start, or the sweep's own instant when none began, so any message truly written inside [StartedAt, ended_at)
// really was spent during that stage's window regardless of how the
// window came to close. Excluding abandoned runs here would mean a
// session that crashed after doing real, chargeable work loses that
// spend from the record entirely -- worse than recording it against a
// stage whose outcome says "abandoned", which is the honest fact anyway.
// A message arriving after the sweep's own EndedAt goes, like any other
// message that misses every window, to the window that began last before
// it, up to the change's finish (fallbackWindow, decision
// gap-spend-to-last-begun-stage) -- the same rule SweepAbandoned already
// follows when it ends an abandoned run at the next stage's start.
//
// Defined here, at the consumer, per go-interface-design: internal/harvest
// never imports internal/store, so this package -- and
// TestHarvestNeedsNoDatabase in particular -- is testable with nothing
// but a fake satisfying this one method, no PostgreSQL required. The
// daemon wires a real implementation backed by store.Store.QueryStageRuns
// (cmd/flowd/main.go).
type WindowSource interface {
	WindowsForSession(ctx context.Context, sessionID string) ([]Window, error)
}

// Bucket is one accumulation of token figures -- design.md's metrics bag
// table, minus the keys that are not derived from usage (cost_usd,
// duration_ms, and so on, which other writers own).
//
// CacheCreation keeps its original meaning and its name: the collapsed
// total, unchanged from before task 23, that task 24's aggregations
// already read. CacheCreation5m and CacheCreation1h are the same total
// split by which rate actually applied (task 23) -- for any message whose
// usage.cache_creation object was present (Usage.CacheSplitKnown), its
// contribution lands in exactly one of the two, so
// CacheCreation == CacheCreation5m + CacheCreation1h + CacheCreationUnknown
// always holds, and CacheCreation == CacheCreation5m + CacheCreation1h
// holds whenever CacheCreationUnknown is zero -- every message in this
// bucket carried a known split. CacheCreationUnknown accumulates the
// collapsed total from messages whose split was *not* known: real,
// measured spend that store.Store.Price must still record but must never
// price, because guessing which of the two rates applied is a 37.5%-to-60%
// error in whichever direction is wrong (task 23's own plan-provenance
// note). All three cache-creation fields omit themselves from the JSON
// encoding when zero (jsonb_deep_add, 0001_schema.sql, sums
// numeric leaves at any depth -- an absent key contributes nothing to that
// sum, exactly like a zero would, so omitting it changes no total; it
// only keeps a batch that saw no unknown-split usage from ever writing a
// "cache_creation_unknown" key at all).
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

// TokenDelta is the usage found in *one batch* of newly read records,
// split into main-thread and sidechain buckets -- design.md's
// "tokens.main"/"tokens.sidechain" split, so a dispatching command's own
// cost is distinguishable from what it dispatched.
//
// TokenDelta is always just one batch's contribution, never a running
// total: Watcher hands it to store.Store.CommitHarvestBatch (via the
// HarvestSink interface, watcher.go), which adds it onto whatever
// Postgres already holds for that stage run's metrics -- in the same
// transaction that advances the transcript's consumed byte offset. This
// package itself never needs to know, remember, or recompute a
// cumulative total: Postgres is the only place one exists, and the
// offset advancing alongside it is what makes replaying a batch, or not
// replaying it, always the correct choice (see watcher.go's own doc
// comment on CommitHarvestBatch's atomicity -- task 9's post-commit
// review, findings F1 and its follow-up).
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

// upsertBucket looks up the current value for key in *m -- lazily
// allocating the map first if *m is nil, exactly like a plain map
// assignment to a nil map would panic without this check -- passes it to
// combine, and stores combine's result back under key. combine receives
// V's zero value when key was not yet present in the map.
//
// Used by Attribute's per-model and per-dispatch token accumulation
// (below), where combine is a genuine accumulator (bucket().add() onto
// whatever TokenDelta was already there for this stage run's batch so
// far) -- nil-check, lazy make, get-or-zero, mutate, store back, done
// once instead of twice, with each call site's own key and mutation left
// entirely to it: this helper merges no two maps together and changes
// what neither of them records.
//
// encodePatches (watcher.go) used to call this too (F24, this change's
// own review panel), for its per-model and per-dispatch metrics-patch
// construction -- but that combine never actually read the zero value it
// was handed: it built a fresh ModelBucket or DispatchBucket from
// scratch every time, since its destination map starts nil on every
// call. That made the code read as accumulation it never performed, so
// F35 (pass 7 of this change's own review panel) replaced those two call
// sites with a plain nil-check-and-assign instead of this helper --
// upsertBucket now serves only the two sites that genuinely accumulate.
func upsertBucket[K comparable, V any](m *map[K]V, key K, combine func(V) V) {
	if *m == nil {
		*m = make(map[K]V)
	}
	(*m)[key] = combine((*m)[key])
}

// Delta is what Attribute computes for one touched stage run: Total is
// the whole-run token delta -- unchanged in meaning from what this type
// used to be on its own, and still the sole source of the metrics bag's
// top-level "tokens" key, which every existing aggregation reads. Models
// is the same messages broken out a second way, by the model each
// message's own transcript line carried, keyed by that model string and
// feeding the metrics bag's "models.<model>.tokens" key (task 22).
//
// A record whose message carried no model contributes to Total but to
// no entry in Models -- never to a fabricated "unknown" or "" key. Doing
// otherwise would let unmeasured usage masquerade as a real model choice
// the moment it reached a UI dropdown, which is the absence-is-never-zero
// rule broken at its source (MetricsPatch's own doc comment says the
// same thing from the encoding side).
//
// Models is always a subset of what Total accounts for: because both are
// filled from the same records in the same pass (Attribute's loop below),
// summing every entry in Models reproduces Total exactly for a run whose
// every record carried a model, and falls short of it by exactly the
// no-model records' contribution otherwise -- never more, never
// mismatched.
type Delta struct {
	Total  TokenDelta
	Models map[string]TokenDelta
	// Dispatches is the same messages broken out a third way, by the
	// agentId each subagent transcript line carries, keyed by
	// that agentId and feeding the metrics bag's "dispatches.<agentId>"
	// key (encodePatches, watcher.go, adds that dispatch's descriptors
	// alongside these token figures -- Attribute itself sees only
	// records, never a transcript path, so it has no descriptors to add).
	//
	// This is Models' own rule (this doc comment, above) applied to a
	// second key: a record whose message carried no agentId -- every
	// parent-session message -- contributes to Total and, when it carries
	// a model, to Models, but to no entry here, never a fabricated ""
	// key. Dispatches is always a subset of what Total accounts for,
	// filled from the same records in the same pass as Total and Models.
	Dispatches map[string]TokenDelta
	// Signals is the same batch's records folded into observability
	// counters (task 5), split main/sidechain exactly as Total is --
	// Signals.bucket(r.IsSidechain).add(r) runs for every record, signal
	// or usage alike, so it is the whole-run observability figure the
	// metrics bag's top-level "signals" key carries.
	Signals SignalsDelta
	// DispatchSignals is Dispatches' own rule (this doc comment, above)
	// applied to Signals instead of TokenDelta: a record carrying an
	// agentId contributes to this map, keyed by that agentId, feeding
	// the metrics bag's "dispatches.<agentId>.signals" key -- always a
	// subset of the sidechain figures Signals.Sidechain accounts for,
	// since every agentId-carrying record is a sidechain record.
	DispatchSignals map[string]Signals
	// DispatchModels is each dispatch's exact model ID in this batch, by
	// agentId -- its newest record's message.model, last-write-wins like
	// Speed -- so a dispatch row reads "opus-5.5", not the recorded intent
	// "opus" alone.
	DispatchModels map[string]string
	// Speed is the last non-empty Usage.Speed seen among this stage run's
	// records in this batch -- last-write-wins, the same rule Effort
	// already documents for MetricsPatch, and correct for the same
	// reason: a stage run's speed setting does not change message to
	// message in the ordinary case, so the latest observation is as good
	// a record of it as any, and never worse than leaving it unset. Empty
	// when no record in this batch carried a speed at all.
	Speed string
	// Effort is the last non-empty Record.Effort among this stage run's
	// main-session records in this batch, last-write-wins like Speed.
	// Sidechain records are skipped: a dispatch's effort is its own, read
	// from its served_efforts signal, never the session's.
	Effort string
}

// ModelBucket is one model's contribution to a stage run's metrics bag,
// nested under "models.<model>" -- currently just the token totals that
// model's own messages carried, mirroring MetricsPatch's own "tokens"
// key one level down (task 22, Delta's own doc comment explains why the
// per-model split exists at all). store.Store.Price (internal/store,
// pricing.go) later adds a "cost_usd" sibling to this same object; the
// harvester itself never writes cost.
type ModelBucket struct {
	Tokens TokenDelta `json:"tokens"`
}

// DispatchBucket is one dispatch's contribution to a stage run's metrics
// bag, nested under "dispatches.<agentId>" -- ModelBucket's own shape
// (above) extended with that dispatch's own descriptors, read
// from its transcript's sibling meta sidecar by ReadDispatchMeta
// (transcript.go) and threaded through by encodePatches (watcher.go),
// which alone knows which file a batch of records came from; Attribute
// never sees a transcript path, only records, so it cannot fill these in
// itself.
//
// AgentType, Description, Model and SpawnDepth all omit themselves from
// the JSON encoding, rather than writing an empty string or an absent
// depth, when no sidecar was found for this dispatch's transcript --
// the same absence-is-never-a-value rule DispatchMeta's own doc comment
// states, applied one level down at the metrics-bag encoding. All four
// descriptors resolve last-write-wins under jsonb_deep_add
// (0001_schema.sql) while Tokens' nested leaves sum -- exactly
// what a dispatch whose token figures grow across batches, but whose
// descriptors never change once its sidecar is written, needs. That
// requires every descriptor to reach jsonb_deep_add as something other
// than a JSON *number*: the function's own rule is "sum two numbers at
// the same key, else b replaces a" (0001_schema.sql), so a
// numeric leaf never resolves last-write-wins at all -- it accumulates.
// AgentType, Description and Model are strings on the wire already, so
// this holds for them for free; SpawnDepth needs its own encoding to get
// there (below).
//
// SpawnDepth is a *string in Go, not a *int (F23, this change's own
// review panel: a *int forced the dispatchBucketWire shadow struct plus
// hand-written MarshalJSON/UnmarshalJSON this file used to carry, purely
// to encode one field as a string, with no production reader anywhere in
// this repository that ever needed it back as an int -- every call site
// that sets it already holds a plain int locally, from ReadDispatchMeta's
// DispatchMeta.SpawnDepth, and converts with strconv.Itoa at the point of
// construction). A pointer, not a plain string, because a genuine
// top-level dispatch's sidecar carries "spawnDepth":0, a real, measured
// fact -- indistinguishable from "no sidecar was found" if this field's
// zero value and its absent value collapsed together, which `omitempty`
// on a plain string cannot prevent (Go's encoding/json omits an empty
// string exactly as readily as an unset one). A pointer's own zero value
// is nil, distinct from a pointer to "0", so `omitempty` on a *string
// omits only genuine absence, never a present-and-zero depth. AgentType,
// Description and Model do not share this hazard: none of them has a
// legitimate empty-string value coming out of ReadDispatchMeta
// (transcript.go) -- an agent type, a description and a model name are
// never recorded as "" by a sidecar that exists, so an empty string
// there really does mean "no sidecar", exactly as omitempty already
// treats it.
//
// SpawnDepth is a JSON *string* ("0", "1", ...) rather than a JSON
// number (F12, pass 2 of this change's own review panel) precisely so
// encoding/json's ordinary struct handling suffices, with no custom
// Marshal/Unmarshal needed: a dispatch harvested across N ordinary
// cycles has encodePatches (watcher.go) re-send this same constant value
// on every one of them (its own "if hasMeta" branch runs unconditionally,
// every commit, not once), and a plain JSON number at that key would
// make jsonb_deep_add sum it N times over instead of resolving
// last-write-wins like every other descriptor -- silent, unbounded, and
// specific to this one field. jsonb_deep_add itself is deliberately
// unchanged -- summing numeric leaves is correct and load-bearing for
// every token figure this same function merges. Decoding a corrupted
// spawn_depth (an unquoted number where a string is expected) is still
// rejected, not silently accepted: encoding/json itself refuses to
// unmarshal a JSON number into a Go string field, so that guarantee
// costs this type nothing extra to keep.
type DispatchBucket struct {
	Tokens      TokenDelta `json:"tokens"`
	AgentType   string     `json:"agent_type,omitempty"`
	Description string     `json:"description,omitempty"`
	Model       string     `json:"model,omitempty"`
	// ModelVersion is the exact model ID the dispatch's records carried
	// (Delta.DispatchModels): a string leaf, last-write-wins.
	ModelVersion string  `json:"modelVersion,omitempty"`
	SpawnDepth   *string `json:"spawn_depth,omitempty"`
	// Signals is a dispatch's own observability counters (task 5),
	// mirroring Tokens one field over -- Delta.DispatchSignals' own doc
	// comment says where this comes from.
	Signals *Signals `json:"signals,omitempty"`
}

// MetricsPatch is the JSON shape a harvest batch's results are added into
// a stage run's metrics bag as, via store.Store.CommitHarvestBatch's
// jsonb_deep_add. Tokens is the whole-run total (unchanged meaning from
// before task 22: every existing aggregation over the metrics bag's
// top-level "tokens" key keeps working); Models is the same batch's
// records broken out by model, additive per model exactly like Tokens is
// additive overall, so two batches touching the same run and the same
// model sum rather than replace with no merge code and no migration
// (0001_schema.sql sums numeric leaves at any depth). Dispatches
// is the same batch's records broken out a third way, by agentId
// -- additive per dispatch's Tokens exactly like Models is
// additive per model, with that dispatch's descriptors resolved
// last-write-wins alongside it (DispatchBucket's own doc comment).
// Effort is last-write-wins, like every other non-numeric leaf under
// jsonb_deep_add: the harvester simply records whichever value the most
// recently processed message in this batch carried. There is no scalar
// Model field any more -- a stage run's model is now entirely a property
// of which keys Models carries, never a single last-write-wins string,
// which is what made a mixed-model run (task 22's whole reason for
// existing) impossible to represent correctly in the first place.
//
// Exported (unlike its predecessor, the unexported metricsPatch) because
// Watcher, not Attributor, is now the thing that marshals it into the
// json.RawMessage store.Store.CommitHarvestBatch's deltas parameter
// expects -- Attribute itself returns Delta values, not encoded patches,
// since it no longer talks to any sink at all.
type MetricsPatch struct {
	Tokens TokenDelta `json:"tokens"`
	// ModelVersion is a dispatch's exact model ID, from its newest
	// attributed line's message.model (model-version-split): a string leaf,
	// so jsonb_deep_add keeps the last write.
	ModelVersion string                    `json:"modelVersion,omitempty"`
	Models       map[string]ModelBucket    `json:"models,omitempty"`
	Dispatches   map[string]DispatchBucket `json:"dispatches,omitempty"`
	// Signals is a stage run's or a dispatch's own observability counters
	// (task 5), nested under "signals" alongside "tokens" -- Delta.Signals'
	// own doc comment says where this comes from and how it splits.
	Signals *SignalsDelta `json:"signals,omitempty"`
	Effort  string        `json:"effort,omitempty"`
	// Speed carries Delta.Speed through to the stored metrics bag's
	// top-level "speed" key -- read back by store.Store.Price (task 23)
	// to decide whether a run's models are priced at their fast-mode
	// input/output rate. Last-write-wins through jsonb_deep_add, like
	// Effort: two strings at the same key fall to "b replaces a"
	// (0001_schema.sql's own doc comment), which is correct here
	// for the same reason it is correct for Effort.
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
// consumer-defined interface (see its own doc comment), so a caller can
// pass a fake with no database at all.
func NewAttributor(windows WindowSource) *Attributor {
	return &Attributor{windows: windows}
}

// Attribute assigns every record in records to the window (per
// bestWindow) matching its session and containing its timestamp -- or,
// when none contains it, to the window that began last before it
// (fallbackWindow) -- and returns one Delta per touched stage run -- the whole-run total plus
// the same records broken out by model (Delta's own doc comment).
//
// Attribute is a pure computation over records and whatever
// WindowsForSession answers: it carries no state across calls, and two
// calls given the same records return the same deltas. Not
// double-counting those deltas once they reach Postgres is entirely the
// caller's responsibility -- Watcher.RunOnce commits them and this
// batch's consumed offset together, in one transaction, so a delta this
// method computes is either applied exactly once or not applied at all,
// never twice. The same holds per model: two batches touching the same
// run and the same model add rather than replace once committed
// (jsonb_deep_add, 0001_schema.sql), so Attribute never needs to
// see more than one batch's worth of records to compute a correct delta.
//
// A record no window contains is spend between two stage windows -- a
// burst-marked run leaves most of its spend there -- and goes to
// the stage that began last before it, never past its change's finish
// (decision gap-spend-to-last-begun-stage). Records whose session matches
// no window, that precede the session's first window (decision
// pre-first-mark-unattributed: whatever the session did before the run), or
// that fall after every candidate's change finished are not attributed.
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
				// The bucket key is canonical lowercase, never the
				// harness's own spelling: measured rollout files carry
				// both "GLM-5.3-Flash" and "glm-5.3-flash" as modelId
				// within one session, and verbatim keys would split one
				// model's usage across two buckets -- leaving the share
				// under the non-seeded spelling with no pricing row,
				// which withholds the run's top-level cost entirely
				// (design decision model-id-canonical-lowercase).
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

// bestWindow returns the window among windows whose interval contains ts,
// preferring the one with the latest StartedAt when more than one
// matches; where two such windows start at the same instant, the higher
// Attempt breaks the tie.
//
// More than one open window for the same session is not the ordinary
// case, but it is a real one. design.md's "stale open stage run" incident
// is what the latest-start rule itself exists for: an orphan left open by
// a dropped end mark and the stage actually running can both sit at
// attempt 1, so an attempt-only tie-break has nothing to say and used to
// fall back to iteration order -- storeWindowSource.WindowsForSession's
// unsorted query, oldest first, forever. Of two windows that both contain
// a message, the one that started later is the one the session is
// actually in: a stale open window must not outrank it.
//
// The same-instant Attempt tiebreak is *not* the ordinary re-run path,
// despite once having been described as one. A re-sent begin mark can
// carry the original attempt's own StartedAt unchanged -- but
// store.insertStageRunAndSupersede then closes the earlier attempt with
// ended_at set to that same instant, and Window.contains rejects an empty
// [T, T) interval: a window whose StartedAt equals its EndedAt contains
// no timestamp at all, not even T itself. By the time a harvest cycle
// reads WindowsForSession, the ordinary re-run therefore presents exactly
// one open window at that instant, never two, and bestWindow is never
// asked to arbitrate between them.
//
// What the same-instant tiebreak actually defends against is windows the
// store no longer produces on that ordinary path: a stage run recorded
// before this change existed, one carrying no session_token (the
// supersede matches on session_token alone, so a NULL token is never
// closed by it), or the narrow instant before a concurrent supersede's
// own transaction commits. Attempt is kept for those, not for the re-run
// case its own history once named.
//
// A window that is neither later nor higher never replaces the current
// best, so the result is deterministic under any input order -- the
// first match standing until a strictly later start, or a same-instant
// strictly higher attempt, displaces it.
//
// This is distinct from the exact-boundary case Window.contains' own doc
// comment covers: two *adjacent, non-overlapping* windows never reach
// this tie-break at all, because the half-open interval already resolves
// which one a boundary message belongs to before bestWindow is asked to
// choose between candidates.
//
// bestWindow decides first: a message some window contains goes there even
// when a later-started window has already ended before it. Only a message
// no window contains reaches fallbackWindow.
func bestWindow(windows []Window, ts time.Time) (Window, bool) {
	return latestWindow(windows, func(w Window) bool { return w.contains(ts) })
}

// fallbackWindow returns, for a message no window contains, the window
// that began last at or before ts, the higher Attempt on a tie -- the stage
// the session was in, since nothing else had begun -- provided ts is before
// that window's change finished (decision gap-spend-to-last-begun-stage). A
// message before every window's start finds none: what a session did
// before its first mark is not the run's (decision
// pre-first-mark-unattributed).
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

// attributeAgentFileRecords sums one agent-file batch's sidechain records
// onto the dispatch windows its file's agentId resolves to, returning one
// DispatchDelta per touched window keyed by the dispatch row's id.
//
// Each dispatch's own usage is recorded at the source: an
// agent transcript (subagents/agent-<id>.jsonl) IS one agent's usage, so
// the only question left is which of that agent's own dispatch rows a
// record belongs to -- a question that exists only because one resumed
// agent shares its agentId across several rows, and one that no
// cross-agent inference can ever answer wrong here. Windows must be
// ordered by (started_at, id) -- AgentWindowSource's own contract. A
// record joins the latest window whose StartedAt is at or before the
// record's timestamp; before the first window's start it floors to the
// first row, so a hand-typed start that postdates the agent's first real
// output still credits the agent's own row rather than dropping the spend
// (design.md, resumed-split-by-started-at). Non-sidechain records
// contribute nothing: an agent
// file's spend is sidechain spend, and the Sidechain bucket alone is what
// a dispatch's metrics bag carries.
//
// With no windows there is nothing to credit and the result is empty --
// an agent the dispatch protocol never recorded.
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
