package hook

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

// The begin hook records a dispatch row under its dispatcher's token -- the main thread's, else
// the launching agent's -- never the token of whatever stage run the session opened last, so the
// end-dispatch-row hook, reading the same dispatcher, ends the row it began.
func TestEnforceAgentBaselineBeginsUnderTheDispatchersToken(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"stageRuns":[{"changeName":"c1","sessionToken":"mf-t2"}]}`))
	}))
	t.Cleanup(srv.Close)
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "repo")
	guardtest.FixtureRepo(t, repo, guardtest.RepoShape{Branch: "main"})
	guardtest.WriteExec(t, filepath.Join(tmp, "bin", "flow"), "#!/usr/bin/env bash\necho '[]'\n")
	env := core.Env{Getenv: func(k string) string {
		switch k {
		case "FLOW_ADDR":
			return srv.URL
		case "FLOW_HOOK_ROLE_CHECK":
			return "off"
		case "PATH":
			return filepath.Join(tmp, "bin") + ":" + os.Getenv("PATH")
		}
		return ""
	}, Dir: tmp}
	yes := true
	for agent, want := range map[string]string{"": "cc-s1-main", "a9": "cc-s1-a9"} {
		payload := map[string]any{"cwd": repo, "session_id": "s1"}
		if agent != "" {
			payload["agent_id"] = agent
		}
		e := &eab{env: env, payload: payload, sessionID: "s1", cwd: repo, typ: "flow-low", session: &yes, run: &yes,
			in: map[string]any{"model": "opus", "effort": "low"}, prompt: "Role: implementer\nKey: task-1-implementer\n"}
		args, _, reason := e.beginRow()
		i := slices.Index(args, "-session-token")
		if reason != "" || i < 0 || args[i+1] != want {
			t.Errorf("agent %q: begin %q (deny %q), want -session-token %s", agent, args, reason, want)
		}
	}
}

// A session started in one repository whose change lives in another (a /flow-interactive session
// run from the agents checkout on a gymie change) begins its reviewers' rows under the change's
// project -- the checkout whose `<main>-worktrees/` path the prompt names and whose key is the
// stage run's -- with no -slot (the store reads it off the
// `panel-<round>-<slot>[-unread|-<repo>]` key) and the stage run's request.
func TestEnforceAgentBaselineBeginsACrossRepoReviewerUnderTheChangesProject(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	session := filepath.Join(tmp, "agents")
	change := filepath.Join(tmp, "gymie")
	guardtest.FixtureRepo(t, session, guardtest.RepoShape{Branch: "main"})
	guardtest.FixtureRepo(t, change, guardtest.RepoShape{Branch: "main"})
	real, err := filepath.EvalSymlinks(change)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"stageRuns":[{"changeName":"c1","projectKey":"` + eabProjectKey(real) + `","stage":"flow.implement","request":11}]}`))
	}))
	t.Cleanup(srv.Close)
	guardtest.WriteExec(t, filepath.Join(tmp, "bin", "flow"), "#!/usr/bin/env bash\necho '[]'\n")
	env := core.Env{Getenv: func(k string) string {
		switch k {
		case "FLOW_ADDR":
			return srv.URL
		case "FLOW_HOOK_ROLE_CHECK":
			return "off"
		case "PATH":
			return filepath.Join(tmp, "bin") + ":" + os.Getenv("PATH")
		}
		return ""
	}, Dir: tmp}
	yes := true
	// The request is the one whose `<change>-r<n>` worktree the prompt names -- the request the
	// reviewer reviews, with several in flight -- else the stage run's, the newest.
	for wt, request := range map[string]string{"c1-r4": "4", "c1": "11"} {
		e := &eab{env: env, payload: map[string]any{"cwd": session, "session_id": "s1"}, sessionID: "s1", cwd: session, typ: "flow-high",
			session: &yes, run: &yes, in: map[string]any{"model": "opus", "description": "panel-0-primary"},
			prompt: "Role: panel-reviewer\nread " + change + "-worktrees/" + wt + "/.superpowers/sdd/slot-prompt-0-primary.md\n"}
		args, _, reason := e.beginRow()
		got := strings.Join(args, " ")
		for _, want := range []string{"-C " + real + " ", "-role reviewer ", "-key panel-0-primary ", "-request " + request + " "} {
			if reason != "" || !strings.Contains(got+" ", want) {
				t.Errorf("%s: begin %q (deny %q), want %q", wt, got, reason, want)
			}
		}
		// A -slot of "security-unread" is refused by the store, so the row would never be begun.
		if slices.Contains(args, "-slot") {
			t.Errorf("%s: begin %q names a -slot; the store derives it from the key", wt, args)
		}
	}
}

// A prompt naming only another repository's worktree resolves the change's checkout from the
// store's project roots, and the self-review pass follows the change there too (kan-1169
// self-review, F2).
func TestAChangeInAnotherRepoResolvesFromTheStoresRoots(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	session := filepath.Join(tmp, "agents")
	guardtest.FixtureRepo(t, session, guardtest.RepoShape{Branch: "main"})
	other := "/x/gymie"
	key := eabProjectKey(other)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/projects":
			_, _ = w.Write([]byte(`{"roots":{"` + key + `":"` + other + `"}}`))
		case r.URL.Path == "/api/v1/changes/"+key+"/c1":
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	env := core.Env{Getenv: func(k string) string {
		if k == "FLOW_ADDR" {
			return srv.URL
		}
		return ""
	}, Dir: session}
	if main, dir := eabChangeMain(env, session, key, "read /x/agents-worktrees/c1-r4/a.md"); main != other || dir != other {
		t.Errorf("eabChangeMain = %q, %q, want %q twice", main, dir, other)
	}
	if change, main := PassTarget(env, "git", Loop{Main: session, prefix: "self-review-c1-"}); change != "c1" || main != other {
		t.Errorf("PassTarget = %q, %q, want c1, %q", change, main, other)
	}
}

// A prompt naming the change's worktree in backticks, quotes or parentheses names it as surely as
// one naming it before a slash or a space: a planner's explorer is begun under the change, and a
// request worktree's `<change>-r<n>` names the request (kan-1163: three of a planner's four
// explorers, each naming `<main>-worktrees/<change>` in backticks, were read as naming only
// another worktree and never begun).
func TestEnforceAgentBaselineReadsAWorktreeNamedInPunctuation(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "repo")
	guardtest.FixtureRepo(t, repo, guardtest.RepoShape{Branch: "main"})
	real, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"stageRuns":[{"changeName":"c1","stage":"flow.plan","request":11}]}`))
	}))
	t.Cleanup(srv.Close)
	guardtest.WriteExec(t, filepath.Join(tmp, "bin", "flow"), "#!/usr/bin/env bash\necho '[]'\n")
	env := core.Env{Getenv: func(k string) string {
		switch k {
		case "FLOW_ADDR":
			return srv.URL
		case "FLOW_HOOK_ROLE_CHECK":
			return "off"
		case "PATH":
			return filepath.Join(tmp, "bin") + ":" + os.Getenv("PATH")
		}
		return ""
	}, Dir: tmp}
	yes := true
	for _, c := range []struct{ typ, desc, role, named, want string }{
		{"Explore", "explore-1 backend", "explorer", "`" + real + "-worktrees/c1`", "-key explore-1 -session-token cc-s1-main -policy-role explorer "},
		{"Explore", "explore-1 backend", "explorer", "'" + real + "-worktrees/c1'", "-key explore-1 "},
		{"Explore", "explore-1 backend", "explorer", "(" + real + "-worktrees/c1)", "-key explore-1 "},
		{"flow-high", "panel-0-primary", "panel-reviewer", "`" + real + "-worktrees/c1-r4`", "-request 4 -key panel-0-primary "},
		{"flow-high", "panel-0-primary", "panel-reviewer", real + "-worktrees/c1-r4, read-only", "-request 4 -key panel-0-primary "},
		// A path that ends the sentence, its own or a request's.
		{"Explore", "explore-1 backend", "explorer", real + "-worktrees/c1.", "-request 11 -key explore-1 "},
		{"flow-high", "panel-0-primary", "panel-reviewer", real + "-worktrees/c1-r4.", "-request 4 -key panel-0-primary "},
		// An unroled planning agent naming only a request worktree of the change.
		{"Explore", "explore-1 backend", "", "`" + real + "-worktrees/c1-r4`", "-request 4 -key explore-1 "},
		// Another worktree whose name only opens with the change's: no begin.
		{"Explore", "explore-1 backend", "explorer", "`" + real + "-worktrees/c1-other`", ""},
		{"Explore", "explore-1 backend", "explorer", real + "-worktrees/c1.bak/", ""},
	} {
		prompt := "Search only under " + c.named + "\n"
		if c.role != "" {
			prompt = "Role: " + c.role + "\n" + prompt
		}
		e := &eab{env: env, payload: map[string]any{"cwd": repo, "session_id": "s1"}, sessionID: "s1", cwd: repo, typ: c.typ,
			session: &yes, run: &yes, in: map[string]any{"model": "opus", "effort": "low", "description": c.desc}, prompt: prompt}
		args, _, reason := e.beginRow()
		got := strings.Join(args, " ") + " "
		if c.want == "" && (reason != "" || args != nil) {
			t.Errorf("%s: begin %q (deny %q), want none", c.named, got, reason)
		}
		if c.want != "" && (reason != "" || !strings.Contains(got, c.want)) {
			t.Errorf("%s: begin %q (deny %q), want %q", c.named, got, reason, c.want)
		}
	}
}

// A session derived by clear, compact or fork carries no /flow tag in its transcript, yet the store
// holds its stage runs: it is a flow session all the same, so its dispatches get the flow checks
// and the row begin. A store that does not answer leaves it outside one (fail open).
func TestEnforceAgentBaselineTakesAStoreStageRunAsAFlowSession(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("session_id") == "s1" {
			_, _ = w.Write([]byte(`{"stageRuns":[{"changeName":"c1","stage":"flow.implement"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"stageRuns":[]}`))
	}))
	t.Cleanup(srv.Close)
	for addr, want := range map[string]bool{srv.URL: true, "http://127.0.0.1:1": false} {
		for session, w := range map[string]bool{"s1": want, "s2": false} {
			env := core.Env{Getenv: func(k string) string {
				if k == "FLOW_ADDR" {
					return addr
				}
				return ""
			}, Dir: t.TempDir()}
			e := &eab{env: env, payload: map[string]any{"session_id": session}, sessionID: session}
			if got := e.inFlowSession(); got != w {
				t.Errorf("store %s session %s: inFlowSession %v, want %v", addr, session, got, w)
			}
		}
	}
}

// A row begun by hand before the launch carries no pick; the hook re-sends the begin under the
// same token to add the saved one, and leaves any other open row alone.
func TestEnforceAgentBaselineAddsThePickToAHandBegunRow(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"stageRuns":[{"changeName":"c1","sessionToken":"mf-t2"}]}`))
	}))
	t.Cleanup(srv.Close)
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "repo")
	guardtest.FixtureRepo(t, repo, guardtest.RepoShape{Branch: "main"})
	real, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	picks := filepath.Join(real+"-worktrees", "c1", ".superpowers", "sdd", "pair-judge")
	if err := os.MkdirAll(picks, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		row, pick string
		begin     bool
	}{
		"hand-begun":     {`"sessionToken":"cc-s1-main"`, "opus low judge why\n", true},
		"no saved pick":  {`"sessionToken":"cc-s1-main"`, "", false},
		"already picked": {`"sessionToken":"cc-s1-main","pairPick":"judge: why"`, "opus low judge why\n", false},
		"another token":  {`"sessionToken":"other"`, "opus low judge why\n", false},
	} {
		bin := filepath.Join(t.TempDir(), "flow")
		guardtest.WriteExec(t, bin, "#!/usr/bin/env bash\necho '[{\"key\":\"task-1-implementer\","+c.row+"}]'\n")
		if err := os.WriteFile(filepath.Join(picks, "task-1-implementer.pick"), []byte(c.pick), 0o644); err != nil {
			t.Fatal(err)
		}
		env := core.Env{Getenv: func(k string) string {
			switch k {
			case "FLOW_ADDR":
				return srv.URL
			case "PATH":
				return filepath.Dir(bin) + ":" + os.Getenv("PATH")
			}
			return ""
		}, Dir: tmp}
		yes := true
		e := &eab{env: env, payload: map[string]any{"cwd": repo, "session_id": "s1"}, sessionID: "s1", cwd: repo, typ: "flow-low",
			session: &yes, run: &yes, in: map[string]any{"model": "opus"}, prompt: "Role: implementer\nKey: task-1-implementer\n"}
		args, _, reason := e.beginRow()
		if got := slices.Contains(args, "-pair-pick"); reason != "" || got != c.begin || (!c.begin && args != nil) {
			t.Errorf("%s: begin %q (deny %q), want begin %v", name, args, reason, c.begin)
		}
	}
}
