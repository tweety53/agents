package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/tweety53/agents/stats/internal/fallback"
	"github.com/tweety53/agents/stats/internal/guard/core"
)

// handlerTransport serves requests with h in process: no listener, no port.
// A cmdDeps whose HTTP client uses it answers every flowd call from h.
type handlerTransport struct{ h http.Handler }

func (t handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body == nil {
		// A server request always carries a body; handlers may read it.
		req = req.Clone(req.Context())
		req.Body = http.NoBody
	}
	// The handler runs beside the caller so the request's deadline cuts it
	// off the way a slow daemon is cut off over a socket.
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		t.h.ServeHTTP(rec, req)
	}()
	select {
	case <-done:
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

// handlerDeps is deps whose flowd calls are served by h and whose git is
// fakeGit.
func handlerDeps(h http.Handler) cmdDeps {
	return cmdDeps{HTTP: &http.Client{Transport: handlerTransport{h}}, Exec: fakeGit}
}

// inProc is a fake flowd served in process: URL names a unique host that
// routedDeps resolves to the handler, so no listener or port is opened.
type inProc struct{ URL string }

var inProcHandlers sync.Map // host -> http.Handler

var inProcSeq atomic.Int64

func newInProc(h http.Handler) *inProc {
	host := fmt.Sprintf("flowd-%d.invalid", inProcSeq.Add(1))
	inProcHandlers.Store(host, h)
	return &inProc{URL: "http://" + host}
}

// Close takes the daemon down: later calls to its URL are refused.
func (p *inProc) Close() { inProcHandlers.Delete(strings.TrimPrefix(p.URL, "http://")) }

// routedDeps is real-default deps whose flowd calls reach the handler their
// host was registered with by newInProc; any other host is refused the way
// a dead port is (ECONNREFUSED), so the refused-connection wording holds.
func routedDeps() cmdDeps {
	return cmdDeps{HTTP: &http.Client{Transport: routeTransport{}}, Exec: fakeGit}
}

type routeTransport struct{}

func (routeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	h, ok := inProcHandlers.Load(req.URL.Host)
	if !ok {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	}
	return handlerTransport{h.(http.Handler)}.RoundTrip(req)
}

func TestHandlerTransportServesFlowdInProcess(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env["FLOW_STATE_DIR"] = t.TempDir()
	const policy = `{"planner":{"base":["opus/flow-planner@low"],"optin":[],"marked":[]}}`
	deps := handlerDeps(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/policy" {
			t.Errorf("unexpected request path %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(policy))
	}))
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), deps, []string{"policy", "get", "-addr", "http://flowd.invalid", "-timeout", "2s"}, env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 0 || stdout.String() != policy+"\n" || stderr.String() != "" {
		t.Errorf("policy get = %d %q %q, want the handler's pairs", code, stdout.String(), stderr.String())
	}
}

// TestCmdDepsRunsGitThroughExec pins the git seam: gitRoot and
// projectKey ask deps.Exec, and a command reading the worktree (change
// save) is refused outside one when Exec answers "not a repository".
func TestCmdDepsRunsGitThroughExec(t *testing.T) {
	t.Parallel()
	var calls []core.Call
	deps := cmdDeps{Exec: func(c core.Call) core.Result {
		calls = append(calls, c)
		switch strings.Join(c.Args, " ") {
		case "-C /anywhere rev-parse --show-toplevel":
			return core.Result{Stdout: []byte("/stub/wt\n")}
		case "-C /anywhere rev-parse --git-common-dir", "-C /elsewhere rev-parse --git-common-dir":
			return core.Result{Stdout: []byte("/stub/main/.git\n")}
		}
		return core.Result{Code: 128}
	}}
	if got, err := deps.gitRoot("/anywhere"); err != nil || got != "/stub/wt" {
		t.Errorf("gitRoot = %q, %v, want /stub/wt", got, err)
	}
	if key, main, err := deps.projectKey("/anywhere"); err != nil || main != "/stub/main" || key != fallback.CheckoutKey("/stub/main") {
		t.Errorf("projectKey = %q, %q, %v, want /stub/main's key", key, main, err)
	}
	if _, err := deps.git("/elsewhere", "status"); err == nil || err.Error() != "exit status 128" {
		t.Errorf("git exit 128: err = %v, want exit status 128", err)
	}
	for _, c := range calls {
		if filepath.Base(c.Name) != "git" {
			t.Errorf("ran %q, want git", c.Name)
		}
	}

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), deps, []string{"change", "save", "-C", "/elsewhere", "-addr", "http://flowd.invalid", "kan-1"}, func(string) string { return "" }, strings.NewReader(""), &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "not inside a git worktree") {
		t.Errorf("code=%d stderr=%q, want 1 + not inside a git worktree", code, stderr.String())
	}
}
