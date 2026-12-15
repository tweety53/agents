package client_test

import (
	"github.com/tweety53/agents/stats/internal/client"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"syscall"
	"testing"
)

// handlerTransport serves each request by calling handler in the caller's
// process: no listener, no socket. A request whose context ends while the
// handler is still running fails with the context's error, as a real
// transport would.
type handlerTransport struct{ handler http.Handler }

func (h handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	srvReq := req.Clone(req.Context())
	srvReq.RequestURI = req.URL.RequestURI()
	if srvReq.Body == nil {
		srvReq.Body = http.NoBody
	}
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.handler.ServeHTTP(rec, srvReq)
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

// inproc is a server address plus the client that reaches it in process.
type inproc struct {
	URL string
	c   *http.Client
}

func (s *inproc) Client() *http.Client { return s.c }

func newInProc(h http.Handler) *inproc {
	return &inproc{URL: "http://flowd.test:4173", c: &http.Client{Transport: handlerTransport{h}}}
}

// refusedTransport fails its first refuse dials the way a dial to a port
// nothing listens on does (every dial when refuse is negative), then hands
// the request to next. dials counts the attempts.
type refusedTransport struct {
	refuse int
	next   http.RoundTripper
	dials  int
}

func (r *refusedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.dials++
	if r.refuse < 0 || r.dials <= r.refuse {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	}
	return r.next.RoundTrip(req)
}

const deadAddr = "http://127.0.0.1:4999"

// deadClient reaches an address whose every dial is refused.
func deadClient(*testing.T) *client.Client {
	return client.New(deadAddr, &http.Client{Transport: &refusedTransport{refuse: -1}})
}
