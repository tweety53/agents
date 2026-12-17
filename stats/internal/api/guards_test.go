package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/guard"
)

func TestGuardsServesGroupsAndInfo(t *testing.T) {
	cfg := config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}
	srv, err := New(cfg, nil, nil, nil, nil, nil, ServerConfig{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/guards", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	var got struct {
		Groups []guard.Group         `json:"groups"`
		Guards map[string]guard.Meta `json:"guards"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !reflect.DeepEqual(got.Groups, guard.Groups) {
		t.Errorf("groups = %v, want %v", got.Groups, guard.Groups)
	}
	if !reflect.DeepEqual(got.Guards, guard.Info) {
		t.Errorf("guards = %v, want %v", got.Guards, guard.Info)
	}
}
