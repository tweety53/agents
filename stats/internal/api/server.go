// Package api implements flowd's HTTP surface over internal/store, with one
// Server and one error mapping. internal/store remains the only package that
// builds SQL: this package calls typed repository methods.
package api

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/selfreview"
	"github.com/tweety53/agents/stats/internal/store"
)

// HTTP server timeouts. readHeaderTimeout stops a client trickling its headers,
// readTimeout covers a slow body too. writeTimeout is one budget for handler
// plus write on every route, and on expiry the connection is cut mid-body, so
// the statistics routes get their own http.TimeoutHandler (statsWriteTimeout),
// inside writeTimeout, to answer with a clean error instead.
const (
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 10 * time.Second
	writeTimeout      = 30 * time.Second
	idleTimeout       = 120 * time.Second

	// statsWriteTimeout bounds a single GET /api/v1/stats/{view} request; it
	// leaves headroom under writeTimeout.
	statsWriteTimeout = 20 * time.Second

	// statsTimeoutMessage is the plain-text body http.TimeoutHandler writes,
	// with a 503, when a statistics query does not finish inside
	// statsWriteTimeout.
	statsTimeoutMessage = "flowd: statistics query timed out"
)

// ChangeStore is the store dependency the change endpoints need, defined at
// the consumer.
type ChangeStore interface {
	GetChange(ctx context.Context, projectKey, name string) (store.Change, error)
	PutChange(ctx context.Context, c store.Change) error
	ListChanges(ctx context.Context) ([]store.Change, error)
	// FindChangesByName backs GET /api/v1/changes/find -- the one
	// cross-project lookup. Records are keyed by project and name together
	// so the answer is every
	// matching project's row, never one.
	FindChangesByName(ctx context.Context, name string) ([]store.Change, error)
	// ListChangeHeads backs GET /api/v1/changes/heads: one project's open
	// changes, or every change under a name prefix, names and states only.
	ListChangeHeads(ctx context.Context, projectKey, prefix string) ([]store.ChangeHead, error)
	// projectResolver backs resolveProjectParam, which resolves the heads
	// route's "project" parameter by the same rule every stats view applies.
	projectResolver
}

// var _ ChangeStore = (*store.Store)(nil) verifies at compile time that the
// real store satisfies the interface this package actually depends on.
var _ ChangeStore = (*store.Store)(nil)

// DaemonHeader is set, to DaemonHeaderValue, on every response this daemon
// writes, errors included. internal/client treats a response as a store answer
// only with it: a foreign process on the port can easily answer 409 or 404.
// The value is a fixed protocol marker, not a version: it changes only on a
// deliberate wire-format break.
const (
	DaemonHeader      = "Flow-Daemon"
	DaemonHeaderValue = "flowd/1"
)

// withDaemonHeader wraps next so DaemonHeader is set on every response the
// server writes, before the wrapped handler runs -- a handler that panics
// or returns early still leaves the header set, since http.ResponseWriter
// only sends headers once the first byte of the body (or an explicit
// WriteHeader) is written.
func withDaemonHeader(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(DaemonHeader, DaemonHeaderValue)
		next.ServeHTTP(w, r)
	})
}

// withGzip gzips a GET response under /api/ for a client that accepts it:
// the SPA's polls are repetitive JSON, the live state board's finished read
// ~170 KB of it. Static assets are left alone, so range requests on them
// keep working.
func withGzip(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/api/") || !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Add("Vary", "Accept-Encoding")
		zw := gzip.NewWriter(w)
		defer zw.Close()
		next.ServeHTTP(gzipWriter{ResponseWriter: w, w: zw}, r)
	})
}

// gzipWriter sends a response's body through its gzip writer.
type gzipWriter struct {
	http.ResponseWriter
	w *gzip.Writer
}

func (g gzipWriter) Write(b []byte) (int, error) { return g.w.Write(b) }

// Server is flowd's HTTP server.
type Server struct {
	httpServer *http.Server
	logger     *slog.Logger
}

// ServerConfig holds New's optional parts. The zero value builds the
// API-only mux: no SPA at "/", and every optional route (runs, change
// files, quota snapshots, role costs, role pairs) left unmounted.
type ServerConfig struct {
	// SPA is mounted at "/" as the daemon's user interface (internal/web.Handler
	// in production). internal/api never imports internal/web, so a test of the
	// API surface alone leaves it nil and "/" answers 404.
	SPA            http.Handler
	QuotaSnapshots QuotaSnapshotStore
	Policy         PolicyStore
	RoleCosts      RoleCostsStore
	RoleCostsSince time.Time
	ChangeFiles    ChangeFileStore
	// Runs backs the run page's one route; nil leaves it unmounted.
	Runs RunStore
	// TranscriptsRoot is the Claude Code transcripts root the self-review
	// bundle resolves dispatch transcript paths under.
	TranscriptsRoot string
	// Git runs the self-review bundle's git reads; nil means the real git.
	Git selfreview.Runner
	// CommitBase is the URL a fixed self-review finding's sha is appended to
	// ("https://github.com/<owner>/<repo>/commit"); empty renders plain text.
	CommitBase string
	// Build names the daemon's own build in every self-review bundle; empty
	// renders no build note.
	Build string
	// AgentEnd answers the instant an agent's transcript last wrote, closing a
	// dispatch row whose end names none; nil leaves such ends at the daemon's clock.
	AgentEnd func(agentID string) (time.Time, bool)
	// StatsTimeout bounds a statistics query; zero means statsWriteTimeout.
	StatsTimeout time.Duration
}

// apiPathPrefix is the prefix of every API route, registered on the mux so an
// unmatched request under it is a JSON 404 rather than falling through to the
// SPA at "/" and being answered with index.html. A percent-encoded slash
// escapes this prefix; rejectEncodedSlash closes that.
const apiPathPrefix = "/api/"

// rejectEncodedSlash refuses (400), before routing, a path holding "%2F" or
// "%25". ServeMux matches against EscapedPath(), so "%2F" misses the "/api/"
// routes and reaches the SPA, which internal/client reads as "store
// unreachable"; url.PathEscape of a name holding "/" produces exactly that.
// No path segment this API reads has a use for either.
func rejectEncodedSlash(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		escaped := strings.ToLower(r.URL.EscapedPath())
		if strings.Contains(escaped, "%2f") || strings.Contains(escaped, "%25") {
			writeError(w, http.StatusBadRequest, "path must not contain a percent-encoded slash or percent sign")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// New builds a Server bound to cfg.Addr(), or refuses with a wrapped
// config.ErrNonLoopbackHost when cfg.Host is not loopback, before any listener
// is opened. logger may be nil (slog.Default()). sc's zero value builds the
// API-only mux.
func New(cfg config.Config, cs ChangeStore, ss StageStore, sts StatsStore, rs RecordStore, logger *slog.Logger, sc ServerConfig) (*Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("api: %w", err)
	}
	if logger == nil {
		logger = slog.Default()
	}

	if sc.StatsTimeout == 0 {
		sc.StatsTimeout = statsWriteTimeout
	}

	h := &changeHandler{store: cs, logger: logger}
	sh := &stageHandler{store: ss, logger: logger}
	sth := &statsHandler{store: sts, logger: logger, commitBase: sc.CommitBase, changeFiles: sc.ChangeFiles}
	rh := &recordHandler{store: rs, logger: logger, agentEnd: sc.AgentEnd}
	gitRunner := sc.Git
	if gitRunner == nil {
		gitRunner = selfreview.ExecRunner{}
	}
	srb := &selfreviewHandler{store: rs, git: gitRunner, build: sc.Build, transcripts: sc.TranscriptsRoot, logger: logger}
	ph := &projectsHandler{store: rs, logger: logger}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/changes", h.list)
	mux.HandleFunc("GET /api/v1/changes/find", h.find)
	mux.HandleFunc("GET /api/v1/changes/heads", h.heads)
	mux.HandleFunc("GET /api/v1/changes/{project}/{name}", h.get)
	mux.HandleFunc("PUT /api/v1/changes/{project}/{name}", h.put)
	mux.HandleFunc("POST /api/v1/stages/begin", sh.begin)
	mux.HandleFunc("POST /api/v1/stages/end", sh.end)
	mux.HandleFunc("GET /api/v1/stages/{project}/{change}/{stage}/completed", rh.stageCompleted)
	mux.HandleFunc("GET /api/v1/stage-runs", sth.listStageRuns)
	mux.Handle("GET /api/v1/stats/self-review-findings", http.TimeoutHandler(http.HandlerFunc(sth.selfReviewPage), sc.StatsTimeout, statsTimeoutMessage))
	mux.Handle("GET /api/v1/stats/{view}", http.TimeoutHandler(http.HandlerFunc(sth.view), sc.StatsTimeout, statsTimeoutMessage))
	mux.HandleFunc("GET /api/v1/stages", listStages)
	mux.HandleFunc("GET /api/v1/slots", listSlots)
	mux.HandleFunc("GET /api/v1/guards", listGuards)
	mux.HandleFunc("GET /api/v1/records/{project}/{change}", rh.runRecord)
	mux.HandleFunc("GET /api/v1/self-review/{project}/{change}/bundle", srb.bundle)
	mux.HandleFunc("POST /api/v1/self-review/{project}/{change}/findings", srb.recordFinding)
	mux.HandleFunc("GET /api/v1/self-review/{project}/{change}/findings", srb.listFindings)
	mux.HandleFunc("GET /api/v1/self-review-finding/{project}/{id}", srb.getFinding)
	mux.HandleFunc("PATCH /api/v1/self-review/{project}/findings/{id}/review", srb.reviewFinding)
	mux.HandleFunc("GET /api/v1/projects", ph.projects)
	mux.HandleFunc("POST /api/v1/records/{project}/{change}/dispatches", withChangeProject(cs, logger, rh.recordDispatch))
	mux.HandleFunc("POST /api/v1/records/{project}/{change}/dispatches/end", withChangeProject(cs, logger, rh.endDispatch))
	mux.HandleFunc("POST /api/v1/records/{project}/{change}/findings", withChangeProject(cs, logger, rh.recordFinding))
	mux.HandleFunc("PATCH /api/v1/records/{project}/{change}/findings/{ref}", withChangeProject(cs, logger, rh.setFindingStatus))
	mux.HandleFunc("POST /api/v1/records/{project}/{change}/decisions", withChangeProject(cs, logger, rh.recordDecision))
	mux.HandleFunc("GET /api/v1/records/{project}/{change}/decisions", rh.listDecisions)
	mux.HandleFunc("POST /api/v1/records/{project}/{change}/requests", withChangeProject(cs, logger, rh.recordRequestBegin))
	mux.HandleFunc("POST /api/v1/records/{project}/{change}/requests/end", withChangeProject(cs, logger, rh.recordRequestEnd))
	mux.HandleFunc("GET /api/v1/records/{project}/{change}/requests", rh.listRequests)
	mux.HandleFunc("POST /api/v1/records/{project}/{change}/passes", withChangeProject(cs, logger, rh.recordPass))
	mux.HandleFunc(apiPathPrefix, func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, fmt.Sprintf("no such API route: %s %s", r.Method, r.URL.Path))
	})
	if sc.Runs != nil {
		runh := &runHandler{store: sc.Runs, now: time.Now, log: logger}
		mux.Handle("GET /api/v1/runs/{project}/{change}", http.TimeoutHandler(http.HandlerFunc(runh.get), sc.StatsTimeout, statsTimeoutMessage))
	}
	if sc.ChangeFiles != nil {
		cfh := &changeFileHandler{store: sc.ChangeFiles, logger: logger}
		mux.HandleFunc("PUT /api/v1/changes/{project}/{name}/files/{path...}", cfh.put)
		mux.HandleFunc("GET /api/v1/changes/{project}/{name}/files/{path...}", cfh.get)
	}
	if sc.QuotaSnapshots != nil {
		qh := &quotaSnapshotHandler{store: sc.QuotaSnapshots, logger: logger}
		mux.HandleFunc("GET /api/v1/quota-snapshots", qh.list)
		mux.HandleFunc("GET /api/v1/quota-snapshots/latest", qh.latest)
		mux.HandleFunc("PUT /api/v1/quota-snapshots", qh.put)
	}
	if sc.RoleCosts != nil {
		rch := &roleCostsHandler{store: sc.RoleCosts, since: sc.RoleCostsSince, log: logger}
		mux.Handle("GET /api/v1/stats/role-costs", http.TimeoutHandler(http.HandlerFunc(rch.get), sc.StatsTimeout, statsTimeoutMessage))
	}
	if sc.Policy != nil {
		eh := &policyHandler{store: sc.Policy, logger: logger}
		mux.HandleFunc("GET /api/v1/policy", eh.policy)
		mux.HandleFunc("POST /api/v1/policy/roles", eh.putRoles)
		mux.HandleFunc("GET /api/v1/roles", eh.roles)
	}
	if sc.SPA != nil {
		mux.Handle("/", sc.SPA)
	}

	return &Server{
		httpServer: &http.Server{
			Addr: cfg.Addr(),
			// rejectEncodedSlash sits inside withDaemonHeader: its 400 is still this
			// daemon's answer, and internal/client needs the header to see that.
			Handler:           withDaemonHeader(withGzip(rejectEncodedSlash(mux))),
			ReadHeaderTimeout: readHeaderTimeout,
			ReadTimeout:       readTimeout,
			WriteTimeout:      writeTimeout,
			IdleTimeout:       idleTimeout,
		},
		logger: logger,
	}, nil
}

// Handler returns the server's http.Handler, for tests that want to drive
// it through httptest.NewServer or httptest.NewRequest without going
// through a real listener.
func (s *Server) Handler() http.Handler {
	return s.httpServer.Handler
}

// Serve accepts connections on ln until the server is shut down. It
// returns nil on a clean shutdown (http.ErrServerClosed) and the
// underlying error otherwise -- so a caller selecting on this channel and
// on a shutdown signal can tell "shut down as asked" apart from "died on
// its own".
func (s *Server) Serve(ln net.Listener) error {
	err := s.httpServer.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// ListenAndServe opens a listener on the configured address and serves on
// it. It blocks until the server is shut down.
func (s *Server) ListenAndServe() error {
	ln, err := net.Listen("tcp", s.httpServer.Addr)
	if err != nil {
		return fmt.Errorf("api: listen on %s: %w", s.httpServer.Addr, err)
	}
	return s.Serve(ln)
}

// Shutdown gracefully shuts the server down, waiting for in-flight requests
// until ctx expires. The caller closes the store's connection pool only after
// Shutdown returns.
func (s *Server) Shutdown(ctx context.Context) error {
	return s.httpServer.Shutdown(ctx)
}

// errorResponse is the JSON body every non-2xx response carries. Code is set
// only where a caller must tell the reason for a 400 apart from every other.
type errorResponse struct {
	Error string `json:"error"`
	Code  string `json:"code,omitempty"`
}

// CodeUndocumentedStage is the Code of the 400 for a stage name
// internal/stages.Validate rejected, which internal/client must tell apart
// from every other 400. internal/client keeps its own literal copy
// (undocumentedStageErrorCode): the CLI knows only HTTP, never this package.
const CodeUndocumentedStage = "undocumented_stage"

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, errorResponse{Error: msg})
}

// writeErrorWithCode is writeError plus a machine-readable Code; separate so
// an empty code cannot be passed by accident.
func writeErrorWithCode(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, errorResponse{Error: msg, Code: code})
}

// mapStoreError maps a typed store error to status and message; unmapped is a
// logged 500 with no internal detail. The CLI reads 5xx as store unreachable,
// so a correct refusal is 409. 404: not found. 400: a different request would
// avoid it. 422: the data needed is not there. 503: retryable contention.
func mapStoreError(logger *slog.Logger, action string, err error) (status int, msg string) {
	switch {
	case errors.Is(err, store.ErrChangeNotFound):
		return http.StatusNotFound, err.Error()
	case errors.Is(err, store.ErrMonotonicViolation):
		return http.StatusConflict, err.Error()
	case errors.Is(err, store.ErrRequestEnded):
		return http.StatusConflict, err.Error()
	case errors.Is(err, store.ErrInvalidState):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, store.ErrInvalidMainCheckoutPath):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, store.ErrTokensUnavailable):
		return http.StatusUnprocessableEntity, err.Error()
	case errors.Is(err, store.ErrPricingNotFound):
		return http.StatusUnprocessableEntity, err.Error()
	case errors.Is(err, store.ErrFindingNotFound):
		return http.StatusNotFound, err.Error()
	case errors.Is(err, store.ErrDeferredNotMinor):
		return http.StatusConflict, err.Error()
	case errors.Is(err, store.ErrWithdrawnReasonMissing):
		// A bare `withdrawn` is refused by a reached store: 409, never a 5xx.
		return http.StatusConflict, err.Error()
	case errors.Is(err, store.ErrSelfReviewFindingInvalid):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, store.ErrDispatchNotFound), errors.Is(err, store.ErrSelfReviewFindingNotSuggested), errors.Is(err, store.ErrSelfReviewFindingNotFound):
		return http.StatusNotFound, err.Error()
	case errors.Is(err, store.ErrAgentIDInvalid):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, store.ErrNoOpenStage), errors.Is(err, store.ErrDispatchEndsBeforeStart):
		return http.StatusConflict, err.Error()
	case errors.Is(err, store.ErrTooManyAttemptCollisions):
		return http.StatusServiceUnavailable, err.Error()
	case errors.Is(err, store.ErrTooManyDispatchSeqCollisions):
		return http.StatusServiceUnavailable, err.Error()
	default:
		if logger != nil {
			logger.Error(action, "error", err)
		}
		return http.StatusInternalServerError, "internal error"
	}
}

// The body caps are vars only so a test can lower them (export_test.go);
// nothing else assigns them.
var (
	// maxRequestBodyBytes caps every JSON request body. A large change's
	// self-review bundle runs to about 2 MiB.
	maxRequestBodyBytes int64 = 16 << 20 // 16 MiB

	// maxChangeFileBytes caps one change-file save, which can run past
	// maxRequestBodyBytes. It matches the client's response cap, so a saved file
	// is always readable back.
	maxChangeFileBytes int64 = 128 << 20 // 128 MiB
)
