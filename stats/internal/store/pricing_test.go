package store

// Unit tests for chargeableTokens.cost's unknown-split cache-write rule
// (kan-479): a harness reporting a single collapsed cache-write count has
// no 5m/1h split, which lands in CacheCreationUnknown. Where the rate carries
// exactly one cache-write rate -- a 1h rate equal to the 5m rate -- pricing
// the unknown split at that one rate is exact, never a guess. Where the two rates differ (every seeded Claude row), the task-23
// refusal stands: pricing the rest while dropping the unknown portion would
// understate the total, and guessing a rate would invent one.

import (
	"math"
	"testing"
)

func TestCostPricesUnknownSplitAtFlatRate(t *testing.T) {
	t.Parallel()
	splitRate := PricingRate{
		Model:               "claude-test-split",
		InputPerMTok:        1,
		OutputPerMTok:       2,
		CacheWrite5mPerMTok: 6.25,
		CacheWrite1hPerMTok: fastRate(10),
		CacheReadPerMTok:    0.1,
	}
	equalSplitRate := splitRate
	equalSplitRate.CacheWrite1hPerMTok = fastRate(6.25)

	t.Run("equal 5m and 1h rates price the unknown portion at that rate", func(t *testing.T) {
		cost, ok := chargeableTokens{CacheCreationUnknown: ptr(500_000)}.cost(equalSplitRate, false)
		if !ok {
			t.Fatal("ok = false, want true: equal rates are one rate in effect")
		}
		if math.Abs(cost-6.25*0.5) > 1e-9 {
			t.Errorf("cost = %v, want %v", cost, 6.25*0.5)
		}
	})

	t.Run("differing 5m and 1h rates still refuse", func(t *testing.T) {
		_, ok := chargeableTokens{CacheCreationUnknown: ptr(1_000_000)}.cost(splitRate, false)
		if ok {
			t.Fatal("ok = true, want false: two different rates cannot price an unknown split without guessing")
		}
	})

	t.Run("a nil 1h rate still refuses", func(t *testing.T) {
		// A row with no 1h rate never said its 5m rate is the only one --
		// pricing the unknown split at the 5m rate would be a guess.
		no1h := splitRate
		no1h.CacheWrite1hPerMTok = nil
		if _, ok := (chargeableTokens{CacheCreationUnknown: ptr(500_000)}).cost(no1h, false); ok {
			t.Fatal("ok = true, want false: a row with no 1h rate cannot price an unknown split")
		}
	})

	t.Run("a bucket with no unknown portion is unaffected", func(t *testing.T) {
		cost, ok := chargeableTokens{Input: ptr(2_000_000)}.cost(splitRate, false)
		if !ok {
			t.Fatal("ok = false, want true")
		}
		if math.Abs(cost-2) > 1e-9 {
			t.Errorf("cost = %v, want 2", cost)
		}
	})
}

func TestSeedPricingRatesIncludesGeminiHelium(t *testing.T) {
	t.Parallel()
	var found *PricingRate
	for _, r := range SeedPricingRates() {
		if r.Model == "gemini-helium" {
			rc := r
			found = &rc
			break
		}
	}
	if found == nil {
		t.Fatal("SeedPricingRates() does not include gemini-helium")
	}
	if found.InputPerMTok != 1.50 || found.OutputPerMTok != 7.50 || found.CacheWrite5mPerMTok != 0 || found.CacheWrite1hPerMTok == nil || *found.CacheWrite1hPerMTok != 0 || found.CacheReadPerMTok != 0.075 {
		t.Fatalf("unexpected gemini-helium rates: %+v", *found)
	}
	cost, ok := chargeableTokens{
		Input:     ptr(1_000_000),
		Output:    ptr(1_000_000),
		CacheRead: ptr(1_000_000),
	}.cost(*found, false)
	if !ok {
		t.Fatal("ok = false, want true")
	}
	want := 1.50 + 7.50 + 0.075
	if math.Abs(cost-want) > 1e-9 {
		t.Errorf("cost = %v, want %v", cost, want)
	}
}

func ptr(v float64) *float64 { return &v }

// Antigravity serves gemini-helium (as gemini-helium-high and
// gemini-helium-tiered-xhigh), so its rate must be seeded for its rows
// to be priced.
func TestSeedPricesGeminiHelium(t *testing.T) {
	t.Parallel()
	for _, r := range SeedPricingRates() {
		if r.Model == "gemini-helium" {
			if r.InputPerMTok != 1.50 || r.OutputPerMTok != 7.50 || r.CacheReadPerMTok != 0.075 {
				t.Errorf("gemini-helium rate = %+v, want input 1.50, output 7.50, cache read 0.075", r)
			}
			return
		}
	}
	t.Fatal("no seeded rate for gemini-helium")
}

// The 5.6 Claude rows (read 2026-12-22): both models must be seeded at the
// published rates, so dispatches served by them price.
func TestSeedPricingRatesIncludesClaude56(t *testing.T) {
	t.Parallel()
	want := map[string]PricingRate{
		"claude-opus-5-6":   {InputPerMTok: 4, OutputPerMTok: 20, CacheWrite5mPerMTok: 5, CacheWrite1hPerMTok: fastRate(8), CacheReadPerMTok: 0.20, FastInputPerMTok: fastRate(8), FastOutputPerMTok: fastRate(40)},
		"claude-sonnet-5-6": {InputPerMTok: 2, OutputPerMTok: 10, CacheWrite5mPerMTok: 2.50, CacheWrite1hPerMTok: fastRate(4), CacheReadPerMTok: 0.10},
	}
	eq := func(a, b *float64) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
	for model, w := range want {
		var found *PricingRate
		for _, r := range SeedPricingRates() {
			if r.Model == model {
				rc := r
				found = &rc
			}
		}
		if found == nil {
			t.Errorf("SeedPricingRates() does not include %s", model)
			continue
		}
		if found.InputPerMTok != w.InputPerMTok || found.OutputPerMTok != w.OutputPerMTok || found.CacheWrite5mPerMTok != w.CacheWrite5mPerMTok ||
			!eq(found.CacheWrite1hPerMTok, w.CacheWrite1hPerMTok) || found.CacheReadPerMTok != w.CacheReadPerMTok ||
			!eq(found.FastInputPerMTok, w.FastInputPerMTok) || !eq(found.FastOutputPerMTok, w.FastOutputPerMTok) {
			t.Errorf("%s rates = %+v, want %+v", model, *found, w)
		}
	}
}
