package store_test

import (
	"context"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/store"
)

// TestQuotaSnapshotsPutListLatest covers a snapshot's life: put at an
// instant, read back in time order within the half-open window [from, to),
// the latest read alone, and the CHECK refusing a % over 100.
func TestQuotaSnapshotsPutListLatest(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()
	at := func(h int) time.Time { return time.Date(2026, 6, 10, h, 0, 0, 0, time.UTC) }

	if _, ok, err := st.LatestQuotaSnapshot(ctx); err != nil || ok {
		t.Fatalf("LatestQuotaSnapshot on empty = %v %v, want none", ok, err)
	}
	for h, pct := range map[int]float64{3: 40, 1: 38.5, 2: 39, 5: 41} {
		if err := st.PutQuotaSnapshot(ctx, at(h), pct); err != nil {
			t.Fatalf("PutQuotaSnapshot %d: %v", h, err)
		}
	}
	got, err := st.QuotaSnapshots(ctx, at(1), at(5))
	if err != nil {
		t.Fatalf("QuotaSnapshots: %v", err)
	}
	want := []store.QuotaSnapshot{{TakenAt: at(1), Pct: 38.5}, {TakenAt: at(2), Pct: 39}, {TakenAt: at(3), Pct: 40}}
	if len(got) != len(want) {
		t.Fatalf("QuotaSnapshots = %+v, want %+v", got, want)
	}
	for i := range got {
		if !got[i].TakenAt.Equal(want[i].TakenAt) || got[i].Pct != want[i].Pct {
			t.Errorf("QuotaSnapshots[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	latest, ok, err := st.LatestQuotaSnapshot(ctx)
	if err != nil || !ok || !latest.TakenAt.Equal(at(5)) || latest.Pct != 41 {
		t.Errorf("LatestQuotaSnapshot = %+v %v %v, want 05:00 41", latest, ok, err)
	}
	if err := st.PutQuotaSnapshot(ctx, at(6), 101); err == nil {
		t.Errorf("PutQuotaSnapshot 101%% = nil, want the CHECK refusing it")
	}
}

// TestMigration0144MovesQuotaReadingsIntoSnapshots pins 0144: each manual
// reading r(D) becomes a snapshot at noon UTC of D-1 -- the old view gave
// r(D+1)-r(D) to day D, the new one gives last(D)-last(D-1), so r(D) is the
// last of D-1 -- and quota_readings is gone.
func TestMigration0144MovesQuotaReadingsIntoSnapshots(t *testing.T) {
	t.Parallel()
	_, pool := newRecordStore(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("exec %q: %v", sql, err)
		}
	}
	exec(`DROP TABLE quota_snapshots`)
	exec(`CREATE TABLE quota_readings (day date PRIMARY KEY, pct double precision NOT NULL, updated_at timestamptz NOT NULL DEFAULT now())`)
	exec(`INSERT INTO quota_readings (day, pct) VALUES ('2026-06-10', 40), ('2026-06-11', 47.5)`)
	b, err := os.ReadFile("migrations/0144_quota_snapshots.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(string(b))
	rows, err := pool.Query(ctx, `SELECT taken_at, pct FROM quota_snapshots ORDER BY taken_at`)
	if err != nil {
		t.Fatal(err)
	}
	var got []store.QuotaSnapshot
	for rows.Next() {
		var s store.QuotaSnapshot
		if err := rows.Scan(&s.TakenAt, &s.Pct); err != nil {
			t.Fatal(err)
		}
		s.TakenAt = s.TakenAt.UTC()
		got = append(got, s)
	}
	want := []store.QuotaSnapshot{
		{TakenAt: time.Date(2026, 6, 9, 12, 0, 0, 0, time.UTC), Pct: 40},
		{TakenAt: time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC), Pct: 47.5},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("snapshots = %+v, want %+v", got, want)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_tables WHERE tablename = 'quota_readings'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("quota_readings still present (%d, %v)", n, err)
	}
}

// TestPutQuotaSnapshotAtMostHourly pins the server-side throttle: a put within
// an hour after an existing snapshot stores nothing yet succeeds, a put an hour
// on stores, and a future-dated snapshot does not suppress a put.
func TestPutQuotaSnapshotAtMostHourly(t *testing.T) {
	t.Parallel()
	st := newTestStore(t)
	ctx := context.Background()
	at := func(h, m int) time.Time { return time.Date(2026, 6, 10, h, m, 0, 0, time.UTC) }
	for _, p := range []struct {
		at  time.Time
		pct float64
	}{{at(20, 0), 50}, {at(10, 0), 40}, {at(10, 59), 41}, {at(11, 0), 42}} {
		if err := st.PutQuotaSnapshot(ctx, p.at, p.pct); err != nil {
			t.Fatalf("PutQuotaSnapshot %v: %v", p.at, err)
		}
	}
	got, err := st.QuotaSnapshots(ctx, at(0, 0), at(23, 0))
	if err != nil {
		t.Fatal(err)
	}
	want := []store.QuotaSnapshot{{TakenAt: at(10, 0), Pct: 40}, {TakenAt: at(11, 0), Pct: 42}, {TakenAt: at(20, 0), Pct: 50}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("snapshots = %+v, want %+v", got, want)
	}
}
