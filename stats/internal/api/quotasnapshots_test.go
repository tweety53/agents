package api_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/api"
	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/store"
)

type fakeQuotaSnapshots struct {
	snaps []store.QuotaSnapshot
}

func (f *fakeQuotaSnapshots) QuotaSnapshots(_ context.Context, from, to time.Time) ([]store.QuotaSnapshot, error) {
	out := []store.QuotaSnapshot{}
	for _, s := range f.snaps {
		if !s.TakenAt.Before(from) && s.TakenAt.Before(to) {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeQuotaSnapshots) LatestQuotaSnapshot(context.Context) (store.QuotaSnapshot, bool, error) {
	if len(f.snaps) == 0 {
		return store.QuotaSnapshot{}, false, nil
	}
	return f.snaps[len(f.snaps)-1], true, nil
}

func (f *fakeQuotaSnapshots) PutQuotaSnapshot(_ context.Context, at time.Time, pct float64) error {
	f.snaps = append(f.snaps, store.QuotaSnapshot{TakenAt: at, Pct: pct})
	return nil
}

// TestQuotaSnapshotsRoutes pins /api/v1/quota-snapshots: PUT stamps the
// server's now, GET reads a half-open window of instants, GET latest answers
// 204 when empty, and a bad % or window earns 400 before the store.
func TestQuotaSnapshotsRoutes(t *testing.T) {
	t.Parallel()
	f := &fakeQuotaSnapshots{}
	cfg := config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}
	fs := newFakeStore()
	srv, err := api.New(cfg, fs, fs, fs, fs, nil, api.WithQuotaSnapshots(f))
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

	if status, body := do("GET", "/api/v1/quota-snapshots/latest", ""); status != http.StatusNoContent {
		t.Errorf("GET latest on empty = %d %s, want 204", status, body)
	}
	before := time.Now()
	if status, body := do("PUT", "/api/v1/quota-snapshots", `{"pct": 47.5}`); status != http.StatusNoContent {
		t.Fatalf("PUT status %d, body %s", status, body)
	}
	if len(f.snaps) != 1 || f.snaps[0].Pct != 47.5 || f.snaps[0].TakenAt.Before(before) || time.Since(f.snaps[0].TakenAt) > time.Minute {
		t.Fatalf("stored %+v, want 47.5 stamped now", f.snaps)
	}
	f.snaps[0].TakenAt = time.Date(2026, 6, 10, 9, 0, 0, 0, time.UTC)
	if status, body := do("GET", "/api/v1/quota-snapshots/latest", ""); status != http.StatusOK || body != `{"takenAt":"2026-06-10T09:00:00Z","pct":47.5}`+"\n" {
		t.Errorf("GET latest = %d %s", status, body)
	}
	if status, body := do("GET", "/api/v1/quota-snapshots?from=2026-06-10T00:00:00Z&to=2026-06-11T00:00:00Z", ""); status != http.StatusOK ||
		body != `[{"takenAt":"2026-06-10T09:00:00Z","pct":47.5}]`+"\n" {
		t.Errorf("GET = %d %s", status, body)
	}
	for _, c := range []struct{ method, path, body string }{
		{"PUT", "/api/v1/quota-snapshots", `{"pct": 100.5}`},
		{"PUT", "/api/v1/quota-snapshots", `{"pct": -1}`},
		{"PUT", "/api/v1/quota-snapshots", `{}`},
		{"GET", "/api/v1/quota-snapshots?from=2026-06-10T00:00:00Z", ""},
		{"GET", "/api/v1/quota-snapshots?from=2026-06-10&to=2026-06-11", ""},
		{"GET", "/api/v1/quota-snapshots?from=2026-06-11T00:00:00Z&to=2026-06-10T00:00:00Z", ""},
		{"GET", "/api/v1/quota-snapshots?from=2025-01-01T00:00:00Z&to=2026-06-12T00:00:00Z", ""},
	} {
		if status, body := do(c.method, c.path, c.body); status != http.StatusBadRequest {
			t.Errorf("%s %s %s = %d %s, want 400", c.method, c.path, c.body, status, body)
		}
	}
	for _, path := range []string{"/api/v1/quota-readings?from=2026-06-10&to=2026-06-11"} {
		if status, _ := do("GET", path, ""); status == http.StatusOK {
			t.Errorf("GET %s = 200, want the manual-readings route gone", path)
		}
	}
}
