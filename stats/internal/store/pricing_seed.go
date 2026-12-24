package store

import (
	"context"
	"fmt"
	"time"
)

// pricingSeedEffectiveFrom predates the store's recorded history (August 2026),
// so one row per model covers every stage run. A rate change is a later
// (model, effective_from) row, never a migration.
var pricingSeedEffectiveFrom = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// fastRate is a small constructor for the *float64 fields FastInputPerMTok,
// FastOutputPerMTok and CacheWrite1hPerMTok expect -- named for what it is
// used for here, not because it means anything beyond "a published rate
// exists for this component".
func fastRate(v float64) *float64 { return &v }

// SeedPricingRates is the published rate table, USD per million tokens. Claude
// rows were read from https://platform.claude.com/docs/en/about-claude/pricing on
// 2026-08-14; claude-fable-5-1 on 2026-09-02; claude-opus-5-5, claude-fable-5 and
// claude-haiku-4-5-20251001 (the id the harness serves, at Haiku 4.5's rates) on
// 2026-09-23; claude-sonnet-5-5 on 2026-10-29; claude-fable-5-2 on 2026-11-09;
// claude-haiku-5-5 from its model page on 2026-11-21; claude-opus-5-6 and
// claude-sonnet-5-6 (and the models overview: 1M context at standard price, no
// long-context tier) on 2026-12-22. GLM-5.3-Flash (lowercase canonical id) was
// read from https://docs.z.ai/guides/overview/pricing on 2026-09-09: the
// launch-discounted prices this machine's Z.ai coding plan charges (input $0.15,
// cached read $0.03, output $0.50 at list, all at 50% off), cache-write storage
// limited-time free. Do not adjust or supplement from memory: an unnamed model or
// rate is unpriced. claude-sonnet-5, claude-haiku-4-5, claude-fable-5-1 and
// glm-5.3-flash have no fast rate; GLM's equal 5m/1h write rates let unknown-split
// cache writes price exactly.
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
