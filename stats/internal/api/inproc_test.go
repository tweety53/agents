package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

// inprocServer stands in for a listening test server: handlers are served in
// process through http.DefaultTransport, with no socket. URL is a unique
// host the transport routes to the handler.
type inprocServer struct {
	URL  string
	host string
}

var (
	inprocHandlers sync.Map // host -> http.Handler
	inprocSeq      atomic.Int64
)

func init() {
	http.DefaultTransport = &inprocTransport{next: http.DefaultTransport}
}

// newInprocServer registers h under a fresh host and drops it at test end.
func newInprocServer(t testing.TB, h http.Handler) *inprocServer {
	t.Helper()
	host := fmt.Sprintf("inproc-%d.test", inprocSeq.Add(1))
	inprocHandlers.Store(host, h)
	s := &inprocServer{URL: "http://" + host, host: host}
	t.Cleanup(s.Close)
	return s
}

// Close unregisters the server's handler.
func (s *inprocServer) Close() { inprocHandlers.Delete(s.host) }

// inprocTransport answers requests for registered hosts by calling their
// handler and passes every other request to next.
type inprocTransport struct{ next http.RoundTripper }

func (tr *inprocTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	v, ok := inprocHandlers.Load(req.URL.Host)
	if !ok {
		return tr.next.RoundTrip(req)
	}
	srvReq := req.Clone(req.Context())
	srvReq.RequestURI = req.URL.RequestURI()
	srvReq.RemoteAddr = "127.0.0.1:1"
	if srvReq.Body == nil {
		srvReq.Body = http.NoBody
	}
	rec := httptest.NewRecorder()
	v.(http.Handler).ServeHTTP(rec, srvReq)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}
