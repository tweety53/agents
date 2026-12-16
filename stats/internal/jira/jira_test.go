package jira

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func newTestClient(t *testing.T, h http.HandlerFunc) (*Client, *[]time.Duration) {
	t.Helper()
	c := New(Config{Site: "http://jira.test", Email: "ops@example.com", APIToken: "token"}, handlerClient(h))
	var pauses []time.Duration
	c.pause = func(ctx context.Context, d time.Duration) error {
		pauses = append(pauses, d)
		return nil
	}
	return c, &pauses
}

func TestBackoffDelay(t *testing.T) {
	if d := backoffDelay(1, 2*time.Second); d != 2*time.Second {
		t.Errorf("backoffDelay with a Retry-After = %v, want the hint verbatim", d)
	}
	if d := backoffDelay(1, 90*time.Second); d != maxRetryAfter {
		t.Errorf("backoffDelay with an oversized hint = %v, want the %v cap", d, maxRetryAfter)
	}
	for attempt := 1; attempt < maxAttempts; attempt++ {
		d := backoffDelay(attempt, 0)
		base := baseDelay << (attempt - 1)
		if d < time.Duration(float64(base)*0.8) || d > time.Duration(float64(base)*1.2) {
			t.Errorf("backoffDelay(attempt %d) = %v, outside the ±20%% jitter window around %v", attempt, d, base)
		}
	}
}

// handlerClient returns a client that serves every request from h in
// process, with no socket.
func handlerClient(h http.Handler) *http.Client {
	return &http.Client{Transport: handlerTransport{h}}
}

type handlerTransport struct{ h http.Handler }

func (tr handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	srvReq := req.Clone(req.Context())
	srvReq.RequestURI = req.URL.RequestURI()
	if srvReq.Body == nil {
		srvReq.Body = http.NoBody
	}
	rec := httptest.NewRecorder()
	tr.h.ServeHTTP(rec, srvReq)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}
