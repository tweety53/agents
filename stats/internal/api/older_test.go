package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/tweety53/agents/stats/internal/api"
	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/store"
)

// RecordOlder mirrors store.Store.RecordOlder: an identical text for the
// change returns the stored row; an unknown change is ErrChangeNotFound.
func (f *fakeStore) RecordOlder(_ context.Context, projectKey, change string, in records.Older) (records.Older, error) {
	f.recordCalls++
	if _, ok := f.changes[changeKey(projectKey, change)]; !ok {
		return records.Older{}, fmt.Errorf("%w: %s/%s", store.ErrChangeNotFound, projectKey, change)
	}
	for _, o := range f.older {
		if o.projectKey == projectKey && o.row.Change == change && o.row.Text == in.Text {
			return o.row, nil
		}
	}
	row := records.Older{ID: int64(len(f.older) + 1), Change: change, Text: in.Text}
	f.older = append(f.older, olderRecord{row: row, projectKey: projectKey})
	return row, nil
}

// ListOlder mirrors store.Store.ListOlder over the fake's rows.
func (f *fakeStore) ListOlder(_ context.Context, projectKey string, unfiledOnly bool) ([]records.Older, error) {
	var out []records.Older
	for _, o := range f.older {
		if o.projectKey == projectKey && (!unfiledOnly || o.row.FiledIn == "") {
			out = append(out, o.row)
		}
	}
	return out, nil
}

// MarkOlderFiled mirrors store.Store.MarkOlderFiled: unfiled rows only.
func (f *fakeStore) MarkOlderFiled(_ context.Context, ids []int64, keys []string) error {
	for i, id := range ids {
		for j := range f.older {
			if f.older[j].row.ID == id && f.older[j].row.FiledIn == "" {
				f.older[j].row.FiledIn = keys[i]
			}
		}
	}
	return nil
}

// olderRecord is fakeStore's older_issues row with its project.
type olderRecord struct {
	row        records.Older
	projectKey string
}

const olderProject = "proj-older"

func strptr(s string) *string { return &s }

// olderServer is a daemon over fs whose Jira block points at atlassian; a
// nil atlassian leaves Jira unconfigured.
func olderServer(t *testing.T, fs *fakeStore, atlassian http.HandlerFunc) *httptest.Server {
	t.Helper()
	cfg := config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}
	if atlassian != nil {
		upstream := httptest.NewServer(atlassian)
		t.Cleanup(upstream.Close)
		cfg.Jira = config.JiraConfig{Site: upstream.URL, Email: "ops@example.com", APIToken: "token"}
	}
	srv, err := api.New(cfg, fs, fs, fs, fs, nil)
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func post(t *testing.T, url, body string) (int, string) {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func TestRecordOlderRoute(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	fs.changes[changeKey(olderProject, "kan-1")] = store.Change{ProjectKey: olderProject, Name: "kan-1"}
	ts := olderServer(t, fs, nil)
	url := ts.URL + "/api/v1/records/" + olderProject + "/kan-1/older"

	cases := []struct {
		name, url, body string
		want            int
	}{
		{"recorded", url, `{"text":"a — x.go:1"}`, http.StatusCreated},
		{"empty text", url, `{"text":""}`, http.StatusBadRequest},
		{"unknown field", url, `{"text":"a","x":1}`, http.StatusBadRequest},
		{"unknown change", ts.URL + "/api/v1/records/" + olderProject + "/no-such/older", `{"text":"a"}`, http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if status, body := post(t, tc.url, tc.body); status != tc.want {
				t.Fatalf("status = %d, body %s, want %d", status, body, tc.want)
			}
		})
	}

	status, body := doGet(t, ts, "/api/v1/older/"+olderProject)
	if status != http.StatusOK {
		t.Fatalf("list status = %d, body %s", status, body)
	}
	var rows []records.Older
	if err := json.Unmarshal([]byte(body), &rows); err != nil || len(rows) != 1 || rows[0].Text != "a — x.go:1" || rows[0].Change != "kan-1" {
		t.Fatalf("list = %s (%v), want the one recorded row", body, err)
	}
	if status, body := doGet(t, ts, "/api/v1/older/proj-empty"); status != http.StatusOK || strings.TrimSpace(body) != "[]" {
		t.Fatalf("empty list = %d %s, want 200 []", status, body)
	}
}

// olderSite is a minimal Atlassian stand-in: no bucket exists, a create
// answers KAN-50, and every call is counted.
type olderSite struct {
	mu      sync.Mutex
	calls   int
	created []string
	status  int // non-zero answers every call with it
}

func (s *olderSite) handler(w http.ResponseWriter, req *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.status != 0 {
		w.WriteHeader(s.status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case req.URL.Path == "/rest/api/3/search/jql":
		fmt.Fprint(w, `{"issues":[]}`)
	case req.Method == http.MethodPost && req.URL.Path == "/rest/api/3/issue":
		raw, _ := io.ReadAll(req.Body)
		s.created = append(s.created, string(raw))
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"key":"KAN-50"}`)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func seedOlder(fs *fakeStore, jiraIssue *string) {
	for _, name := range []string{"kan-1", "kan-2"} {
		fs.changes[changeKey(olderProject, name)] = store.Change{ProjectKey: olderProject, Name: name, JiraIssue: jiraIssue}
	}
	_, _ = fs.RecordOlder(context.Background(), olderProject, "kan-1", records.Older{Text: "a — x.go:1"})
	_, _ = fs.RecordOlder(context.Background(), olderProject, "kan-2", records.Older{Text: "b — y.go:2"})
}

func TestFileOlderRoute(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		seed       bool
		jiraIssue  *string
		configured bool
		siteStatus int
		body       string
		want       int
		wantBody   string
		wantFiled  []string // FiledIn of each seeded row after the call
		wantCalls  bool
	}{
		{name: "files every unfiled row of the project", seed: true, jiraIssue: strptr("KAN-7"), configured: true,
			want: http.StatusOK, wantBody: `"keys":["KAN-50"]`, wantFiled: []string{"KAN-50", "KAN-50"}, wantCalls: true},
		{name: "nothing unfiled answers zero without Jira", configured: false,
			want: http.StatusOK, wantBody: `"filed":0`},
		{name: "unconfigured with rows", seed: true, jiraIssue: strptr("KAN-7"),
			want: http.StatusServiceUnavailable, wantBody: "FLOWD_JIRA_SITE", wantFiled: []string{"", ""}},
		{name: "no Jira issue on the change", seed: true, configured: true,
			want: http.StatusUnprocessableEntity, wantBody: "no Jira issue", wantFiled: []string{"", ""}},
		{name: "Jira refuses the credentials", seed: true, jiraIssue: strptr("KAN-7"), configured: true, siteStatus: http.StatusUnauthorized,
			want: http.StatusBadGateway, wantBody: "authentication rejected", wantFiled: []string{"", ""}, wantCalls: true},
		{name: "missing change", body: `{"project":"proj-older"}`, configured: true,
			want: http.StatusBadRequest, wantBody: "change is required"},
		{name: "unknown change", seed: true, body: `{"project":"proj-older","change":"no-such"}`, configured: true,
			want: http.StatusNotFound, wantFiled: []string{"", ""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fs := newFakeStore()
			if tc.seed {
				seedOlder(fs, tc.jiraIssue)
			}
			site := &olderSite{status: tc.siteStatus}
			var atlassian http.HandlerFunc
			if tc.configured {
				atlassian = site.handler
			}
			ts := olderServer(t, fs, atlassian)
			body := tc.body
			if body == "" {
				body = `{"project":"proj-older","change":"kan-2"}`
			}

			status, got := post(t, ts.URL+"/api/v1/jira/older", body)
			if status != tc.want || !strings.Contains(got, tc.wantBody) {
				t.Fatalf("status = %d, body %s, want %d carrying %q", status, got, tc.want, tc.wantBody)
			}
			var filed []string
			for _, o := range fs.older {
				filed = append(filed, o.row.FiledIn)
			}
			if !slices.Equal(filed, tc.wantFiled) {
				t.Errorf("FiledIn = %q, want %q", filed, tc.wantFiled)
			}
			if (site.calls > 0) != tc.wantCalls {
				t.Errorf("Jira calls = %d, want any: %v", site.calls, tc.wantCalls)
			}
		})
	}
}

// A rerun after a filing files nothing and never calls Jira again.
func TestFileOlderRouteIsIdempotent(t *testing.T) {
	t.Parallel()
	fs := newFakeStore()
	seedOlder(fs, strptr("KAN-7"))
	site := &olderSite{}
	ts := olderServer(t, fs, site.handler)

	if status, body := post(t, ts.URL+"/api/v1/jira/older", `{"project":"proj-older","change":"kan-2"}`); status != http.StatusOK || !strings.Contains(body, `"filed":2`) {
		t.Fatalf("first filing = %d %s, want 200 filed 2", status, body)
	}
	if len(site.created) != 1 || !strings.Contains(site.created[0], "- a — x.go:1 (kan-1)") || !strings.Contains(site.created[0], "- b — y.go:2 (kan-2)") {
		t.Fatalf("created %q, want one bucket carrying both lines", site.created)
	}
	calls := site.calls
	if status, body := post(t, ts.URL+"/api/v1/jira/older", `{"project":"proj-older","change":"kan-2"}`); status != http.StatusOK || !strings.Contains(body, `"filed":0`) {
		t.Fatalf("rerun = %d %s, want 200 filed 0", status, body)
	}
	if site.calls != calls {
		t.Errorf("rerun called Jira %d more times, want none", site.calls-calls)
	}
}
