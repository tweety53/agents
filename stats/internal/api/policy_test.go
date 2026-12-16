package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/api"
	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/store"
)

// fakePolicy is an in-memory api.PolicyStore: it validates like the real
// store and answers with whatever the test configured.
type fakePolicy struct {
	pairs map[string]store.RolePolicy
}

func (f *fakePolicy) RolePairs(_ context.Context) (map[string]store.RolePolicy, error) {
	if f.pairs == nil {
		f.pairs = map[string]store.RolePolicy{}
	}
	return f.pairs, nil
}

func (f *fakePolicy) ReplaceRolePairs(_ context.Context, role string, base, optin []string) error {
	for _, p := range append(append([]string{}, base...), optin...) {
		if !store.ValidPair(p) {
			return fmt.Errorf("%w: %q", store.ErrInvalidPair, p)
		}
	}
	if f.pairs == nil {
		f.pairs = map[string]store.RolePolicy{}
	}
	f.pairs[role] = store.RolePolicy{Base: base, Optin: optin}
	return nil
}

func newPolicyTestServer(t *testing.T, fe *fakePolicy) *inprocServer {
	t.Helper()
	cfg := config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}
	fs := newFakeStore()
	srv, err := api.New(cfg, fs, fs, fs, fs, nil, api.ServerConfig{Policy: fe})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	ts := newInprocServer(t, srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func doJSON(t *testing.T, method, url, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build %s %s: %v", method, url, err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// TestRolesRoute reads GET /api/v1/roles: a leading main entry, then one
// entry per row of the real roles table in table order, its pairs from the
// store and its group -- a slim pipeline stage -- and Does line from the table.
func TestRolesRoute(t *testing.T) {
	t.Parallel()
	type entry struct {
		Role  string   `json:"role"`
		Base  []string `json:"base"`
		Optin []string `json:"optin"`
		Group string   `json:"group"`
		Does  string   `json:"does"`
	}
	fe := &fakePolicy{pairs: map[string]store.RolePolicy{
		"explorer": {Base: []string{"opus/Explore@low"}, Optin: []string{"opus/Explore@high"}},
	}}
	ts := newPolicyTestServer(t, fe)

	status, body := doJSON(t, http.MethodGet, ts.URL+"/api/v1/roles", "")
	var got []entry
	if status != http.StatusOK || json.Unmarshal([]byte(body), &got) != nil {
		t.Fatalf("GET roles = %d %s, want 200 with a JSON list", status, body)
	}
	if len(got) < 6 {
		t.Fatalf("GET roles = %s, want main plus the table's rows", body)
	}
	if got[0].Role != "main" || got[0].Group != "Session" {
		t.Errorf("entry 0 = %+v, want main in Session", got[0])
	}
	want := entry{Role: "explorer", Base: []string{"opus/Explore@low"}, Optin: []string{"opus/Explore@high"},
		Group: "Planning", Does: "Reads the codebase to answer a planner's question."}
	if !reflect.DeepEqual(got[1], want) {
		t.Errorf("entry 1 = %+v, want %+v", got[1], want)
	}
	if got[2].Role != "designer" || got[2].Base == nil {
		t.Errorf("entry 2 = %+v, want designer with an empty base list", got[2])
	}
	// Each role sits under the slim stage it runs in.
	groups := map[string]bool{}
	for _, e := range got {
		groups[e.Group] = true
		for role, group := range map[string]string{"decider": "Planning", "implementer": "Implementation", "fixer": "Implementation", "visual-verifier": "Verification"} {
			if e.Role == role && e.Group != group {
				t.Errorf("%s in %q, want %q", role, e.Group, group)
			}
		}
	}
	if groups["Visual verification"] || !groups["Verification"] {
		t.Errorf("groups = %v, want the slim stages", groups)
	}
	seen := map[string]bool{}
	for i, e := range got {
		if e.Group == "" || seen[e.Role] {
			t.Errorf("entry %d = %+v, want a group and one entry per role", i, e)
		}
		seen[e.Role] = true
	}
}

func TestPolicyPostRoles(t *testing.T) {
	t.Parallel()
	fe := &fakePolicy{}
	ts := newPolicyTestServer(t, fe)
	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/policy/roles", `{"roles":{"implementer":{"base":["opus/flow-low","opus/flow-high"],"optin":[]},"explorer":{"base":["opus/Explore@low"],"optin":[]}}}`)
	if status != http.StatusOK || !strings.Contains(body, `"explorer":{"base":["opus/Explore@low"]`) || !strings.Contains(body, `"implementer":{"base":["opus/flow-low","opus/flow-high"]`) {
		t.Fatalf("POST roles = %d %s", status, body)
	}
	if len(fe.pairs["implementer"].Base) != 2 || len(fe.pairs["explorer"].Base) != 1 {
		t.Fatalf("pairs = %+v", fe.pairs)
	}
	fe2 := &fakePolicy{}
	ts2 := newPolicyTestServer(t, fe2)
	for _, bad := range []string{`{"roles":{}}`, `{"roles":{"main":{"base":["opus/x"]}}}`, `{"roles":{"explorer":{"base":[]}}}`, `{"roles":{"explorer":{"base":["opus"]}}}`} {
		if status, body := doJSON(t, http.MethodPost, ts2.URL+"/api/v1/policy/roles", bad); status != http.StatusBadRequest {
			t.Fatalf("POST %s = %d %s, want 400", bad, status, body)
		}
	}
	if len(fe2.pairs) != 0 {
		t.Fatalf("a refused edit wrote %+v", fe2.pairs)
	}
	if status, body := doJSON(t, http.MethodGet, ts.URL+"/api/v1/experiments", ""); status != http.StatusNotFound {
		t.Fatalf("GET experiments = %d %s, want 404: the route is gone", status, body)
	}
}
