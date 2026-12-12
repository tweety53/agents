package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type quotaDaemon struct {
	mu     sync.Mutex
	latest string // GET latest body; "" answers 204
	puts   []string
}

func (d *quotaDaemon) server(t *testing.T) *httptest.Server {
	return httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/quota-snapshots/latest":
			if d.latest == "" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			_, _ = w.Write([]byte(d.latest))
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/quota-snapshots":
			b, _ := io.ReadAll(r.Body)
			d.puts = append(d.puts, strings.TrimSpace(string(b)))
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	}))
}

var quotaNow = time.Date(2026, 12, 9, 14, 30, 0, 0, time.UTC)

func runQuotaSnapshot(env testEnv, addr, stdin string) (int, string) {
	var stderr bytes.Buffer
	code := runQuota(context.Background(), []string{"snapshot", "-addr", addr}, env.get, strings.NewReader(stdin), &stderr, func() time.Time { return quotaNow })
	return code, stderr.String()
}

const quotaStatusLine = `{"rate_limits":{"seven_day":{"used_percentage":42.5}}}`

// smoke: core — flow quota snapshot writes at most one snapshot an hour
func TestQuotaSnapshotThrottlesToOneAnHour(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	d := &quotaDaemon{}
	srv := d.server(t)
	defer srv.Close()
	if code, errOut := runQuotaSnapshot(env, srv.URL, quotaStatusLine); code != 0 || errOut != "" {
		t.Fatalf("snapshot = %d %q", code, errOut)
	}
	if len(d.puts) != 1 || d.puts[0] != `{"pct":42.5}` {
		t.Fatalf("puts = %q, want one PUT of 42.5", d.puts)
	}
	d.latest = `{"takenAt":"2026-12-09T13:31:00Z","pct":42}` // 59 min ago
	runQuotaSnapshot(env, srv.URL, quotaStatusLine)
	if len(d.puts) != 1 {
		t.Fatalf("puts = %q, want none within the hour", d.puts)
	}
	d.latest = `{"takenAt":"2026-12-09T13:30:00Z","pct":42}` // an hour ago
	runQuotaSnapshot(env, srv.URL, quotaStatusLine)
	if len(d.puts) != 2 {
		t.Fatalf("puts = %q, want a second once an hour passed", d.puts)
	}
}

// A latest snapshot dated in the future must not suppress writes.
func TestQuotaSnapshotIgnoresFutureLatest(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	d := &quotaDaemon{latest: `{"takenAt":"2026-12-09T15:00:00Z","pct":42}`}
	srv := d.server(t)
	defer srv.Close()
	runQuotaSnapshot(env, srv.URL, quotaStatusLine)
	if len(d.puts) != 1 {
		t.Fatalf("puts = %q, want one despite a future-dated latest", d.puts)
	}
}

func TestQuotaSnapshotSilentNoOps(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	d := &quotaDaemon{}
	srv := d.server(t)
	for _, in := range []string{``, `not json`, `{}`, `{"rate_limits":{}}`, `{"rate_limits":{"seven_day":{}}}`, `{"rate_limits":{"seven_day":{"used_percentage":140}}}`} {
		if code, errOut := runQuotaSnapshot(env, srv.URL, in); code != 0 || errOut != "" {
			t.Errorf("%q = %d %q, want silent 0", in, code, errOut)
		}
	}
	if len(d.puts) != 0 {
		t.Fatalf("puts = %q, want none", d.puts)
	}
	srv.Close()
	if code, errOut := runQuotaSnapshot(env, srv.URL, quotaStatusLine); code != 0 || errOut != "" {
		t.Fatalf("flowd down = %d %q, want silent 0", code, errOut)
	}
}

func quotaStatusLineResetting(pct float64, resetsAt time.Time) string {
	return fmt.Sprintf(`{"rate_limits":{"seven_day":{"used_percentage":%v,"resets_at":%d}}}`, pct, resetsAt.Unix())
}

// A lower reading is stored only when the latest snapshot predates the reading's window.
func TestQuotaSnapshotLowerReadingNeedsARealReset(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	d := &quotaDaemon{latest: `{"takenAt":"2026-12-09T10:00:00Z","pct":42}`}
	srv := d.server(t)
	defer srv.Close()

	// Window began 12-05: the latest snapshot lies inside it, so 19 is a stale session's reading.
	runQuotaSnapshot(env, srv.URL, quotaStatusLineResetting(19, time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)))
	if len(d.puts) != 0 {
		t.Fatalf("puts = %q, want a stale lower reading skipped", d.puts)
	}
	// Window began 12-09 12:00, after the latest snapshot: a genuine reset.
	runQuotaSnapshot(env, srv.URL, quotaStatusLineResetting(3, time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)))
	if len(d.puts) != 1 || d.puts[0] != `{"pct":3}` {
		t.Fatalf("puts = %q, want the post-reset reading stored", d.puts)
	}
}

func TestQuotaSnapshotHigherReadingStoredWithResetsAt(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	d := &quotaDaemon{latest: `{"takenAt":"2026-12-09T10:00:00Z","pct":42}`}
	srv := d.server(t)
	defer srv.Close()
	runQuotaSnapshot(env, srv.URL, quotaStatusLineResetting(50, time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)))
	if len(d.puts) != 1 || d.puts[0] != `{"pct":50}` {
		t.Fatalf("puts = %q, want the higher reading stored", d.puts)
	}
}

func TestQuotaSnapshotLowerReadingWithoutResetsAtUnchanged(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	d := &quotaDaemon{latest: `{"takenAt":"2026-12-09T10:00:00Z","pct":42}`}
	srv := d.server(t)
	defer srv.Close()
	runQuotaSnapshot(env, srv.URL, quotaStatusLine)
	if len(d.puts) != 1 {
		t.Fatalf("puts = %q, want a lower reading stored when resets_at is absent", d.puts)
	}
}
