package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/api"
	"github.com/tweety53/agents/stats/internal/client"
)

func TestRunSteps_TextAndJSON(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(api.DaemonHeader, api.DaemonHeaderValue)
		if strings.HasSuffix(r.URL.Path, "/kan-1/steps") {
			_ = json.NewEncoder(w).Encode(client.StepsResponse{
				ProjectKey: "agents",
				Name:       "kan-1",
				State:      "STARTED",
				Steps: []client.Step{
					{ID: "plan", Title: "Plan & plan-check", Status: "done", Detail: "3 tasks"},
					{ID: "implement", Title: "Implement tasks (1/3)", Status: "in_progress"},
				},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	dir := t.TempDir()
	if out, err := exec.Command("git", "init", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	getenv := func(string) string { return "" }

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"steps", "-addr", srv.URL, "-C", dir, "kan-1"}, getenv, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("text exit = %d, stderr = %s", code, stderr.String())
	}
	wantText := "[done] Plan & plan-check (3 tasks)\n[in_progress] Implement tasks (1/3)\n"
	if stdout.String() != wantText {
		t.Fatalf("stdout = %q, want %q", stdout.String(), wantText)
	}

	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), []string{"steps", "-addr", srv.URL, "-C", dir, "-json", "kan-1"}, getenv, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("json exit = %d, stderr = %s", code, stderr.String())
	}
	var got client.StepsResponse
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("decode json: %v", err)
	}
	if len(got.Steps) != 2 || got.Steps[1].Status != "in_progress" {
		t.Fatalf("unexpected steps json: %+v", got)
	}
}
