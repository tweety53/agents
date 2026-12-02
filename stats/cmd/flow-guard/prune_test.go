package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPruneCache(t *testing.T) {
	cache := t.TempDir()
	now := time.Now()
	key := func(c byte) string { return strings.Repeat(string(c), 64) }
	mk := func(name string, age time.Duration) {
		d := filepath.Join(cache, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "flow-guard"), nil, 0o755); err != nil {
			t.Fatal(err)
		}
		old := now.Add(-age)
		if err := os.Chtimes(d, old, old); err != nil {
			t.Fatal(err)
		}
	}
	own := "%own%checkout%stats"
	mk(own, 30*24*time.Hour)                   // own checkout, stale: touched, kept
	mk(key('b'), 30*24*time.Hour)              // stale sibling of the old hashed layout: removed
	mk(key('c'), time.Hour)                    // fresh sibling: kept
	mk("%old%checkout%stats", 30*24*time.Hour) // stale checkout sibling: removed
	mk("%live%checkout%stats", time.Hour)      // fresh checkout sibling: kept
	mk("not-a-key", 30*24*time.Hour)

	pruneCache(filepath.Join(cache, own, "flow-guard"), now)

	for name, want := range map[string]bool{own: true, key('b'): false, key('c'): true, "not-a-key": true, "%old%checkout%stats": false, "%live%checkout%stats": true} {
		_, err := os.Stat(filepath.Join(cache, name))
		if (err == nil) != want {
			t.Errorf("%.12s kept=%v, want %v", name, err == nil, want)
		}
	}
}

func TestPruneCacheIgnoresOtherBinaries(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, strings.Repeat("b", 64))
	if err := os.Mkdir(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-30 * 24 * time.Hour)
	_ = os.Chtimes(stale, old, old)
	pruneCache(filepath.Join(dir, "flow-guard.test"), time.Now())
	if _, err := os.Stat(stale); err != nil {
		t.Errorf("a binary outside the cache layout pruned its neighbours: %v", err)
	}
}

func TestPruneCacheRunsOncePerWindow(t *testing.T) {
	cache := t.TempDir()
	now := time.Now()
	own := filepath.Join(cache, strings.Repeat("a", 64))
	stale := filepath.Join(cache, strings.Repeat("b", 64))
	for _, d := range []string{own, stale} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pruneCache(filepath.Join(own, "flow-guard"), now)
	old := now.Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	pruneCache(filepath.Join(own, "flow-guard"), now.Add(time.Hour))
	if _, err := os.Stat(stale); err != nil {
		t.Fatalf("a second run within the window pruned: %v", err)
	}
	pruneCache(filepath.Join(own, "flow-guard"), now.Add(pruneInterval+time.Hour))
	if _, err := os.Stat(stale); err == nil {
		t.Fatal("a run past the window did not prune")
	}
}

// TestPruneCacheRemovesKilledBuildLeftovers: a bootstrap build killed before
// its rename leaves flow-guard.<pid> and flow-guard.<pid>.t in its checkout's
// directory, which no later build reuses.
func TestPruneCacheRemovesKilledBuildLeftovers(t *testing.T) {
	cache := t.TempDir()
	now := time.Now()
	own := filepath.Join(cache, "%own%checkout%stats")
	if err := os.MkdirAll(own, 0o755); err != nil {
		t.Fatal(err)
	}
	old := now.Add(-2 * pruneInterval)
	for name, age := range map[string]time.Time{"flow-guard": old, "flow-guard.123": old, "flow-guard.123.t": old, "flow-guard.456": now} {
		p := filepath.Join(own, name)
		if err := os.WriteFile(p, nil, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, age, age); err != nil {
			t.Fatal(err)
		}
	}
	pruneCache(filepath.Join(own, "flow-guard"), now)
	for name, want := range map[string]bool{"flow-guard": true, "flow-guard.123": false, "flow-guard.123.t": false, "flow-guard.456": true} {
		if _, err := os.Stat(filepath.Join(own, name)); (err == nil) != want {
			t.Errorf("%s kept=%v, want %v", name, err == nil, want)
		}
	}
}
