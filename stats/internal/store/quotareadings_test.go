package store_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/tweety53/agents/stats/internal/store"
)

// TestQuotaReadingsPutListDelete covers a reading's whole life: put, read
// back in day order within the inclusive window, overwritten by a second put
// on the same day, and gone after its delete.
func TestQuotaReadingsPutListDelete(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()

	for day, pct := range map[string]float64{"2026-06-10": 40, "2026-06-12": 55.5, "2026-06-11": 47, "2026-06-20": 3} {
		if err := st.PutQuotaReading(ctx, day, pct); err != nil {
			t.Fatalf("PutQuotaReading %s: %v", day, err)
		}
	}
	if err := st.PutQuotaReading(ctx, "2026-06-11", 48); err != nil {
		t.Fatalf("PutQuotaReading overwrite: %v", err)
	}

	got, err := st.QuotaReadings(ctx, "2026-06-11", "2026-06-12")
	if err != nil {
		t.Fatalf("QuotaReadings: %v", err)
	}
	want := []store.QuotaReading{{Day: "2026-06-11", Pct: 48}, {Day: "2026-06-12", Pct: 55.5}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("QuotaReadings = %+v, want %+v", got, want)
	}

	if err := st.DeleteQuotaReading(ctx, "2026-06-12"); err != nil {
		t.Fatalf("DeleteQuotaReading: %v", err)
	}
	if err := st.DeleteQuotaReading(ctx, "2026-06-12"); err != nil {
		t.Errorf("DeleteQuotaReading of an absent day = %v, want nil", err)
	}
	got, err = st.QuotaReadings(ctx, "2026-06-01", "2026-06-30")
	if err != nil {
		t.Fatalf("QuotaReadings: %v", err)
	}
	want = []store.QuotaReading{{Day: "2026-06-10", Pct: 40}, {Day: "2026-06-11", Pct: 48}, {Day: "2026-06-20", Pct: 3}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("QuotaReadings after delete = %+v, want %+v", got, want)
	}

	if err := st.PutQuotaReading(ctx, "2026-06-13", 101); err == nil {
		t.Errorf("PutQuotaReading 101%% = nil, want the CHECK refusing it")
	}
}
