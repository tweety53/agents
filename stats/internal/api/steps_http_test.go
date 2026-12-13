package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/api"
	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/store"
)

func TestStepsEndpoint_HTTP(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey("agents", "kan-1")] = store.Change{
		ProjectKey: "agents",
		Name:       "kan-1",
		State:      store.StateFinished,
		UpdatedAt:  time.Now().UTC(),
		UpdatedBy:  "/flow",
	}

	srv, err := api.New(config.Config{Host: "127.0.0.1", Port: 4173}, fs, fs, fs, fs, nil)
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/changes/agents/kan-1/steps", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get(api.DaemonHeader) != api.DaemonHeaderValue {
		t.Fatalf("missing daemon header")
	}
	var got api.StepsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Name != "kan-1" || len(got.Steps) == 0 {
		t.Fatalf("unexpected response: %+v", got)
	}
	for _, s := range got.Steps {
		if s.Status != "done" {
			t.Errorf("finished change step %s status = %s, want done", s.ID, s.Status)
		}
	}

	req404 := httptest.NewRequest(http.MethodGet, "/api/v1/changes/agents/missing/steps", nil)
	rec404 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec404, req404)
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("missing change status = %d, want 404", rec404.Code)
	}
}
