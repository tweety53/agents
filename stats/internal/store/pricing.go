package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrPricingNotFound is returned by Price when a model cannot be priced at
// the stage run's start instant: no pricing row is in effect for it at or
// before that instant, or one is but a component its bucket recorded is
// one that rate cannot charge -- the error's model list annotates the
// second case per model.
var ErrPricingNotFound = errors.New("store: model unpriced at stage run start — no rate in effect, or a component its rate cannot charge")

// ErrTokensUnavailable is returned by Price when a stage run's metrics
// carry no usable token data to price -- because the harness recorded no
// model, or recorded no tokens bag at all. Absence is not zero: Price
// refuses to compute a cost from data that was never measured rather than
// silently pricing it at zero.
var ErrTokensUnavailable = errors.New("store: token metrics unavailable for this stage run")

// tokensPerMillion is the unit pricing.*_per_mtok rates are expressed in.
const tokensPerMillion = 1_000_000.0

// PricingRate is one model's per-token-type rate, in effect from effectiveFrom
// until a later row. 5-minute and 1-hour cache writes are charged separately.
// The nullable rates are nil where none was published, and Price treats that
// bucket as unpriceable, never 0 or a neighbouring rate.
type PricingRate struct {
	Model               string
	EffectiveFrom       time.Time
	InputPerMTok        float64
	OutputPerMTok       float64
	CacheWrite5mPerMTok float64
	CacheWrite1hPerMTok *float64
	CacheReadPerMTok    float64
	FastInputPerMTok    *float64
	FastOutputPerMTok   *float64
}

// PutPricing records one pricing rate, upserting on (model, effective_from)
// so republishing the same rate is a no-op rather than a duplicate row.
func (s *Store) PutPricing(ctx context.Context, r PricingRate) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO pricing (
			model, effective_from, input_per_mtok, output_per_mtok,
			cache_write_5m_per_mtok, cache_write_1h_per_mtok,
			cache_read_per_mtok, fast_input_per_mtok, fast_output_per_mtok
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (model, effective_from) DO UPDATE SET
			input_per_mtok          = EXCLUDED.input_per_mtok,
			output_per_mtok         = EXCLUDED.output_per_mtok,
			cache_write_5m_per_mtok = EXCLUDED.cache_write_5m_per_mtok,
			cache_write_1h_per_mtok = EXCLUDED.cache_write_1h_per_mtok,
			cache_read_per_mtok     = EXCLUDED.cache_read_per_mtok,
			fast_input_per_mtok     = EXCLUDED.fast_input_per_mtok,
			fast_output_per_mtok    = EXCLUDED.fast_output_per_mtok
	`, r.Model, r.EffectiveFrom, r.InputPerMTok, r.OutputPerMTok,
		r.CacheWrite5mPerMTok, r.CacheWrite1hPerMTok,
		r.CacheReadPerMTok, r.FastInputPerMTok, r.FastOutputPerMTok)
	if err != nil {
		return fmt.Errorf("store: put pricing for %s @ %s: %w", r.Model, r.EffectiveFrom, err)
	}
	return nil
}

// chargeableTokens is what Price reads from a "tokens.main" or "tokens.sidechain"
// object. "thinking" has no rate, and the collapsed "cache_creation" total cannot
// say which write rate applied, so neither is read; CacheCreationUnknown keeps
// that ambiguity visible. An absent field is not charged.
type chargeableTokens struct {
	Input                *float64 `json:"input"`
	Output               *float64 `json:"output"`
	CacheCreation5m      *float64 `json:"cache_creation_5m"`
	CacheCreation1h      *float64 `json:"cache_creation_1h"`
	CacheCreationUnknown *float64 `json:"cache_creation_unknown"`
	CacheRead            *float64 `json:"cache_read"`
}

// hasCharge reports whether t has any chargeable field, unknown-split cache
// writes included: they are real spend and a pricing candidate.
func (t chargeableTokens) hasCharge() bool {
	return t.Input != nil || t.Output != nil || t.CacheCreation5m != nil ||
		t.CacheCreation1h != nil || t.CacheCreationUnknown != nil || t.CacheRead != nil
}

// zero reports whether every field t recorded is zero: t costs nothing at
// any rate.
func (t chargeableTokens) zero() bool {
	for _, v := range []*float64{t.Input, t.Output, t.CacheCreation5m, t.CacheCreation1h, t.CacheCreationUnknown, t.CacheRead} {
		if v != nil && *v != 0 {
			return false
		}
	}
	return true
}

// cost prices t under rate, using fast input/output rates when fast. It returns
// ok=false, never guessing, when:
//   - t has CacheCreationUnknown and rate's 5m and 1h write rates differ or the
//     1h rate is absent (equal rates price the unknown split exactly);
//   - t has CacheCreation1h and rate has no CacheWrite1hPerMTok;
//   - fast is true and rate lacks a fast input or output rate.
func (t chargeableTokens) cost(rate PricingRate, fast bool) (cost float64, ok bool) {
	if t.CacheCreationUnknown != nil {
		if rate.CacheWrite1hPerMTok == nil || *rate.CacheWrite1hPerMTok != rate.CacheWrite5mPerMTok {
			return 0, false
		}
	}

	inputRate, outputRate := rate.InputPerMTok, rate.OutputPerMTok
	if fast {
		if rate.FastInputPerMTok == nil || rate.FastOutputPerMTok == nil {
			return 0, false
		}
		inputRate, outputRate = *rate.FastInputPerMTok, *rate.FastOutputPerMTok
	}

	if t.Input != nil {
		cost += *t.Input / tokensPerMillion * inputRate
	}
	if t.Output != nil {
		cost += *t.Output / tokensPerMillion * outputRate
	}
	if t.CacheCreation5m != nil {
		cost += *t.CacheCreation5m / tokensPerMillion * rate.CacheWrite5mPerMTok
	}
	if t.CacheCreation1h != nil {
		if rate.CacheWrite1hPerMTok == nil {
			return 0, false
		}
		cost += *t.CacheCreation1h / tokensPerMillion * *rate.CacheWrite1hPerMTok
	}
	if t.CacheCreationUnknown != nil {
		// Reached only when the flat-rate rule above admitted this bucket:
		// one cache-write rate in effect, so the 5m rate is that rate.
		cost += *t.CacheCreationUnknown / tokensPerMillion * rate.CacheWrite5mPerMTok
	}
	if t.CacheRead != nil {
		cost += *t.CacheRead / tokensPerMillion * rate.CacheReadPerMTok
	}
	return cost, true
}

// sumOptional adds two optional token counts, staying nil only when both
// sides are nil -- the same "absence is not zero, but two absences plus
// a presence is still a presence" rule chargeableTokens.hasCharge relies
// on to decide whether a combined main+sidechain bucket has anything
// chargeable in it at all.
func sumOptional(a, b *float64) *float64 {
	if a == nil && b == nil {
		return nil
	}
	var v float64
	if a != nil {
		v += *a
	}
	if b != nil {
		v += *b
	}
	return &v
}

// combineMainAndSidechain merges one model's main and sidechain buckets
// into the single chargeableTokens Price prices against -- a model's
// cost does not distinguish which thread its tokens came from, unlike
// CostPerChange's main/sidechain split, which exists precisely to keep
// that distinction visible elsewhere.
func combineMainAndSidechain(main, sidechain *chargeableTokens) chargeableTokens {
	var m, sc chargeableTokens
	if main != nil {
		m = *main
	}
	if sidechain != nil {
		sc = *sidechain
	}
	return chargeableTokens{
		Input:                sumOptional(m.Input, sc.Input),
		Output:               sumOptional(m.Output, sc.Output),
		CacheCreation5m:      sumOptional(m.CacheCreation5m, sc.CacheCreation5m),
		CacheCreation1h:      sumOptional(m.CacheCreation1h, sc.CacheCreation1h),
		CacheCreationUnknown: sumOptional(m.CacheCreationUnknown, sc.CacheCreationUnknown),
		CacheRead:            sumOptional(m.CacheRead, sc.CacheRead),
	}
}

// modelBucketTokens is the shape Price reads out of one model bucket's
// "tokens" key (internal/harvest.TokenDelta's own encoding: "main" and
// "sidechain", each optional -- a bucket recording only one kind of
// usage must not fabricate a recorded zero for the other).
type modelBucketTokens struct {
	Main      *chargeableTokens `json:"main"`
	Sidechain *chargeableTokens `json:"sidechain"`
}

// modelBucket is the shape Price reads out of one entry in the metrics
// bag's "models" object (internal/harvest.ModelBucket's own encoding).
type modelBucket struct {
	Tokens modelBucketTokens `json:"tokens"`
}

// dispatchBucket is one entry of the metrics bag's "dispatches" object. A
// dispatch is priced at its own model, never the run's "models" head; an empty
// Model is unpriceable. Signals.ServedModels maps each serving model id to its
// turn count.
type dispatchBucket struct {
	Tokens  modelBucketTokens `json:"tokens"`
	Model   string            `json:"model"`
	Signals struct {
		ServedModels map[string]int `json:"served_models"`
	} `json:"signals"`
}

// servedModel is the model a dispatch's rate resolves against: the served_models
// key with the most turns, ties by name, else the bucket's recorded model (an
// alias such as "opus", which no pricing row matches).
func (db dispatchBucket) servedModel() string {
	best, turns := "", 0
	for m, n := range db.Signals.ServedModels {
		if n > turns || (n == turns && m < best) {
			best, turns = m, n
		}
	}
	if best != "" {
		return best
	}
	return db.Model
}

// Price prices each "models.<model>" bucket at the rate in effect at the run's
// start and merges cost_usd and pricing_version, never overwriting token counts.
// Top-level "cost_usd" is written only when every model bucket priced: a partial
// sum would read as complete. It returns ErrTokensUnavailable with no chargeable
// bucket, and ErrPricingNotFound naming unpriced models (the rest are written).
// "dispatches.<agentId>.cost_usd" is priced too, at the served model, even when
// no model bucket priced. Dispatch tokens are already in "models", so their cost
// is never added to the total. An unpriceable dispatch or undecodable
// "dispatches" value is skipped, never failing the call.
func (s *Store) Price(ctx context.Context, stageRunID int64) error {
	run, err := s.GetStageRun(ctx, stageRunID)
	if err != nil {
		return err
	}

	var bag map[string]json.RawMessage
	if err := json.Unmarshal(run.Metrics, &bag); err != nil {
		return fmt.Errorf("store: price stage run %d: decode metrics: %w", stageRunID, err)
	}

	modelsRaw, ok := bag["models"]
	if !ok {
		return fmt.Errorf("%w: stage run %d has no models recorded", ErrTokensUnavailable, stageRunID)
	}
	var models map[string]modelBucket
	if err := json.Unmarshal(modelsRaw, &models); err != nil {
		return fmt.Errorf("store: price stage run %d: decode models: %w", stageRunID, err)
	}

	// speed is per run, not per model (harvest.MetricsPatch's "speed"); absent reads
	// as standard speed.
	var speed string
	if speedRaw, ok := bag["speed"]; ok {
		if err := json.Unmarshal(speedRaw, &speed); err != nil {
			return fmt.Errorf("store: price stage run %d: decode speed: %w", stageRunID, err)
		}
	}
	fast := speed == "fast"

	type candidate struct {
		model  string
		tokens chargeableTokens
	}
	var candidates []candidate
	for model, mb := range models {
		combined := combineMainAndSidechain(mb.Tokens.Main, mb.Tokens.Sidechain)
		if !combined.hasCharge() {
			// This model bucket carries only unbilled bookkeeping (or
			// nothing at all) -- not a model to price, and not an error on
			// its own; see this method's own doc comment for when the
			// whole call refuses instead.
			continue
		}
		candidates = append(candidates, candidate{model: model, tokens: combined})
	}
	if len(candidates) == 0 {
		return fmt.Errorf("%w: stage run %d has no chargeable token field in any model bucket", ErrTokensUnavailable, stageRunID)
	}
	// Deterministic order, purely so a caller reading ErrPricingNotFound's
	// message (or a test asserting against it) sees a stable model list
	// rather than one that depends on Go's randomised map iteration.
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].model < candidates[j].model })

	// rateCache memoizes successful pricingRateInEffect lookups per model across the
	// "models" and "dispatches" loops.
	rateCache := make(map[string]PricingRate)
	resolveRate := func(model string) (PricingRate, error) {
		if r, ok := rateCache[model]; ok {
			return r, nil
		}
		r, err := s.pricingRateInEffect(ctx, model, run.StartedAt)
		if err != nil {
			return PricingRate{}, err
		}
		rateCache[model] = r
		return r, nil
	}

	modelsPatch := make(map[string]any, len(candidates))
	var missing []string
	var total float64
	priced := 0
	for _, c := range candidates {
		if c.tokens.zero() {
			// Nothing spent costs nothing at any rate, so a zero-only
			// bucket (the harness's rateless "<synthetic>" model) never
			// blocks the total.
			priced++
			continue
		}
		rate, cost, ok, err := priceCandidate(resolveRate, c.model, c.tokens, fast, &missing)
		if err != nil {
			return err
		}
		if !ok {
			// No rate in effect, or one that cannot charge a recorded component: the bucket
			// is unpriceable, never partially priced, and priceCandidate has already
			// appended it to missing.
			continue
		}
		modelsPatch[c.model] = map[string]any{
			"cost_usd":        cost,
			"pricing_version": pricingVersion(rate),
		}
		total += cost
		priced++
	}

	// dispatchesPatch prices each dispatch bucket like a model bucket. One that
	// cannot be priced is omitted, never added to missing and never an error.
	dispatchesPatch := make(map[string]any)
	if dispatchesRaw, ok := bag["dispatches"]; ok {
		var dispatches map[string]dispatchBucket
		if err := json.Unmarshal(dispatchesRaw, &dispatches); err != nil {
			// Malformed, not fatal: failing here would discard the models loop's computed
			// costs, so no dispatch is priced instead.
			dispatches = nil
		}
		// Deterministic order, for the same reason candidates is sorted
		// above -- a stable map key list rather than one that depends on
		// Go's randomised iteration order. Ranges over a nil map (the
		// decode-failure case above) exactly like an empty one.
		agentIDs := make([]string, 0, len(dispatches))
		for id := range dispatches {
			agentIDs = append(agentIDs, id)
		}
		sort.Strings(agentIDs)
		for _, id := range agentIDs {
			db := dispatches[id]
			model := db.servedModel()
			if model == "" {
				// No sidecar was ever found for this dispatch's transcript
				// (DispatchBucket's own doc comment) -- absence is never a
				// value, so this dispatch is left unpriced rather than
				// priced against a neighbouring dispatch's model.
				continue
			}
			combined := combineMainAndSidechain(db.Tokens.Main, db.Tokens.Sidechain)
			if !combined.hasCharge() {
				// This dispatch's harvest recorded no chargeable token
				// field for it (or no "tokens" key at all) -- not an error,
				// just nothing to price.
				continue
			}
			// dispatchMissing is never read. Any dispatch resolve error, store errors
			// included, skips that dispatch rather than discarding the models loop's costs.
			var dispatchMissing []string
			_, cost, ok, _ := priceCandidate(resolveRate, model, combined, fast, &dispatchMissing)
			if !ok {
				continue
			}
			dispatchesPatch[id] = map[string]any{"cost_usd": cost}
		}
	}

	// "models" is written only when some bucket priced; dispatchesPatch may carry
	// costs while modelsPatch is empty.
	patchFields := map[string]any{}
	if len(modelsPatch) > 0 {
		patchFields["models"] = modelsPatch
	}
	if len(missing) == 0 {
		patchFields["cost_usd"] = total
	}
	if len(dispatchesPatch) > 0 {
		patchFields["dispatches"] = dispatchesPatch
	}
	if len(patchFields) > 0 {
		patch, err := json.Marshal(patchFields)
		if err != nil {
			return fmt.Errorf("store: price stage run %d: encode patch: %w", stageRunID, err)
		}
		if err := s.MergeMetrics(ctx, stageRunID, patch); err != nil {
			return err
		}
	}

	// A total an earlier pass wrote, before a bucket with no
	// rate joined the run, stays short of that bucket while reading as
	// complete: drop it whenever this pass could not price every bucket.
	if len(missing) > 0 {
		if _, err := s.pool.Exec(ctx, `UPDATE stage_runs SET metrics = metrics - 'cost_usd' WHERE id = $1`, stageRunID); err != nil {
			return fmt.Errorf("store: price stage run %d: clear partial total: %w", stageRunID, err)
		}
	}

	if len(missing) > 0 {
		// Reported for unpriced model buckets only, whether or not any dispatch priced.
		return fmt.Errorf("%w: %s", ErrPricingNotFound, strings.Join(missing, ", "))
	}
	return nil
}

// priceCandidate resolves model's rate and prices tokens, for both of Price's
// loops; rate and cost are meaningful only when ok. err is a non-
// ErrPricingNotFound resolve failure, which the caller handles (the models loop
// aborts, the dispatches loop skips). Otherwise unpriceable tokens give ok=false,
// nil err, and model appended to *missing.
func priceCandidate(resolveRate func(string) (PricingRate, error), model string, tokens chargeableTokens, fast bool, missing *[]string) (rate PricingRate, cost float64, ok bool, err error) {
	rate, err = resolveRate(model)
	if err != nil {
		if errors.Is(err, ErrPricingNotFound) {
			*missing = append(*missing, model)
			return PricingRate{}, 0, false, nil
		}
		return PricingRate{}, 0, false, err
	}
	cost, ok = tokens.cost(rate, fast)
	if !ok {
		model += " (a component its rate cannot charge)"
		*missing = append(*missing, model)
		return PricingRate{}, 0, false, nil
	}
	return rate, cost, true, nil
}

// pricingVersion names the exact pricing row a cost was derived from, so a
// later reader can tell which rate produced a stored figure without
// re-resolving it.
func pricingVersion(r PricingRate) string {
	return fmt.Sprintf("%s@%s", r.Model, r.EffectiveFrom.UTC().Format(time.RFC3339))
}

// pricingRateInEffect returns the most recent pricing row for model whose
// effective_from is at or before at -- the row "in effect" at that instant.
func (s *Store) pricingRateInEffect(ctx context.Context, model string, at time.Time) (PricingRate, error) {
	var r PricingRate
	err := s.pool.QueryRow(ctx, `
		SELECT model, effective_from, input_per_mtok, output_per_mtok,
		       cache_write_5m_per_mtok, cache_write_1h_per_mtok,
		       cache_read_per_mtok, fast_input_per_mtok, fast_output_per_mtok
		FROM pricing
		WHERE model = $1 AND effective_from <= $2
		ORDER BY effective_from DESC
		LIMIT 1
	`, model, at).Scan(
		&r.Model, &r.EffectiveFrom, &r.InputPerMTok, &r.OutputPerMTok,
		&r.CacheWrite5mPerMTok, &r.CacheWrite1hPerMTok,
		&r.CacheReadPerMTok, &r.FastInputPerMTok, &r.FastOutputPerMTok,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return PricingRate{}, fmt.Errorf("%w: %q at %s", ErrPricingNotFound, model, at)
		}
		return PricingRate{}, fmt.Errorf("store: resolve pricing for %s at %s: %w", model, at, err)
	}
	return r, nil
}

// PriceDispatch sets the dispatch row's metrics.cost_usd from its metrics.tokens,
// at the served model (metrics.modelVersion, else the label) and the rate at its
// started_at. It sets with ||, never adds, so reruns are safe. An unpriceable row
// returns nil and drops any earlier cost, so it never reads as complete. The
// stage run's models.<m> bucket already holds these tokens.
func (s *Store) PriceDispatch(ctx context.Context, dispatchID int64) error {
	_, err := s.priceDispatch(ctx, dispatchID)
	return err
}

// priceDispatch is PriceDispatch, reporting whether the row priced.
func (s *Store) priceDispatch(ctx context.Context, dispatchID int64) (bool, error) {
	var (
		metrics   []byte
		label     string
		startedAt *time.Time
	)
	if err := s.pool.QueryRow(ctx, `SELECT metrics, model, started_at FROM dispatches WHERE id = $1`, dispatchID).
		Scan(&metrics, &label, &startedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, fmt.Errorf("%w: %d", ErrDispatchNotFound, dispatchID)
		}
		return false, fmt.Errorf("store: price dispatch %d: %w", dispatchID, err)
	}
	var bag struct {
		ModelVersion string            `json:"modelVersion"`
		Tokens       modelBucketTokens `json:"tokens"`
	}
	if err := json.Unmarshal(metrics, &bag); err != nil {
		return false, fmt.Errorf("store: price dispatch %d: decode metrics: %w", dispatchID, err)
	}
	model := bag.ModelVersion
	if model == "" {
		model = label
	}
	tokens := combineMainAndSidechain(bag.Tokens.Main, bag.Tokens.Sidechain)
	cost, ok := 0.0, false
	if startedAt != nil && tokens.hasCharge() {
		var missing []string
		resolve := func(m string) (PricingRate, error) { return s.pricingRateInEffect(ctx, m, *startedAt) }
		var err error
		if _, cost, ok, err = priceCandidate(resolve, model, tokens, false, &missing); err != nil {
			return false, fmt.Errorf("store: price dispatch %d: %w", dispatchID, err)
		}
	}
	if !ok {
		if _, err := s.pool.Exec(ctx, `UPDATE dispatches SET metrics = metrics - 'cost_usd' WHERE id = $1 AND metrics ? 'cost_usd'`, dispatchID); err != nil {
			return false, fmt.Errorf("store: price dispatch %d: clear stale cost: %w", dispatchID, err)
		}
		return false, nil
	}
	if _, err := s.pool.Exec(ctx, `UPDATE dispatches SET metrics = metrics || jsonb_build_object('cost_usd', $2::float8) WHERE id = $1`, dispatchID, cost); err != nil {
		return false, fmt.Errorf("store: price dispatch %d: %w", dispatchID, err)
	}
	return true, nil
}

// repriceBatch bounds one RepriceUnpriced pass per table.
const repriceBatch = 1000

// RepriceUnpriced prices dispatches and stage runs holding tokens and no cost
// whose served model now has a rate, which no later harvest pass revisits. It is
// idempotent: a priced row leaves the selection.
func (s *Store) RepriceUnpriced(ctx context.Context) error {
	dispatches, err := s.ids(ctx, `
		SELECT d.id FROM dispatches d
		WHERE NOT d.metrics ? 'cost_usd' AND d.metrics ? 'tokens' AND d.started_at IS NOT NULL
		  AND EXISTS (SELECT 1 FROM pricing p
		              WHERE p.model = coalesce(nullif(d.metrics->>'modelVersion', ''), d.model))
		ORDER BY d.id LIMIT $1`, repriceBatch)
	if err != nil {
		return fmt.Errorf("store: reprice dispatches: %w", err)
	}
	for _, id := range dispatches {
		if err := s.PriceDispatch(ctx, id); err != nil {
			return err
		}
	}
	runs, err := s.ids(ctx, `
		SELECT r.id FROM stage_runs r
		WHERE NOT r.metrics ? 'cost_usd' AND jsonb_typeof(r.metrics->'models') = 'object'
		  AND EXISTS (SELECT 1 FROM jsonb_object_keys(r.metrics->'models') k
		              JOIN pricing p ON p.model = k)
		ORDER BY r.id LIMIT $1`, repriceBatch)
	if err != nil {
		return fmt.Errorf("store: reprice stage runs: %w", err)
	}
	for _, id := range runs {
		if err := s.Price(ctx, id); err != nil && !errors.Is(err, ErrPricingNotFound) && !errors.Is(err, ErrTokensUnavailable) {
			return err
		}
	}
	return nil
}

// ids is query's single id column.
func (s *Store) ids(ctx context.Context, query string, args ...any) ([]int64, error) {
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}
