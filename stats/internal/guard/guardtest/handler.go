package guardtest

import (
	"net/http"
	"net/http/httptest"
)

// Handler is a core.Env.HTTP that serves every request with h in process:
// no listener, no network.
type Handler struct{ http.Handler }

// RoundTrip serves r with the handler and returns its recorded response.
func (h Handler) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	resp := rec.Result()
	resp.Request = r
	return resp, nil
}
