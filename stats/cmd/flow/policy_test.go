package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runPolicyArgs(env testEnv, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), append([]string{"policy"}, args...), env.get, strings.NewReader(""), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// TestPolicyGetCachesAndFallsBack: get prints the daemon's pairs and caches
// them; with the daemon gone it prints the cache and warns; with neither it
// exits 1 naming both.
// smoke: core — flow policy get, cached and falling back
func TestPolicyGetCachesAndFallsBack(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	state := t.TempDir()
	env["FLOW_STATE_DIR"] = state
	const policy = `{"planner":{"base":["opus/flow-planner@low"],"optin":["fable/flow-planner@xhigh"],"marked":[]}}`
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/policy" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusTeapot)
			return
		}
		_, _ = w.Write([]byte(policy))
	}))
	code, out, errOut := runPolicyArgs(env, "get", "-addr", srv.URL, "-timeout", "2s")
	if code != 0 || out != policy+"\n" || errOut != "" {
		t.Fatalf("get = %d %q %q, want the daemon's pairs", code, out, errOut)
	}
	cache := filepath.Join(state, "policy-cache.json")
	if b, err := os.ReadFile(cache); err != nil || string(b) != policy {
		t.Fatalf("cache = %q, %v; want the daemon's pairs", b, err)
	}
	srv.Close()

	code, out, errOut = runPolicyArgs(env, "get", "-addr", srv.URL, "-timeout", "2s")
	if code != 0 || out != policy+"\n" || !strings.Contains(errOut, "answering from the cache at "+cache) {
		t.Fatalf("get with flowd down = %d %q %q, want the cache and one warning", code, out, errOut)
	}

	if err := os.Remove(cache); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runPolicyArgs(env, "get", "-addr", srv.URL, "-timeout", "2s")
	if code != 1 || out != "" || !strings.Contains(errOut, "flowd unreachable") || !strings.Contains(errOut, "no usable cache at "+cache) {
		t.Fatalf("get with neither = %d %q %q, want 1 naming flowd and the cache", code, out, errOut)
	}
}

// TestPolicyUsageErrors: anything but a bare get exits 2.
func TestPolicyUsageErrors(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	for _, args := range [][]string{{}, {"bogus"}, {"grant", "-change", "kan-1"}, {"grants"}, {"get", "-change", "x"}, {"get", "extra"}} {
		if code, _, _ := runPolicyArgs(env, args...); code != 2 {
			t.Errorf("%q = %d, want 2", args, code)
		}
	}
}
