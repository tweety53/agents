package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/tweety53/agents/stats/internal/config"
)

func TestSlotsServesPanelSlots(t *testing.T) {
	cfg := config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}
	srv, err := New(cfg, nil, nil, nil, nil, nil, ServerConfig{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/slots", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	var got struct {
		Slots []string `json:"slots"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	// The retired slots stay served, so the heatmaps still draw the runs that recorded them.
	want := []string{"failure-modes", "mutation", "performance", "primary", "principles", "security", "test-proof", "test-sanity"}
	if !slices.Equal(got.Slots, want) {
		t.Errorf("slots = %v, want %v", got.Slots, want)
	}
}
