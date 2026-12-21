// Command flowd is the daemon that owns the flow PostgreSQL pool and
// serves the state API. It binds loopback only -- a non-loopback
// FLOWD_HOST is refused before any listener is opened -- and shuts down
// gracefully: in-flight requests complete before the connection pool
// closes.
//
// It claims its port before its database: run validates the configuration
// and opens the listener before store.Open is reached, so a start refused
// because another daemon holds the port runs no migration, seeds no
// pricing and harvests no transcript.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/tweety53/agents/stats/internal/api"
	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/harvest"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
	"github.com/tweety53/agents/stats/internal/web"
)

// roleCostsSince is when the role-costs figures (Spend by stage's roles table) start: the operator reset it on
// 2026-11-20 to the start of the kan-1092 run (15:15 UTC), so they ignore every
// dispatch started earlier. Nothing is deleted; the Reviewers, findings and run views read the same rows in full.
var roleCostsSince = time.Date(2026, 11, 20, 15, 15, 0, 0, time.UTC)

// shutdownGrace bounds how long Serve's graceful shutdown waits for
// in-flight requests to finish before giving up and closing the
// connection pool anyway.
const shutdownGrace = 15 * time.Second

// harvestInterval is how often the transcript watcher scans
// ~/.claude/projects (or FLOW_TRANSCRIPTS_DIR) for new bytes. This is
// off the pipeline's hot path --
// nothing a CLI command does waits on it -- so it favors a short enough
// interval that token figures show up in the statistics views soon after
// a stage runs, without polling the filesystem tree aggressively enough
// to matter.
const harvestInterval = 5 * time.Second

// sweepInterval is how often the abandoned-stage sweeper scans for stage
// runs whose session has gone silent. Off the pipeline's hot path, like
// harvestInterval above, so it favors an
// interval short enough that an abandoned stage shows up in the
// rework-rate view soon after its timeout elapses, without adding
// meaningful load to a local Postgres instance.
const sweepInterval = 1 * time.Minute

// sweepSilenceTimeout bounds how long a stage run may sit open with no end
// mark before the sweeper closes it with outcome "abandoned" (design.md's
// "Stage marks": "The daemon sweeps stages whose session has been silent
// past a timeout"). Set well above this pipeline's longest ordinary stage
// -- `/flow`'s "SDD + TDD per task" can legitimately run for hours on
// a large task, and the review panel dispatches its own long-running
// subagents -- so the sweeper only ever catches a session that will never
// send an end mark, never one still genuinely working.
const sweepSilenceTimeout = 6 * time.Hour

// runSweep calls store.SweepAbandoned every sweepInterval until ctx is done.
func runSweep(ctx context.Context, st *store.Store, logger *slog.Logger) {
	ticker := time.NewTicker(sweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			n, err := st.SweepAbandoned(ctx, time.Now().Add(-sweepSilenceTimeout))
			if err != nil {
				logger.Warn("sweep: run failed", "error", fmt.Errorf("sweep: %w", err))
			} else if n > 0 {
				logger.Info("sweep: closed abandoned stage runs", "count", n)
			}
		}
	}
}

// sweepEnabled is false when FLOW_SWEEP_OFF is set: the UI-test stack's
// fixture holds open stage runs dated in the past (cmd/uitest-seed), which
// the sweeper would close as abandoned a minute after the daemon starts.
func sweepEnabled(getenv func(string) string) bool {
	return getenv("FLOW_SWEEP_OFF") == ""
}

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))

	if err := run(logger); err != nil {
		logger.Error("flowd exiting", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	cfg, err := config.FromEnv()
	if err != nil {
		// A malformed FLOWD_PORT lands here: refused before anything
		// else starts, per config.ErrInvalidPort -- never silently
		// defaulted to a working-but-wrong port.
		return err
	}

	// Before anything opens the database: the loopback rule, then the
	// listener. Everything below runs only once this daemon holds the port
	// it is about to serve.
	if err := cfg.Validate(); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", cfg.Addr())
	if err != nil {
		return fmt.Errorf("flowd: listen on %s: %w", cfg.Addr(), err)
	}
	// This covers the window between the listener opening and srv.Serve
	// taking ownership of it: store.Open, the migrations, the seeding,
	// web.FS and api.New below each return with the port still held
	// otherwise, and every other resource in this function is released by
	// an explicit defer. Serve closes the listener itself on shutdown, so
	// on the ordinary path this call finds it already closed and returns
	// that error -- discarded here deliberately, since a close that
	// reports the work already done is exactly what is wanted.
	defer func() { _ = ln.Close() }()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, cfg.DSN)
	if err != nil {
		return err
	}
	defer st.Close()

	if err := st.RunMigrations(ctx); err != nil {
		return err
	}

	// Task 23: publish the real pricing rates before anything might call
	// Price -- the watcher's harvest loop starts below, and it could touch a stage run whose cost
	// depends on these rows already existing. SeedPricing's ON CONFLICT
	// upsert (store.Store.PutPricing) makes this a no-op on every
	// subsequent startup, so seeding unconditionally on every run is
	// correct, not merely convenient.
	if err := st.SeedPricing(ctx); err != nil {
		return err
	}
	// Rows harvested before their model's rate was seeded keep no cost:
	// no later harvest pass revisits them. A failure only leaves them so.
	if err := st.RepriceUnpriced(ctx); err != nil {
		logger.Warn("flowd did not reprice rows harvested before their rate", "error", err)
	}

	// KAN-914: a workspace daemon's fresh flow_<id> database has no
	// projects row, and every record write keyed on the project refuses
	// until one exists. Seed it from the working directory -- the same
	// checkout originRemote already reads -- with the key every flow CLI
	// write derives. A failure is logged, never fatal: the daemon then
	// starts exactly as it did before this seed existed.
	if seedsWorkspaceProject(cfg.DSN) {
		if key, mainCheckout, err := config.ProjectKey("."); err != nil {
			logger.Warn("flowd did not seed the workspace project row", "error", err)
		} else if err := st.EnsureProject(ctx, key, mainCheckout); err != nil {
			logger.Warn("flowd did not seed the workspace project row", "project_key", key, "error", err)
		}
	}

	// Task 12: embed and serve the SPA at "/". internal/web.FS requires
	// stats/web/vite.config.ts's outDir (internal/web/dist) to already
	// exist and contain a real build -- go:embed itself refuses to
	// compile this binary otherwise (internal/web/embed.go's own doc
	// comment), which is this task's "fails loudly at compile time, not
	// silently at runtime" requirement. cmd/flowd is therefore the one
	// package in this daemon that requires `vite build` to have run
	// first; internal/api's own tests do not, since api.ServerConfig.SPA is the
	// only place that dependency is wired in.
	distFS, err := web.FS()
	if err != nil {
		return err
	}
	spaHandler, err := web.Handler(distFS)
	if err != nil {
		return err
	}

	transcriptsRoot, err := harvest.DefaultTranscriptsRoot()
	if err != nil {
		return err
	}
	agentEnd := func(agentID string) (time.Time, bool) {
		at, found, err := harvest.AgentTranscriptEnd(transcriptsRoot, agentID)
		if err != nil {
			logger.Warn("flowd: read agent transcript end failed, the row ends at the daemon's clock", "agent_id", agentID, "error", err)
		}
		return at, found
	}
	srv, err := api.New(cfg, st, st, st, st, logger, api.ServerConfig{
		SPA:             spaHandler,
		ChangeFiles:     st,
		Runs:            st,
		TranscriptsRoot: transcriptsRoot,
		QuotaSnapshots:  st,
		Policy:          st,
		RoleCosts:       st,
		RoleCostsSince:  roleCostsSince,
		CommitBase:      commitBaseFromRemote(originRemote()),
		Build:           buildIdentity(),
		AgentEnd:        agentEnd,
	})
	if err != nil {
		// api.New calls config.Config.Validate itself, which keeps
		// internal/api correct for any other caller, but the loopback
		// rule is no longer enforced here for this daemon: run
		// above already refused a non-loopback FLOWD_HOST, before the
		// listener it hands to Serve below was opened.
		return err
	}

	watchCtx, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	if isDevWorkspaceDB(cfg.DSN) {
		// The guard-runs file lies under the shared state root: only
		// the dev workspace's daemon collects it.
		go runIngest(watchCtx, "guard-runs", records.GuardRunsPath(os.Getenv), func(ctx context.Context, path string) error {
			return ingestGuardRuns(ctx, path, nil, st.RecordGuardRuns)
		}, harvestInterval, logger)
	}

	// Task 9: harvest session transcripts and attribute their usage to
	// open stage windows. st (a *store.Store) satisfies both
	// harvest.WindowSource (via the storeWindowSource adapter below,
	// backed by QueryStageRuns' session_id filter) and harvest.HarvestSink
	// directly -- GetHarvestOffset and CommitHarvestBatch's signatures
	// already match the interface harvest.go declares, so no adapter is
	// needed for that half. Their atomicity (one transaction covers both
	// a batch's additive metrics and its offset advance) is what removed
	// this daemon's earlier local harvest-offsets.json file entirely --
	// see watcher.go's own doc comment on HarvestSink for why a purely
	// local, separately-committed offset was unsafe (task 9's post-commit
	// review, findings F1 and its follow-up).
	attributor := harvest.NewAttributor(storeWindowSource{st})
	// Task 23: price every stage run a batch touches, once
	// CommitHarvestBatch has reported it applied (harvest.Pricer's own
	// doc comment explains why after, never inside, that commit). st
	// satisfies harvest.Pricer directly -- Price's signature already
	// matches it (compile-time check below) -- so, like HarvestSink, no
	// adapter is needed here.
	watcher := newTranscriptWatcher(transcriptsRoot, st, attributor, logger)
	go watcher.Run(watchCtx, harvestInterval)

	// Close stage runs whose session has gone silent past sweepSilenceTimeout,
	// with outcome "abandoned" -- design.md's "Stage marks". A failed pass is
	// logged and the loop keeps sweeping. A stage run this closes may still
	// receive a late harvest batch afterwards for messages inside its
	// now-fixed window -- see harvest.WindowSource's own doc comment
	// (attribute.go) for why that is deliberate, not a race left unhandled.
	if sweepEnabled(os.Getenv) {
		go runSweep(watchCtx, st, logger)
	}

	serveErr := make(chan error, 1)
	go func() {
		logger.Info("flowd listening", "addr", cfg.Addr())
		serveErr <- srv.Serve(ln)
	}()

	select {
	case <-ctx.Done():
		logger.Info("flowd shutting down", "signal", ctx.Err())
	case err := <-serveErr:
		return err
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}

	// Serve's goroutine returns nil once Shutdown has drained it;
	// wait for that so the store's pool (deferred above) closes only after
	// every in-flight request has actually finished, not merely after
	// Shutdown decided it was done.
	return <-serveErr
}

// newTranscriptWatcher builds the harvest.Watcher the daemon runs, over the
// Claude Code transcripts root.
// Extracted out of run so wiring_test.go can call it directly and assert on
// the *constructed* Watcher through TestDaemonWiresTheRealStore's
// reflection over Watcher's deps field, rather than on this file's own
// source text. harvest.Deps collapses every dependency into one required
// NewWatcher parameter, so dropping one here is a compile error rather than
// a silently inert option. st (a
// *store.Store) satisfies harvest.Deps whole, with no adapter --
// DispatchWindowsForSession returns harvest.DispatchWindow and
// MergeDispatchMetrics matches harvest.DispatchMetricsSink, exactly like
// HarvestSink and Pricer already did (compile-time checks below).
// harvestSources builds the active transcript harvest sources based on
// FLOW_HARVESTERS (comma-separated: "claude", "antigravity", or "all"/empty for
// every available harness). A single-harness installation sets FLOW_HARVESTERS
// so only its harvester runs; global leaves it unset and runs all of them.
func harvestSources(transcriptsRoot string, getenv func(string) string) []harvest.Source {
	raw := strings.ToLower(strings.TrimSpace(getenv("FLOW_HARVESTERS")))
	wantClaude, wantAgy := false, false
	if raw == "" || raw == "all" {
		wantClaude, wantAgy = true, true
	} else {
		for _, part := range strings.Split(raw, ",") {
			switch strings.TrimSpace(part) {
			case "claude", "claude-code":
				wantClaude = true
			case "antigravity", "agy":
				wantAgy = true
			case "all":
				wantClaude, wantAgy = true, true
			}
		}
	}
	var sources []harvest.Source
	if wantClaude {
		sources = append(sources, harvest.NewClaudeSource(transcriptsRoot))
	}
	if wantAgy {
		if agRoot, err := harvest.DefaultAntigravityRoot(); err == nil && agRoot != "" {
			sources = append(sources, harvest.NewAntigravitySource(agRoot))
		}
	}
	return sources
}

func newTranscriptWatcher(transcriptsRoot string, st *store.Store, attributor *harvest.Attributor, logger *slog.Logger) *harvest.Watcher {
	return harvest.NewWatcher(harvestSources(transcriptsRoot, os.Getenv), st, attributor, st, logger)
}

// storeWindowSource adapts *store.Store to harvest.WindowSource: the one
// piece of glue internal/harvest needs but cannot build itself, since it
// never imports internal/store (its own package doc explains why --
// TestHarvestNeedsNoDatabase exercises the harvester with no database at
// all). This is the only place in the daemon that turns a session id into
// a store.StageRunFilter -- QueryStageRuns' SessionID field -- so a stage
// run's identity never crosses into internal/harvest as anything but the
// harvest.Window shape attribution actually needs. Each window's
// ChangeFinishedAt comes from one FinishedAtByChange lookup per session
// (decision finish-instant-store-lookup).
type storeWindowSource struct{ st windowStore }

// windowStore is the slice of *store.Store storeWindowSource reads.
type windowStore interface {
	QueryStageRuns(ctx context.Context, f store.StageRunFilter) ([]store.StageRun, int, error)
	FinishedAtByChange(ctx context.Context, changeIDs []int64) (map[int64]time.Time, error)
}

func (s storeWindowSource) WindowsForSession(ctx context.Context, sessionID string) ([]harvest.Window, error) {
	runs, _, err := s.st.QueryStageRuns(ctx, store.StageRunFilter{SessionID: sessionID})
	if err != nil {
		return nil, err
	}
	changeIDs := make([]int64, 0, len(runs))
	for _, r := range runs {
		if r.ChangeID != 0 {
			changeIDs = append(changeIDs, r.ChangeID)
		}
	}
	finished, err := s.st.FinishedAtByChange(ctx, changeIDs)
	if err != nil {
		return nil, err
	}
	windows := make([]harvest.Window, 0, len(runs))
	for _, r := range runs {
		w := harvest.Window{
			StageRunID: r.ID,
			Attempt:    r.Attempt,
			SessionID:  sessionID,
			StartedAt:  r.StartedAt,
			EndedAt:    r.EndedAt,
			Abandoned:  r.Outcome != nil && *r.Outcome == "abandoned",
		}
		if at, ok := finished[r.ChangeID]; ok {
			w.ChangeFinishedAt = &at
		}
		windows = append(windows, w)
	}
	return windows, nil
}

// Compile-time check that *store.Store already satisfies harvest.HarvestSink
// with no adapter -- GetHarvestOffset and CommitHarvestBatch are written to
// match harvest.HarvestSink exactly (watcher.go's own doc comment on that
// interface explains why), so this is a guard against that drifting
// silently, not a type this file otherwise needs.
var (
	_ harvest.HarvestSink  = (*store.Store)(nil)
	_ harvest.WindowSource = storeWindowSource{}
	_ harvest.Pricer       = (*store.Store)(nil)
	// Unlike storeWindowSource above, the dispatch-grain window source
	// needs no adapter: store.DispatchWindowsForSession already answers in
	// harvest.DispatchWindow, its own doc comment explaining why the type
	// crosses that way round.
	_ harvest.DispatchWindowSource = (*store.Store)(nil)
	_ harvest.DispatchMetricsSink  = (*store.Store)(nil)
	// harvest.Deps composes Pricer, DispatchMetricsSink and
	// DispatchWindowSource -- the checks above -- into the one required
	// NewWatcher parameter (KAN-173).
	// This guard is what proves *store.Store satisfies it whole, with
	// no adapter, before task 2 makes that the daemon's only option.
	_ harvest.Deps = (*store.Store)(nil)
)

// isDevWorkspaceDB reports whether dsn names the dev workspace's own
// `flow` database, the one store the shared hook-runs and guard-runs files
// under config.StateRoot(os.Getenv) are ingested into. A workspace
// database (flow_<id>) never is.
func isDevWorkspaceDB(dsn string) bool {
	u, err := url.Parse(dsn)
	return err == nil && u.Path == "/flow"
}

// seedsWorkspaceProject reports whether dsn names a workspace database
// (flow_<id>) whose daemon seeds
// its own project row at startup. The dev workspace's flow database never
// does -- its writers bootstrap rows -- nor does a flow_<id>_uitest
// database, whose rows cmd/uitest-seed owns.
func seedsWorkspaceProject(dsn string) bool {
	u, err := url.Parse(dsn)
	return err == nil && strings.HasPrefix(u.Path, "/flow_") && !strings.HasSuffix(u.Path, "_uitest")
}

// originRemote is the daemon working directory's `git remote get-url
// origin`, or "" when git, the checkout or the remote is missing -- the
// self-review view then renders refs as plain text, never fails to start.
func originRemote() string {
	out, err := exec.Command("git", "remote", "get-url", "origin").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// commitBaseFromRemote maps a GitHub origin remote, in its scp-like ssh,
// ssh:// or https form, to its https commit base. Any other remote maps to "".
func commitBaseFromRemote(remote string) string {
	var repo string
	for _, prefix := range []string{"git@github.com:", "ssh://git@github.com/", "https://github.com/"} {
		if rest, ok := strings.CutPrefix(remote, prefix); ok {
			repo = rest
			break
		}
	}
	if repo == "" {
		return ""
	}
	return "https://github.com/" + strings.TrimSuffix(strings.TrimSuffix(repo, "/"), ".git") + "/commit"
}

// buildIdentity names this binary's build from the VCS stamp `go build`
// writes into it, for the self-review bundle's build note (KAN-771); ""
// when the binary carries none.
func buildIdentity() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	return formatBuild(info.Settings)
}

// formatBuild renders vcs.revision, vcs.time and vcs.modified as
// "build <rev12> (<time>)", ", modified" inside the parentheses for a dirty
// tree; "" with no vcs.revision.
func formatBuild(settings []debug.BuildSetting) string {
	var rev, at, modified string
	for _, s := range settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.time":
			at = s.Value
		case "vcs.modified":
			modified = s.Value
		}
	}
	if rev == "" {
		return ""
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	out := "build " + rev + " (" + at
	if modified == "true" {
		out += ", modified"
	}
	return out + ")"
}
