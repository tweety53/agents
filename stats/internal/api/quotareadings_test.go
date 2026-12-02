package api_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tweety53/agents/stats/internal/api"
	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/store"
)

type fakeQuotaReadings struct {
	days map[string]float64
}

func (f *fakeQuotaReadings) QuotaReadings(_ context.Context, from, to string) ([]store.QuotaReading, error) {
	out := []store.QuotaReading{}
	for _, d := range []string{"2026-06-10", "2026-06-11", "2026-06-12"} {
		if pct, ok := f.days[d]; ok && d >= from && d <= to {
			out = append(out, store.QuotaReading{Day: d, Pct: pct})
		}
	}
	return out, nil
}

func (f *fakeQuotaReadings) PutQuotaReading(_ context.Context, day string, pct float64) error {
	f.days[day] = pct
	return nil
}

func (f *fakeQuotaReadings) DeleteQuotaReading(_ context.Context, day string) error {
	delete(f.days, day)
	return nil
}

// TestQuotaReadingsRoutes pins GET/PUT/DELETE /api/v1/quota-readings: a
// windowed read, a set and a clear per day, and the 400s a malformed day,
// an out-of-range %, a missing or over-long window earn before the store.
func TestQuotaReadingsRoutes(t *testing.T) {
	t.Parallel()
	f := &fakeQuotaReadings{days: map[string]float64{"2026-06-10": 40}}
	cfg := config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}
	fs := newFakeStore()
	srv, err := api.New(cfg, fs, fs, fs, fs, nil, api.WithQuotaReadings(f))
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	do := func(method, path, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+path, bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		return resp.StatusCode, buf.String()
	}

	if status, body := do("PUT", "/api/v1/quota-readings/2026-06-11", `{"pct": 47.5}`); status != http.StatusNoContent {
		t.Fatalf("PUT status %d, body %s", status, body)
	}
	if status, body := do("GET", "/api/v1/quota-readings?from=2026-06-10&to=2026-06-12", ""); status != http.StatusOK ||
		body != `[{"day":"2026-06-10","pct":40},{"day":"2026-06-11","pct":47.5}]`+"\n" {
		t.Errorf("GET = %d %s", status, body)
	}
	// 2024-01-01..2024-12-31 (a leap year) inclusive is 366 days, exactly the limit.
	if status, body := do("GET", "/api/v1/quota-readings?from=2024-01-01&to=2024-12-31", ""); status != http.StatusOK {
		t.Errorf("GET of a 366-day window = %d %s, want 200", status, body)
	}
	if status, body := do("DELETE", "/api/v1/quota-readings/2026-06-10", ""); status != http.StatusNoContent {
		t.Errorf("DELETE status %d, body %s", status, body)
	}
	if _, ok := f.days["2026-06-10"]; ok {
		t.Errorf("DELETE left 2026-06-10 in the store")
	}

	for _, c := range []struct{ method, path, body string }{
		{"PUT", "/api/v1/quota-readings/06-11-2026", `{"pct": 1}`},
		{"PUT", "/api/v1/quota-readings/2026-06-11", `{"pct": 100.5}`},
		{"PUT", "/api/v1/quota-readings/2026-06-11", `{"pct": -1}`},
		{"PUT", "/api/v1/quota-readings/2026-06-11", `{}`},
		{"DELETE", "/api/v1/quota-readings/nope", ""},
		{"GET", "/api/v1/quota-readings?from=2026-06-10", ""},
		{"GET", "/api/v1/quota-readings?from=2025-01-01&to=2026-06-12", ""},
		// 2025-01-01..2026-01-02 inclusive is 367 days, one more than the limit.
		{"GET", "/api/v1/quota-readings?from=2025-01-01&to=2026-01-02", ""},
	} {
		if status, body := do(c.method, c.path, c.body); status != http.StatusBadRequest {
			t.Errorf("%s %s %s = %d %s, want 400", c.method, c.path, c.body, status, body)
		}
	}
}
