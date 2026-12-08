package integrate

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/fallback"
	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// TestOlderFile pins flow-guard older-file: it asks the records flowd to
// file the project's older defects for the change, prints the filing on
// success, and prints one skipped line and exits 0 on any failure, so
// landing never stops on Jira; only a caller mistake exits non-zero.
func TestOlderFile(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		args        []string
		status      int
		answer      string
		unreachable bool
		wantRc      int
		wantOut     string
		wantReasons []string
	}{
		{name: "filed", args: []string{"kan-1"}, status: http.StatusOK, answer: `{"filed":3,"keys":["KAN-9","KAN-12"]}`,
			wantOut: "older: filed 3 in KAN-9, KAN-12"},
		{name: "nothing to file", args: []string{"kan-1"}, status: http.StatusOK, answer: `{"filed":0,"keys":[]}`,
			wantOut: "older: none to file"},
		{name: "jira unconfigured", args: []string{"kan-1"}, status: http.StatusServiceUnavailable, answer: `{"error":"jira is not configured on this daemon"}`,
			wantOut: "⚠ Jira: skipped — HTTP 503: jira is not configured on this daemon"},
		{name: "jira failed", args: []string{"kan-1"}, status: http.StatusBadGateway, answer: `{"error":"jira: authentication rejected"}`,
			wantOut: "⚠ Jira: skipped — HTTP 502: jira: authentication rejected"},
		{name: "flowd unreachable", args: []string{"kan-1"}, unreachable: true,
			wantOut: "⚠ Jira: skipped — "},
		{name: "usage", args: nil, wantRc: 2, wantOut: "usage: flow-guard older-file <name>", wantReasons: []string{"usage"}},
		{name: "not a change name", args: []string{"../x"}, wantRc: 2, wantOut: "not a change name", wantReasons: []string{"bad-change-name"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := t.TempDir()
			guardtest.GitC(t, repo, "init", "-q")
			wantProject, _, err := fallback.ProjectKey(repo)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/api/v1/jira/older" {
					t.Errorf("request = %s %s, want POST /api/v1/jira/older", r.Method, r.URL.Path)
				}
				_ = json.NewDecoder(r.Body).Decode(&got)
				w.Header().Set("Flow-Daemon", "flowd/1")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.answer))
			}))
			t.Cleanup(srv.Close)
			addr := srv.URL
			if tc.unreachable {
				addr = "http://127.0.0.1:1"
			}
			reasons := &core.Reasons{}
			env := core.Env{Dir: repo, Reasons: reasons, Getenv: func(k string) string {
				if k == "FLOW_RECORDS_ADDR" {
					return addr
				}
				return os.Getenv(k)
			}}

			res := runGuard("older-file", tc.args, env)
			if res.Rc != tc.wantRc || !strings.Contains(res.Out, tc.wantOut) {
				t.Fatalf("rc %d, out %q; want rc %d carrying %q", res.Rc, res.Out, tc.wantRc, tc.wantOut)
			}
			if !slices.Equal(reasons.IDs(), tc.wantReasons) {
				t.Errorf("reasons = %q, want %q", reasons.IDs(), tc.wantReasons)
			}
			if tc.status != 0 && (got["project"] != wantProject || got["change"] != "kan-1") {
				t.Errorf("sent %v, want project %s and change kan-1", got, wantProject)
			}
		})
	}
}
