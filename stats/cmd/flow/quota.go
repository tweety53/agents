package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/tweety53/agents/stats/internal/client"
)

const quotaUsage = `usage: flow quota snapshot [-addr url] [-timeout dur] < statusline.json

Reads the Claude Code status-line JSON on stdin and, when it carries
.rate_limits.seven_day.used_percentage (0-100) and flowd's latest weekly-quota
snapshot is not within the past hour, asks flowd to store it; flowd stamps
it with its now and stores it only when it holds no snapshot from the past hour.
A reading lower than the latest snapshot is a stale session's, and is skipped,
unless .rate_limits.seven_day.resets_at (Unix seconds) shows its window began
after that snapshot was taken (a real weekly reset); without resets_at it is
stored. Silent exit 0 when the field is absent, the hour is not up, the reading
is stale, or flowd is unreachable: it runs on every status-line refresh.
`

// quotaSnapshotTimeout keeps a status-line refresh from waiting on flowd.
const quotaSnapshotTimeout = 500 * time.Millisecond

// quotaSnapshotEvery is the least time between two stored snapshots.
const quotaSnapshotEvery = time.Hour

// quotaWindow is the length of the weekly quota window.
const quotaWindow = 7 * 24 * time.Hour

func runQuota(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdin io.Reader, stderr io.Writer, now func() time.Time) int {
	if len(args) == 0 || args[0] != "snapshot" {
		fmt.Fprint(stderr, quotaUsage)
		return 2
	}
	fset := flag.NewFlagSet("flow quota snapshot", flag.ContinueOnError)
	fset.SetOutput(stderr)
	var f storeConnFlags
	registerRecordsAddrFlag(fset, &f.addr, getenv)
	fset.DurationVar(&f.timeout, "timeout", quotaSnapshotTimeout, "store request timeout")
	if err := fset.Parse(args[1:]); err != nil || fset.NArg() != 0 {
		fmt.Fprint(stderr, quotaUsage)
		return 2
	}
	var in struct {
		RateLimits struct {
			SevenDay struct {
				UsedPercentage *float64 `json:"used_percentage"`
				ResetsAt       *int64   `json:"resets_at"`
			} `json:"seven_day"`
		} `json:"rate_limits"`
	}
	if err := json.NewDecoder(stdin).Decode(&in); err != nil {
		return 0
	}
	pct := in.RateLimits.SevenDay.UsedPercentage
	if pct == nil || *pct < 0 || *pct > 100 {
		return 0
	}
	resets := in.RateLimits.SevenDay.ResetsAt
	_, _ = withFlowdClient(ctx, deps, f, func(ctx context.Context, cl *client.Client) (struct{}, error) {
		last, ok, err := cl.LatestQuotaSnapshot(ctx)
		if err != nil {
			return struct{}{}, err
		}
		if d := now().Sub(last.TakenAt); ok && d >= 0 && d < quotaSnapshotEvery {
			return struct{}{}, err
		}
		if ok && *pct < last.Pct && resets != nil && !last.TakenAt.Before(time.Unix(*resets, 0).Add(-quotaWindow)) {
			return struct{}{}, nil // lower inside the same window: a stale session's reading
		}
		return struct{}{}, cl.PutQuotaSnapshot(ctx, *pct)
	})
	return 0
}
