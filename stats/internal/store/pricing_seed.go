package store

import (
	"context"
	"fmt"
	"time"
)

// pricingSeedEffectiveFrom is set well before this store's own recorded
// history began: the store started empty in August 2026 (tasks.md's own
// "Baseline" section), so one row per model, effective from this instant,
// already covers every stage run this store will ever have to price
// retroactively. The pricing table is keyed (model, effective_from), so a
// future rate change is a later row -- an insert, never a migration.
var pricingSeedEffectiveFrom = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// fastRate is a small constructor for the *float64 fields FastInputPerMTok,
// FastOutputPerMTok and CacheWrite1hPerMTok expect -- named for what it is
// used for here, not because it means anything beyond "a published rate
// exists for this component".
func fastRate(v float64) *float64 { return &v }

// SeedPricingRates is the published rate table this change's own
// plan-provenance tags cite. The Claude rows were read from
// https://platform.claude.com/docs/en/about-claude/pricing on 2026-08-14,
// with the claude-fable-5-1 row read from the same page on 2026-09-02, and
// the claude-opus-5-5, claude-fable-5 and claude-haiku-4-5-20251001 rows
// read from it on 2026-09-23 -- the dated Haiku id is the one the harness
// serves, at the Haiku 4.5 row's own rates -- the claude-sonnet-5-5 row
// read from it on 2026-10-29, the claude-haiku-5-5 row from its model page on 2026-11-21, the claude-fable-5-2 row read from it on 2026-11-09, and the
// claude-opus-5-6 and claude-sonnet-5-6 rows read from it (and the models
// overview: 1M context at standard price, no long-context tier) on
// 2026-12-22. The
// GLM-5.3-Flash row (kan-479, keyed to the canonical lowercase form of
// the model id -- design decision model-id-canonical-lowercase) was read from
// https://docs.z.ai/guides/overview/pricing on 2026-09-09: the launch-
// discounted prices this machine's Z.ai coding plan actually charges
// (input $0.15, cached-input read $0.03, output $0.50 at list, all at a
// 50% launch discount at read time), with cache-write storage
// limited-time free. Prices are USD per million tokens (per_mtok).
//
// These figures are not re-derived, adjusted, or supplemented from
// memory -- and a model or rate this table does not name (claude-sonnet-5,
// claude-haiku-4-5 and claude-fable-5-1 have no fast-mode rate at all,
// per the source table's own "—" cells; glm-5.3-flash has no fast rate
// either, and its 1-hour cache rate equals its 5-minute one, which is what
// lets the pricer price its unknown-split cache writes exactly --
// chargeableTokens.cost's flat-rate rule) is priced as unavailable by
// Store.Price rather than at an invented rate: see PricingRate's own doc
// comment, and chargeableTokens.cost, for how a nil rate here is treated
// at pricing time.
func SeedPricingRates() []PricingRate {
	return []PricingRate{
		{
			Model:               "glm-5.3-flash",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        0.075,
			OutputPerMTok:       0.25,
			CacheWrite5mPerMTok: 0,
			// CacheWrite1hPerMTok equal to the 5m rate: Z.ai publishes one
			// cache-write rate (limited-time free) whichever TTL applies.
			CacheWrite1hPerMTok: fastRate(0),
			CacheReadPerMTok:    0.015,
			// No fast-mode rate is published for this model -- left nil
			// deliberately.
		},
		{
			Model:               "claude-fable-5-2",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        8,
			OutputPerMTok:       40,
			CacheWrite5mPerMTok: 10,
			CacheWrite1hPerMTok: fastRate(16),
			CacheReadPerMTok:    0.20, // 0.025x input on this model, per the source table's footnote.
			FastInputPerMTok:    fastRate(16),
			FastOutputPerMTok:   fastRate(80),
		},
		{
			Model:               "claude-fable-5-1",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        10,
			OutputPerMTok:       50,
			CacheWrite5mPerMTok: 12.50,
			CacheWrite1hPerMTok: fastRate(20),
			CacheReadPerMTok:    0.25, // 0.025x input on this model, not the 0.1x every other row uses.
			// No fast-mode rate published for this model (Opus 5 / 4.8 only).
		},
		{
			Model:               "claude-fable-5",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        10,
			OutputPerMTok:       50,
			CacheWrite5mPerMTok: 12.50,
			CacheWrite1hPerMTok: fastRate(20),
			CacheReadPerMTok:    1,
			// No fast-mode rate published for this model.
		},
		{
			Model:               "claude-opus-5-6",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        4,
			OutputPerMTok:       20,
			CacheWrite5mPerMTok: 5,
			CacheWrite1hPerMTok: fastRate(8),
			CacheReadPerMTok:    0.20, // 0.05x input on this model.
			FastInputPerMTok:    fastRate(8),
			FastOutputPerMTok:   fastRate(40),
		},
		{
			Model:               "claude-opus-5-5",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        4,
			OutputPerMTok:       20,
			CacheWrite5mPerMTok: 5,
			CacheWrite1hPerMTok: fastRate(8),
			CacheReadPerMTok:    0.20, // 0.05x input on this model.
			FastInputPerMTok:    fastRate(8),
			FastOutputPerMTok:   fastRate(40),
		},
		{
			Model:               "claude-opus-5",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        5,
			OutputPerMTok:       25,
			CacheWrite5mPerMTok: 6.25,
			CacheWrite1hPerMTok: fastRate(10),
			CacheReadPerMTok:    0.50,
			FastInputPerMTok:    fastRate(10),
			FastOutputPerMTok:   fastRate(50),
		},
		{
			Model:               "claude-opus-4-8",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        5,
			OutputPerMTok:       25,
			CacheWrite5mPerMTok: 6.25,
			CacheWrite1hPerMTok: fastRate(10),
			CacheReadPerMTok:    0.50,
			FastInputPerMTok:    fastRate(10),
			FastOutputPerMTok:   fastRate(50),
		},
		{
			Model:               "claude-sonnet-5",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        2,
			OutputPerMTok:       10,
			CacheWrite5mPerMTok: 2.50,
			CacheWrite1hPerMTok: fastRate(4),
			CacheReadPerMTok:    0.20,
			// No fast-mode rate published for this model -- left nil
			// deliberately, per SeedPricingRates' own doc comment.
		},
		{
			Model:               "claude-sonnet-5-6",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        2,
			OutputPerMTok:       10,
			CacheWrite5mPerMTok: 2.50,
			CacheWrite1hPerMTok: fastRate(4),
			CacheReadPerMTok:    0.10, // 0.05x input on this model.
			// No fast-mode rate published for this model.
		},
		{
			Model:               "claude-sonnet-5-5",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        2,
			OutputPerMTok:       10,
			CacheWrite5mPerMTok: 2.50,
			CacheWrite1hPerMTok: fastRate(4),
			CacheReadPerMTok:    0.10, // 0.05x input on this model.
			// No fast-mode rate published for this model.
		},
		{
			// Read from https://platform.claude.com/docs/en/models/haiku-5-5/overview on 2026-11-21.
			// Haiku 5.5 prices by prompt length (input 0.10 / output 0.50 up to 100,000 tokens, 0.50 /
			// 2.50 over it), and a stage run's token totals carry no per-request prompt length, so
			// this row is the OVER-100k tier: a ceiling, never an underestimate, for the long
			// subagent contexts this model runs in.
			Model:               "claude-haiku-5-5",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        0.50,
			OutputPerMTok:       2.50,
			CacheWrite5mPerMTok: 0.625,
			CacheWrite1hPerMTok: fastRate(1),
			CacheReadPerMTok:    0.05,
			// No fast-mode rate published for this model.
		},
		{
			Model:               "claude-haiku-4-5",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        1,
			OutputPerMTok:       5,
			CacheWrite5mPerMTok: 1.25,
			CacheWrite1hPerMTok: fastRate(2),
			CacheReadPerMTok:    0.10,
			// No fast-mode rate published for this model either.
		},
		{
			Model:               "claude-haiku-4-5-20251001",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        1,
			OutputPerMTok:       5,
			CacheWrite5mPerMTok: 1.25,
			CacheWrite1hPerMTok: fastRate(2),
			CacheReadPerMTok:    0.10,
		},
		// Gemini API standard paid-tier rates (USD per 1M tokens, read from ai.google.dev
		// on 2026-12-03). Gemini does not charge per-token cache writes (0 for 5m/1h).
		{
			Model:               "gemini-4-carbon",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        4,
			OutputPerMTok:       20,
			CacheWrite5mPerMTok: 0,
			CacheWrite1hPerMTok: fastRate(0),
			CacheReadPerMTok:    0.20,
		},
		{
			Model:               "gemini-4-argon",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        4,
			OutputPerMTok:       20,
			CacheWrite5mPerMTok: 0,
			CacheWrite1hPerMTok: fastRate(0),
			CacheReadPerMTok:    0.20,
		},
		{
			Model:               "gemini-4-neon",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        3,
			OutputPerMTok:       15,
			CacheWrite5mPerMTok: 0,
			CacheWrite1hPerMTok: fastRate(0),
			CacheReadPerMTok:    0.15,
		},
		{
			Model:               "gemini-4-hydrogen",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        1.50,
			OutputPerMTok:       7.50,
			CacheWrite5mPerMTok: 0,
			CacheWrite1hPerMTok: fastRate(0),
			CacheReadPerMTok:    0.075,
		},
		// gemini-helium read from ai.google.dev/gemini-api/docs/pricing on
		// 2026-12-21 (Antigravity serves it as gemini-helium-high and
		// gemini-helium-tiered-xhigh).
		{
			Model:               "gemini-helium",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        1.50,
			OutputPerMTok:       7.50,
			CacheWrite5mPerMTok: 0,
			CacheWrite1hPerMTok: fastRate(0),
			CacheReadPerMTok:    0.075,
		},
		{
			Model:               "gemini-3.8-flash",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        0.75,
			OutputPerMTok:       3.75,
			CacheWrite5mPerMTok: 0,
			CacheWrite1hPerMTok: fastRate(0),
			CacheReadPerMTok:    0.075,
		},
		{
			Model:               "gemini-3.1-pro",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        2,
			OutputPerMTok:       12,
			CacheWrite5mPerMTok: 0,
			CacheWrite1hPerMTok: fastRate(0),
			CacheReadPerMTok:    0.20,
		},
		{
			Model:               "gemini-3.5-flash-lite",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        0.30,
			OutputPerMTok:       2.50,
			CacheWrite5mPerMTok: 0,
			CacheWrite1hPerMTok: fastRate(0),
			CacheReadPerMTok:    0.03,
		},
		{
			Model:               "gemini-2.5-pro",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        1.25,
			OutputPerMTok:       10,
			CacheWrite5mPerMTok: 0,
			CacheWrite1hPerMTok: fastRate(0),
			CacheReadPerMTok:    0.125,
		},
		{
			Model:               "gemini-2.5-flash",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        0.30,
			OutputPerMTok:       2.50,
			CacheWrite5mPerMTok: 0,
			CacheWrite1hPerMTok: fastRate(0),
			CacheReadPerMTok:    0.03,
		},
		{
			Model:               "gemini-2.5-flash-lite",
			EffectiveFrom:       pricingSeedEffectiveFrom,
			InputPerMTok:        0.10,
			OutputPerMTok:       0.40,
			CacheWrite5mPerMTok: 0,
			CacheWrite1hPerMTok: fastRate(0),
			CacheReadPerMTok:    0.01,
		},
	}
}

// SeedPricing upserts every rate SeedPricingRates returns, through the
// existing PutPricing -- whose ON CONFLICT (model, effective_from) already
// makes republishing the same rate a no-op, so calling this at every
// flowd startup (cmd/flowd/main.go) is safe regardless of how many
// times it has already run.
func (s *Store) SeedPricing(ctx context.Context) error {
	for _, r := range SeedPricingRates() {
		if err := s.PutPricing(ctx, r); err != nil {
			return fmt.Errorf("store: seed pricing for %s: %w", r.Model, err)
		}
	}
	return nil
}
