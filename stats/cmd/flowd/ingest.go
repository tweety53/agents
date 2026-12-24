package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"time"

	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/records"
)

// ingestLines is one tick of ingesting a file writers append one JSON line per run to. A tick
// with no path+".ingest" renames path to it and records nothing, so a writer that opened path just
// before the rename has a whole tick to finish. The next tick records the lines and removes the
// file, keeping it when record fails. No file is a no-op.
func ingestLines(ctx context.Context, path string, record func(context.Context, [][]byte) error) error {
	taken := path + ".ingest"
	body, err := os.ReadFile(taken)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.Rename(path, taken); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if err != nil {
		return err
	}
	if err := record(ctx, bytes.Split(body, []byte("\n"))); err != nil {
		return err
	}
	return os.Remove(taken)
}

// ingestGuardRuns is one tick of the guard-runs ingestion (records.GuardRunsPath). A line's project
// is its worktree's (config.ProjectKey); a worktree that no longer resolves passes "", which the
// store keys by the change whose worktrees map names it. A torn line, or one with no guard,
// worktree or time, is skipped, as is a run record refuses. A nil commonDir runs git.
func ingestGuardRuns(ctx context.Context, path string, commonDir func(absDir string) (string, error), record func(context.Context, []string, []records.GuardRun) error) error {
	return ingestLines(ctx, path, func(ctx context.Context, lines [][]byte) error {
		var keys []string
		var runs []records.GuardRun
		resolved := map[string]string{}
		for _, line := range lines {
			var r records.GuardRun
			if json.Unmarshal(line, &r) != nil || r.Guard == "" || r.Worktree == "" || r.RecordedAt.IsZero() {
				continue
			}
			key, ok := resolved[r.Worktree]
			if !ok {
				if commonDir == nil {
					key, _, _ = config.ProjectKey(r.Worktree)
				} else {
					key, _, _ = config.ProjectKeyFrom(r.Worktree, commonDir)
				}
				resolved[r.Worktree] = key
			}
			keys, runs = append(keys, key), append(runs, r)
		}
		return record(ctx, keys, runs)
	})
}

// runIngest runs tick every interval until ctx ends, logging a failed tick.
func runIngest(ctx context.Context, what, path string, tick func(context.Context, string) error, interval time.Duration, logger *slog.Logger) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := tick(ctx, path); err != nil {
				logger.Warn("flowd: "+what+" ingest failed, retried next tick", "path", path, "error", err)
			}
		}
	}
}
