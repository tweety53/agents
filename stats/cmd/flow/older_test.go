package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestRecordOlderCommand pins what `flow record older` sends and says: a
// POST to .../older carrying the text verbatim, one stdout line naming the
// row id, exit 0.
func TestRecordOlderCommand(t *testing.T) {
	t.Parallel()
	repo := recordRepo(t, "kan-258")
	env := newTestEnv(t)

	var gotPath string
	var gotBody []byte
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotBody, _ = readAll(r)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":5,"change":"kan-258","text":"t"}`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(),
		[]string{"record", "older", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-change", "kan-258", "-text", "nil map write — store/x.go:12"},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	if got := stdout.String(); got != "recorded: older 5\n" {
		t.Errorf("stdout = %q, want the recorded row id", got)
	}
	if !strings.HasSuffix(gotPath, "/kan-258/older") {
		t.Errorf("request path = %s, want it to end in /kan-258/older", gotPath)
	}
	var sent map[string]any
	if err := json.Unmarshal(gotBody, &sent); err != nil || sent["text"] != "nil map write — store/x.go:12" {
		t.Errorf("body = %s (%v), want the text verbatim", gotBody, err)
	}
}

// TestRecordOlderList pins `flow record older -list`: the project's rows
// across changes as a JSON array, an empty project as [], and no -change
// required.
func TestRecordOlderList(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, answer, want string
	}{
		{"rows", `[{"id":5,"change":"kan-1","text":"t","createdAt":"2026-12-08T10:00:00Z","filedIn":"KAN-9"}]`,
			`[{"id":5,"change":"kan-1","text":"t","createdAt":"2026-12-08T10:00:00Z","filedIn":"KAN-9"}]`},
		{"none", `[]`, `[]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := gitRepo(t)
			env := newTestEnv(t)
			srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/api/v1/older/") {
					t.Errorf("request = %s %s, want GET /api/v1/older/<project>", r.Method, r.URL.Path)
				}
				_, _ = w.Write([]byte(tc.answer))
			}))
			defer srv.Close()

			var stdout, stderr bytes.Buffer
			code := run(context.Background(),
				[]string{"record", "older", "-list", "-addr", srv.URL, "-timeout", "500ms", "-C", repo},
				env.get, strings.NewReader(""), &stdout, &stderr)
			if code != 0 {
				t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
			}
			if got := strings.TrimSpace(stdout.String()); got != tc.want {
				t.Errorf("stdout = %s, want %s", got, tc.want)
			}
		})
	}
}

// A missing -text, or -text beside -list, is refused before the store is
// contacted.
func TestRecordOlderRefusals(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args []string
	}{
		{"no text", []string{"-change", "kan-258"}},
		{"list with text", []string{"-list", "-text", "x — y.go:1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := recordRepo(t, "kan-258")
			env := newTestEnv(t)
			contacted := false
			srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
				contacted = true
				w.WriteHeader(http.StatusCreated)
			}))
			defer srv.Close()

			var stdout, stderr bytes.Buffer
			args := append([]string{"record", "older", "-addr", srv.URL, "-timeout", "500ms", "-C", repo}, tc.args...)
			if code := run(context.Background(), args, env.get, strings.NewReader(""), &stdout, &stderr); code != 2 {
				t.Fatalf("exit code = %d, want 2; stderr:\n%s", code, stderr.String())
			}
			if contacted {
				t.Error("a refused call reached the store")
			}
		})
	}
}
