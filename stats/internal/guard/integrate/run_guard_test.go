package integrate

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/fallback"
	"github.com/tweety53/agents/stats/internal/guard/core"
	_ "github.com/tweety53/agents/stats/internal/guard/gitops"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
	_ "github.com/tweety53/agents/stats/internal/guard/hook"
	_ "github.com/tweety53/agents/stats/internal/guard/plans"
	_ "github.com/tweety53/agents/stats/internal/guard/visual"
)

// runGuard runs the Registry guard named name in process; the blank imports
// register the other families' guards these tests call.
func runGuard(name string, args []string, env core.Env) guardtest.GuardResult {
	return guardtest.RunFunc(name, core.Registry[name], args, env)
}

// handlerTransport answers every request in process with h.
type handlerTransport struct{ h http.Handler }

func (t handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	t.h.ServeHTTP(w, r)
	return w.Result(), nil
}

// errTransport fails every request, as an unreachable flowd does.
type errTransport struct{}

func (errTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, io.ErrUnexpectedEOF
}

// TestSubGuardReasonsStayOffTheDriversRun: a guard integrate-change calls in
// process answers the driver; its non-zero exit's reason id is never
// recorded on the driver's run, and the driver hands it to env.Nest, which
// records it as its own run.
func TestSubGuardReasonsStayOffTheDriversRun(t *testing.T) {
	const probe = "test-sub-guard-reason-probe"
	core.Registry[probe] = func(_ []string, env core.Env, _, _ io.Writer) int {
		core.Reason(env, "probe-refused")
		return 1
	}
	t.Cleanup(func() { delete(core.Registry, probe) })
	for _, nest := range []bool{false, true} {
		driver := &core.Reasons{}
		var nested []string
		env := core.Env{Reasons: driver}
		if nest {
			env.Nest = func(name string, fn core.Func, args []string, env core.Env, stdout, stderr io.Writer) int {
				nested = append(nested, name)
				return fn(args, core.QuietReasons(env), stdout, stderr)
			}
		}
		c := &ic{env: env, stdout: io.Discard, stderr: io.Discard}
		c.call(probe)
		c.runIn(core.Registry[probe])
		if ids := driver.IDs(); len(ids) != 0 {
			t.Errorf("nest=%v: the driver's run recorded the sub-guard's reasons %v", nest, ids)
		}
		if nest && !slices.Equal(nested, []string{probe}) {
			t.Errorf("nest=%v: call nested %v, want each recorded as its own run", nest, nested)
		}
	}
}

// TestPRURLArgRefusesAnEmptyValue: parse refuses `<worktree>=`, so `none` is
// the only way to answer "no PR".
func TestPRURLArgRefusesAnEmptyValue(t *testing.T) {
	for _, s := range []string{"/w=", "=", "/w"} {
		if icPairArg(s) {
			t.Errorf("icPairArg(%q) = true, want false", s)
		}
	}
	for _, s := range []string{"/w=none", "/w==", "/w=https://forge.invalid/1"} {
		if !icPairArg(s) {
			t.Errorf("icPairArg(%q) = false, want true", s)
		}
		c := &ic{wt: []string{"/w"}, repo: []string{"/r"}, prArgs: []string{s}}
		if v, ok := c.prArg(0); !ok || v == "" {
			t.Errorf("prArg for %q = %q, %v; want a non-empty value", s, v, ok)
		}
	}
}

// TestOlderFile pins flow-guard older-file: it asks the records flowd to
// file the project's older defects for the change, prints the filing on
// success, and prints one skipped line and exits 0 on any failure, so
// landing never stops on Jira; only a caller mistake exits non-zero.
func TestOlderFile(t *testing.T) {
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name        string
		args        []string
		status      int
		answer      string
		unreachable bool
		noGit       bool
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
		{name: "flowd unreachable", args: []string{"kan-1"}, unreachable: true, wantOut: "⚠ Jira: skipped — "},
		{name: "not a git checkout", args: []string{"kan-1"}, noGit: true, wantOut: "⚠ Jira: skipped — fallback: git rev-parse"},
		{name: "usage", args: nil, wantRc: 2, wantOut: "usage: flow-guard older-file <name>", wantReasons: []string{"usage"}},
		{name: "not a change name", args: []string{"../x"}, wantRc: 2, wantOut: "not a change name", wantReasons: []string{"bad-change-name"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got map[string]string
			olderFileTransport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/api/v1/jira/older" {
					t.Errorf("request = %s %s, want POST /api/v1/jira/older", r.Method, r.URL.Path)
				}
				_ = json.NewDecoder(r.Body).Decode(&got)
				w.Header().Set("Flow-Daemon", "flowd/1")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.answer))
			})}
			if tc.unreachable {
				olderFileTransport = errTransport{}
			}
			t.Cleanup(func() { olderFileTransport = nil })
			fx := &guardtest.FakeExec{Answers: map[string]core.Result{}}
			if !tc.noGit {
				fx.Answers["git -C "+repo+" rev-parse --git-common-dir"] = core.Result{Stdout: []byte(".git\n")}
			}
			reasons := &core.Reasons{}
			env := core.Env{Dir: repo, Reasons: reasons, Exec: fx.Run, Getenv: func(k string) string {
				if k == "FLOW_RECORDS_ADDR" {
					return "http://flowd.invalid"
				}
				return ""
			}}
			res := runGuard("older-file", tc.args, env)
			if res.Rc != tc.wantRc || !strings.Contains(res.Out, tc.wantOut) {
				t.Fatalf("rc %d, out %q; want rc %d carrying %q", res.Rc, res.Out, tc.wantRc, tc.wantOut)
			}
			if !slices.Equal(reasons.IDs(), tc.wantReasons) {
				t.Errorf("reasons = %q, want %q", reasons.IDs(), tc.wantReasons)
			}
			if tc.status != 0 && (got["project"] != fallback.CheckoutKey(repo) || got["change"] != "kan-1") {
				t.Errorf("sent %v, want project %s and change kan-1", got, fallback.CheckoutKey(repo))
			}
		})
	}
}
