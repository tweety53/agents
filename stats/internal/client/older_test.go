package client_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/client"
	"github.com/tweety53/agents/stats/internal/records"
)

func TestRecordOlderAndListOlder(t *testing.T) {
	srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/records/proj/kan-1/older":
			var in records.Older
			_ = json.NewDecoder(r.Body).Decode(&in)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(records.Older{ID: 4, Change: "kan-1", Text: in.Text})
		case "GET /api/v1/older/proj":
			_, _ = w.Write([]byte(`[{"id":4,"change":"kan-1","text":"a","filedIn":"KAN-9"}]`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := client.New(srv.URL, srv.Client())

	got, err := c.RecordOlder(context.Background(), "proj", "kan-1", records.Older{Text: "a"})
	if err != nil || got.ID != 4 || got.Text != "a" {
		t.Fatalf("RecordOlder = %+v, %v, want row 4 carrying a", got, err)
	}
	rows, err := c.ListOlder(context.Background(), "proj")
	if err != nil || len(rows) != 1 || rows[0].FiledIn != "KAN-9" {
		t.Fatalf("ListOlder = %+v, %v, want the one filed row", rows, err)
	}
}

// FileOlder reads a 200 as the filing and any other answer as an error
// carrying the daemon's own message.
func TestFileOlder(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		want    records.OlderFiling
		wantErr string
	}{
		{name: "filed", status: http.StatusOK, body: `{"filed":3,"keys":["KAN-9","KAN-12"]}`,
			want: records.OlderFiling{Filed: 3, Keys: []string{"KAN-9", "KAN-12"}}},
		{name: "unconfigured", status: http.StatusServiceUnavailable, body: `{"error":"jira is not configured on this daemon"}`,
			wantErr: "jira is not configured on this daemon"},
		{name: "no issue", status: http.StatusUnprocessableEntity, body: `{"error":"change kan-1 has no Jira issue"}`,
			wantErr: "change kan-1 has no Jira issue"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
				var in map[string]string
				_ = json.NewDecoder(r.Body).Decode(&in)
				if r.Method != http.MethodPost || r.URL.Path != "/api/v1/jira/older" || in["project"] != "proj" || in["change"] != "kan-1" {
					t.Errorf("request = %s %s %v, want POST /api/v1/jira/older for proj/kan-1", r.Method, r.URL.Path, in)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c := client.New(srv.URL, srv.Client())

			got, err := c.FileOlder(context.Background(), "proj", "kan-1")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("FileOlder error = %v, want one carrying %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || got.Filed != tc.want.Filed || !slices.Equal(got.Keys, tc.want.Keys) {
				t.Fatalf("FileOlder = %+v, %v, want %+v", got, err, tc.want)
			}
		})
	}
}

// A store that cannot be reached is ErrUnavailable, as every call here.
func TestFileOlderUnreachable(t *testing.T) {
	c := client.New("http://127.0.0.1:1", http.DefaultClient)
	if _, err := c.FileOlder(context.Background(), "proj", "kan-1"); !errors.Is(err, client.ErrUnavailable) {
		t.Fatalf("FileOlder error = %v, want ErrUnavailable", err)
	}
}
