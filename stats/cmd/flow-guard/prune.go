package main

import (
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// cacheKeyMaxAge is how long a checkout directory of scripts/flow-guard's
// cache may go unused before pruneCache removes it. Every run touches its own
// directory, so a binary any checkout still calls is never old.
const cacheKeyMaxAge = 7 * 24 * time.Hour

// pruneInterval is how often pruneCache scans the cache: the scan stats every
// checkout directory, so it runs at most once per interval, timed by the mtime of
// <cache>/pruned, rather than on every guard call.
const pruneInterval = 24 * time.Hour

// cacheKey names a cache directory: a checkout's stats path, each / as %, or
// a SHA-256 key of the hashed layout the bootstrap used before, left behind
// in the operator's cache until it ages out.
var cacheKey = regexp.MustCompile(`^(%.+|[0-9a-f]{64})$`)

// pruneCache keeps scripts/flow-guard's cache from growing without bound: each
// checkout adds a directory <cache>/<stats path, each / as %>/flow-guard, and
// nothing else ever removes one, a removed worktree's included. When exe is
// such a binary it marks its own directory used and removes every sibling
// directory unused for cacheKeyMaxAge and its own directory's leftovers of a
// killed build, at most once per pruneInterval. Any other
// exe (go run, a test binary) is left alone, and every failure is ignored --
// pruning is housekeeping, never a reason for a guard to fail.
func pruneCache(exe string, now time.Time) {
	own := filepath.Dir(exe)
	cache := filepath.Dir(own)
	if filepath.Base(exe) != "flow-guard" || !cacheKey.MatchString(filepath.Base(own)) {
		return
	}
	_ = os.Chtimes(own, now, now)
	stamp := filepath.Join(cache, "pruned")
	if info, err := os.Stat(stamp); err == nil && now.Sub(info.ModTime()) < pruneInterval {
		return
	}
	if f, err := os.Create(stamp); err == nil {
		_ = f.Close()
	}
	_ = os.Chtimes(stamp, now, now)
	// A build killed before its rename leaves flow-guard.<pid>[.t] beside the
	// binary; a running build's are younger than pruneInterval.
	if leftovers, err := filepath.Glob(filepath.Join(own, "flow-guard.*")); err == nil {
		for _, p := range leftovers {
			if info, err := os.Stat(p); err == nil && now.Sub(info.ModTime()) > pruneInterval {
				_ = os.Remove(p)
			}
		}
	}
	entries, err := os.ReadDir(cache)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !cacheKey.MatchString(e.Name()) || e.Name() == filepath.Base(own) {
			continue
		}
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > cacheKeyMaxAge {
			_ = os.RemoveAll(filepath.Join(cache, e.Name()))
		}
	}
}
