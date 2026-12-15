package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/api"
	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/store"
)

// fakeChangeFiles is an in-memory api.ChangeFileStore: a change must be
// known to the fakeStore before a file is saved to it, as the real store
// requires, and a path never saved is ErrChangeFileNotFound.
type fakeChangeFiles struct {
	changes *fakeStore
	files   map[string]string
}

func (f *fakeChangeFiles) known(project, change string) error {
	if _, ok := f.changes.changes[changeKey(project, change)]; !ok {
		return fmt.Errorf("%w: %s/%s", store.ErrChangeNotFound, project, change)
	}
	return nil
}

func (f *fakeChangeFiles) SaveChangeFile(_ context.Context, project, change, path, body string) error {
	if err := f.known(project, change); err != nil {
		return err
	}
	f.files[changeKey(project, change)+"/"+path] = body
	return nil
}

func (f *fakeChangeFiles) GetChangeFile(_ context.Context, project, change, path string) (string, error) {
	if err := f.known(project, change); err != nil {
		return "", err
	}
	body, ok := f.files[changeKey(project, change)+"/"+path]
	if !ok {
		return "", fmt.Errorf("%w: %s/%s %s", store.ErrChangeFileNotFound, project, change, path)
	}
	return body, nil
}

func (f *fakeChangeFiles) HasChangeFiles(_ context.Context, project, change string) (bool, error) {
	if err := f.known(project, change); err != nil {
		return false, err
	}
	prefix := changeKey(project, change) + "/"
	for k := range f.files {
		if strings.HasPrefix(k, prefix) {
			return true, nil
		}
	}
	return false, nil
}

// newChangeFilesServer wires the change-file routes against a fake holding
// the one change project/name.
func newChangeFilesServer(t *testing.T, project, name string) *inprocServer {
	t.Helper()
	fs := newFakeStore()
	fs.changes[changeKey(project, name)] = store.Change{ProjectKey: project, Name: name, State: store.StateInProgress}
	cf := &fakeChangeFiles{changes: fs, files: map[string]string{}}
	cfg := config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}
	srv, err := api.New(cfg, fs, fs, fs, fs, nil, api.WithChangeFiles(cf))
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	ts := newInprocServer(t, srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func doRequest(t *testing.T, method, url string, body []byte) (int, string, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build %s %s: %v", method, url, err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Content-Type"), out
}

// TestChangeFilePutThenGetServesBody pins the round trip: the saved
// listing is false before a PUT, the PUT answers 204, the GET serves the
// body byte for byte as text/markdown, and the listing turns true.
func TestChangeFilePutThenGetServesBody(t *testing.T) {
	t.Parallel()
	projectKey := "proj"
	ts := newChangeFilesServer(t, projectKey, "kan-1073")
	base := ts.URL + "/api/v1/changes/" + projectKey + "/kan-1073/files"

	saved := func() bool {
		t.Helper()
		status, _, body := doRequest(t, http.MethodGet, base, nil)
		if status != http.StatusOK {
			t.Fatalf("GET listing status %d, body %s", status, body)
		}
		var out struct{ Saved bool }
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("decode listing %s: %v", body, err)
		}
		return out.Saved
	}
	if saved() {
		t.Fatal("saved = true before any PUT")
	}

	want := "# plan\n\n- [ ] 1. a task\n"
	raw, _ := json.Marshal(map[string]string{"body": want})
	if status, _, body := doRequest(t, http.MethodPut, base+"/tasks.md", raw); status != http.StatusNoContent {
		t.Fatalf("PUT status %d, body %s", status, body)
	}
	status, ctype, body := doRequest(t, http.MethodGet, base+"/tasks.md", nil)
	if status != http.StatusOK {
		t.Fatalf("GET status %d, body %s", status, body)
	}
	if string(body) != want {
		t.Errorf("GET body = %q, want %q", body, want)
	}
	if ctype != "text/markdown; charset=utf-8" {
		t.Errorf("Content-Type = %q", ctype)
	}
	if !saved() {
		t.Error("saved = false after a PUT")
	}
}

// TestChangeFilePutAcceptsABodyOverTwoMiB pins the request-body cap above
// the largest change file observed: a self-review bundle past 2 MiB saves.
func TestChangeFilePutAcceptsABodyOverTwoMiB(t *testing.T) {
	t.Parallel()
	projectKey := "proj"
	ts := newChangeFilesServer(t, projectKey, "kan-1087")
	url := ts.URL + "/api/v1/changes/" + projectKey + "/kan-1087/files/self-review-context.md"

	raw, _ := json.Marshal(map[string]string{"body": strings.Repeat("x", 3<<20)})
	if status, _, body := doRequest(t, http.MethodPut, url, raw); status != http.StatusNoContent {
		t.Fatalf("PUT status %d, body %.200s", status, body)
	}
	status, _, body := doRequest(t, http.MethodGet, url, nil)
	if status != http.StatusOK {
		t.Fatalf("GET status %d, body %.200s", status, body)
	}
	if len(body) != 3<<20 {
		t.Errorf("GET body length = %d, want %d", len(body), 3<<20)
	}
}

// TestBodyCapsGenericRoutesRefuseAndChangeFilePutOutranksThem pins the two
// caps and their order: a generic route refuses a body over the generic cap
// (the change PUT and decodeJSONBody callers), while the change-file PUT
// takes one over the generic cap (kan-1160: a saved report of a large change
// was refused) and refuses one over its own, higher cap. Caps are lowered so
// the payloads are kilobytes.
func TestBodyCapsGenericRoutesRefuseAndChangeFilePutOutranksThem(t *testing.T) {
	api.LowerBodyCaps(t, 1<<10, 64<<10)
	fs := newFakeStore()
	fs.changes[changeKey("proj", "kan-1160")] = store.Change{ProjectKey: "proj", Name: "kan-1160", State: store.StateInProgress}
	cf := &fakeChangeFiles{changes: fs, files: map[string]string{}}
	cfg := config.Config{Host: "127.0.0.1", Port: 0, DSN: "unused"}
	srv, err := api.New(cfg, fs, fs, fs, fs, nil, api.WithChangeFiles(cf), api.WithRepricer(&fakeRepricer{}))
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	ts := newInprocServer(t, srv.Handler())
	t.Cleanup(ts.Close)
	base := ts.URL + "/api/v1/"

	pad := func(n int) []byte {
		raw, _ := json.Marshal(map[string]string{"body": strings.Repeat("x", n)})
		return raw
	}
	tests := []struct {
		name, method, path string
		body               []byte
		wantStatus         int
		wantTooLarge       bool
	}{
		{"change PUT over the generic cap", http.MethodPut, "changes/proj/kan-1160", pad(2 << 10), http.StatusBadRequest, true},
		{"generic JSON route over the generic cap", http.MethodPost, "pricing/reprice", pad(2 << 10), http.StatusBadRequest, true},
		{"file PUT over the generic cap, within its own", http.MethodPut, "changes/proj/kan-1160/files/reports.md", pad(8 << 10), http.StatusNoContent, false},
		{"file PUT over its own cap", http.MethodPut, "changes/proj/kan-1160/files/reports.md", pad(128 << 10), http.StatusBadRequest, true},
	}
	for _, tt := range tests {
		status, _, body := doRequest(t, tt.method, base+tt.path, tt.body)
		if status != tt.wantStatus {
			t.Errorf("%s: status %d, want %d, body %.200s", tt.name, status, tt.wantStatus, body)
		}
		if got := strings.Contains(string(body), "request body too large"); got != tt.wantTooLarge {
			t.Errorf("%s: too-large refusal = %v, want %v, body %.200s", tt.name, got, tt.wantTooLarge, body)
		}
	}
}

// TestBodyCapDefaultsKeepTheChangeFileCapAboveTheGenericCap pins the shipped
// caps the lowered-cap test replaces: the file cap stays above the generic one.
func TestBodyCapDefaultsKeepTheChangeFileCapAboveTheGenericCap(t *testing.T) {
	t.Parallel()
	request, file := api.BodyCaps()
	if request != 16<<20 || file <= request {
		t.Errorf("caps request=%d file=%d, want request 16 MiB and file above it", request, file)
	}
}

// TestChangeFileGetMissingIs404 pins both absences as 404: a path never
// saved for a known change, and a change the store does not hold.
func TestChangeFileGetMissingIs404(t *testing.T) {
	t.Parallel()
	projectKey := "proj"
	ts := newChangeFilesServer(t, projectKey, "kan-1073")

	for _, url := range []string{
		ts.URL + "/api/v1/changes/" + projectKey + "/kan-1073/files/tasks.md",
		ts.URL + "/api/v1/changes/" + projectKey + "/no-such-change/files/tasks.md",
	} {
		if status, _, body := doRequest(t, http.MethodGet, url, nil); status != http.StatusNotFound {
			t.Errorf("GET %s status %d, body %s; want 404", url, status, body)
		}
	}
}
