// Command flowd is the daemon that owns the flow PostgreSQL pool and serves the state API.
// It binds loopback only, refusing any other FLOWD_HOST, and shuts down gracefully before closing
// the pool. It claims its port before its database, so a start refused because another daemon
// holds the port runs no migration, seeds no pricing and harvests no transcript.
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

// roleCostsSince is when the role-costs figures (Spend by stage's roles table) start, as the operator
// reset it: they ignore every dispatch started earlier. Nothing is deleted; the Reviewers, findings
// and run views read the same rows in full.
var roleCostsSince = time.Date(2026, 11, 20, 15, 15, 0, 0, time.UTC)

// shutdownGrace bounds how long Serve's graceful shutdown waits for
// in-flight requests to finish before giving up and closing the
// connection pool anyway.
const shutdownGrace = 15 * time.Second

// harvestInterval is how often the transcript watcher scans ~/.claude/projects (or
// FLOW_TRANSCRIPTS_DIR) for new bytes: short, so token figures show up soon after a stage runs.
const harvestInterval = 5 * time.Second

// sweepInterval is how often the abandoned-stage sweeper scans for stage runs whose session has
// gone silent.
const sweepInterval = 1 * time.Minute

// sweepSilenceTimeout is how long a stage run may sit open with no end mark before the sweeper
// closes it as "abandoned". It is well above the longest ordinary stage, which can run for hours,
// so only a session that will never send an end mark is caught.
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
	// The listener is held from here, so every early return below must release it. Serve closes it
	// on shutdown, so on that path this Close returns an error, discarded deliberately.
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

	// Seed the pricing rates before the watcher can price anything. SeedPricing upserts, so running it
	// on every startup is a no-op.
	if err := st.SeedPricing(ctx); err != nil {
		return err
	}
	// Rows harvested before their model's rate was seeded keep no cost:
	// no later harvest pass revisits them. A failure only leaves them so.
	if err := st.RepriceUnpriced(ctx); err != nil {
		logger.Warn("flowd did not reprice rows harvested before their rate", "error", err)
	}

	// A workspace daemon's fresh flow_<id> database has no projects row, and every record write keyed
	// on the project refuses until one exists. Seed it from the working directory with the key every
	// flow CLI write derives. A failure is logged, never fatal.
	if seedsWorkspaceProject(cfg.DSN) {
		if key, mainCheckout, err := config.ProjectKey("."); err != nil {
			logger.Warn("flowd did not seed the workspace project row", "error", err)
		} else if err := st.EnsureProject(ctx, key, mainCheckout); err != nil {
			logger.Warn("flowd did not seed the workspace project row", "project_key", key, "error", err)
		}
	}

	// Embed and serve the SPA at "/". go:embed refuses to compile without a real build in
	// internal/web/dist, so cmd/flowd needs `vite build` to have run first; internal/api's tests do
	// not, since ServerConfig.SPA is the only wiring.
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

	// Harvest session transcripts and attribute their usage to open stage windows. st commits a batch's
	// additive metrics and its offset advance in one transaction: a separately committed offset would
	// be unsafe.
	attributor := harvest.NewAttributor(storeWindowSource{st})
	// Every stage run a batch touches is priced after CommitHarvestBatch reports it applied, never
	// inside that commit.
	watcher := newTranscriptWatcher(transcriptsRoot, st, attributor, logger)
	go watcher.Run(watchCtx, harvestInterval)

	// Close stage runs silent past sweepSilenceTimeout as "abandoned". A failed pass is logged and the
	// loop keeps sweeping. A closed run may still receive a late harvest batch for messages inside its
	// now-fixed window; that is deliberate.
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

// harvestSources builds the transcript harvest sources FLOW_HARVESTERS selects (comma-separated:
// "claude", "antigravity", or "all"/empty for every one). A single-harness installation sets it so
// only its harvester runs.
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

// newTranscriptWatcher builds the daemon's harvest.Watcher. It is separate from run so
// TestDaemonWiresTheRealStore can assert on the constructed Watcher's deps.
func newTranscriptWatcher(transcriptsRoot string, st *store.Store, attributor *harvest.Attributor, logger *slog.Logger) *harvest.Watcher {
	return harvest.NewWatcher(harvestSources(transcriptsRoot, os.Getenv), st, attributor, st, logger)
}

// storeWindowSource adapts *store.Store to harvest.WindowSource, since internal/harvest never
// imports internal/store. It is the only place in the daemon that turns a session id into a
// store.StageRunFilter. Each window's ChangeFinishedAt comes from one FinishedAtByChange lookup
// per session.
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

// Compile-time check that *store.Store still satisfies harvest.HarvestSink with no adapter.
var (
	_ harvest.HarvestSink  = (*store.Store)(nil)
	_ harvest.WindowSource = storeWindowSource{}
	_ harvest.Pricer       = (*store.Store)(nil)
	// Unlike storeWindowSource above, the dispatch-grain window source
	// needs no adapter: store.DispatchWindowsForAgent already answers in
	// harvest.DispatchWindow.
	_ harvest.AgentWindowSource   = (*store.Store)(nil)
	_ harvest.DispatchMetricsSink = (*store.Store)(nil)
	// harvest.Deps composes Pricer, DispatchMetricsSink and AgentWindowSource (the checks above) into
	// NewWatcher's one required parameter; *store.Store must satisfy it whole, with no adapter.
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

// buildIdentity names this binary's build from the VCS stamp `go build` writes into it, for the
// self-review bundle's build note; "" when the binary carries none.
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
