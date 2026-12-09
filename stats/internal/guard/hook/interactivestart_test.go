package hook

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The /flow-interactive session-start mark is denied for a new name without a Jira key or -no-jira
// (interactive-jira-missing) and while the project holds an idle open session without
// -new-session (interactive-session-idle); resuming a name the store holds always passes, as do
// other marks and an unreadable store.
func TestInteractiveStartGatesTheSessionMark(t *testing.T) {
	t.Parallel()
	main, linked := repoFixture(t)
	if err := os.MkdirAll(filepath.Join(main, ".flow"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(main, ".flow", "project.md"), []byte("# p\n\n## jira\n\nKAN\n\n## handoff\n\nnone\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	idle := `{"name":"kan-1-old","state":"STARTED","command":"/flow-interactive","tasks":[{"state":"done"}]}`
	busy := `{"name":"kan-2-busy","state":"STARTED","command":"/flow-interactive","currentStage":"flow.implement"}`
	done := `{"name":"kan-3-done","state":"FINISHED","command":"/flow-interactive"}`
	store := func(held string, rows []string, status int) map[string]string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case status != 200:
				w.WriteHeader(status)
			case strings.HasPrefix(r.URL.Path, "/api/v1/changes/"):
				if held == "" || !strings.HasSuffix(r.URL.Path, "/"+held) {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				fmt.Fprint(w, `{"name":"`+held+`"}`)
			case r.URL.Path == "/api/v1/stats/state-board":
				fmt.Fprintf(w, `{"rows":[%s]}`, strings.Join(rows, ","))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)
		return map[string]string{"FLOW_ADDR": srv.URL}
	}
	mark := "flow stage mark -command '/flow-interactive' -stages flow.plan "
	for _, c := range []struct {
		name, cmd, held string
		rows            []string
		status          int
		want            string
	}{
		{"a Jira-keyed new session", mark + "kan-9-thing", "", []string{busy, done}, 200, ""},
		{"a new session without a key", mark + "interactive-20261209-1600", "", nil, 200, "interactive-jira-missing"},
		{"another project's key", mark + "abc-9-thing", "", nil, 200, "interactive-jira-missing"},
		{"an explicit no-Jira choice", "cd /x && flow stage mark -no-jira -command /flow-interactive -stages flow.plan interactive-20261209-1600", "", nil, 200, ""},
		{"a new session beside an idle one", mark + "kan-9-thing", "", []string{idle}, 200, "interactive-session-idle"},
		{"an operator-chosen new session", mark + "-new-session 'parallel work' kan-9-thing", "", []string{idle}, 200, ""},
		{"a resume of a held name", mark + "interactive-20261201-0900", "interactive-20261201-0900", []string{idle}, 200, ""},
		{"a later request's mark", "flow stage mark -command '/flow-interactive' -stages flow.implement x", "", []string{idle}, 200, ""},
		{"a /flow mark", "flow stage mark -command /flow -stages flow.plan x", "", []string{idle}, 200, ""},
		{"flags after the name", mark + "interactive-20261209-1600 -no-jira", "", nil, 200, ""},
		{"a substituted name", mark + `"$NAME"`, "", []string{idle}, 200, ""},
		{"an unreadable store", mark + "kan-9-thing", "", nil, 500, ""},
	} {
		call := map[string]any{"session_id": "s1", "cwd": linked, "tool_name": "Bash", "tool_input": map[string]any{"command": c.cmd}}
		out, rc := runHook(t, "block-unsafe-commands", payloadJSON(t, call), store(c.held, c.rows, c.status))
		if rc != 0 {
			t.Errorf("%s: rc %d", c.name, rc)
		}
		for _, id := range []string{"interactive-jira-missing", "interactive-session-idle"} {
			if got := strings.Contains(out, id); got != (id == c.want) {
				t.Errorf("%s: %s denied=%v: %s", c.name, id, got, out)
			}
		}
	}
}
