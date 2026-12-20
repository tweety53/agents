package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const stageOK = `{"stageRunId":1,"attempt":1}`

// stageBody is the body of the last request a wireDaemon saw on path.
func stageBody(t *testing.T, reqs []wireReq, path string) map[string]any {
	t.Helper()
	for i := len(reqs) - 1; i >= 0; i-- {
		if reqs[i].path == path {
			return reqs[i].body
		}
	}
	t.Fatalf("no request reached %s: %+v", path, reqs)
	return nil
}

// at reads a dotted path out of a decoded JSON body.
func at(body map[string]any, path string) any {
	var cur any = body
	for _, k := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[k]
	}
	return cur
}

// TestStageBeginBody pins what `stage begin` sends the store: the identity a
// begin mark needs (project derived from the repo, change, command, stage,
// harness, session id and token), a harness that is never empty
// (stage_runs.harness is NOT NULL), the session id taken from the flag, else
// CLAUDE_CODE_SESSION_ID, else omitted rather than sent empty, a default
// session token, the change given as a flag or ahead of later flags, and
// -request on /flow-interactive.
func TestStageBeginBody(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	const tok = "mf-session-token-20261024T000000Z"
	const ccSession = "6af6b60e-72da-4615-8e3f-75d37bdf8f9d"
	for _, c := range []struct {
		name    string
		env     map[string]string
		extra   []string
		noToken bool
		want    map[string]any
		match   map[string]string
		set     []string
		absent  []string
	}{
		{name: "identity", extra: []string{"-harness", "claude-code", "-session", "sess-123", "kan-16"}, set: []string{"projectKey", "startedAt"},
			want: map[string]any{"changeName": "kan-16", "command": "/flow", "stage": "flow.implement", "harness": "claude-code", "sessionId": "sess-123", "sessionToken": tok}},
		{name: "a default harness", env: map[string]string{"FLOW_HARNESS": ""}, extra: []string{"kan-16"}, set: []string{"harness"}},
		{name: "session from the environment", env: map[string]string{"CLAUDE_CODE_SESSION_ID": ccSession}, extra: []string{"kan-16"}, want: map[string]any{"sessionId": ccSession}},
		{name: "antigravity session and harness from the environment", env: map[string]string{"ANTIGRAVITY_AGENT": "1", "ANTIGRAVITY_CONVERSATION_ID": "ag-conv-1"}, noToken: true, extra: []string{"kan-16"},
			want: map[string]any{"harness": "antigravity", "sessionId": "ag-conv-1", "sessionToken": "cc-ag-conv-1-main"}},
		{name: "-session wins over the environment", env: map[string]string{"CLAUDE_CODE_SESSION_ID": ccSession}, extra: []string{"-session", "sess-flag", "kan-16"},
			want: map[string]any{"sessionId": "sess-flag"}},
		{name: "no session", extra: []string{"kan-16"}, absent: []string{"sessionId"}},
		{name: "a default session token", noToken: true, extra: []string{"kan-860"}, match: map[string]string{"sessionToken": `^kan-860-\d{8}T\d{6}Z$`}},
		{name: "-change", extra: []string{"-change", "demo"}, want: map[string]any{"changeName": "demo"}},
		{name: "flags after the name", extra: []string{"demo", "-harness", "h"}, want: map[string]any{"changeName": "demo", "harness": "h"}},
		{name: "-request", extra: []string{"-command", "/flow-interactive", "-request", "3", "kan-1061"}, want: map[string]any{"request": 3.0}},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := newTestEnv(t)
			for k, v := range c.env {
				env[k] = v
			}
			srv, reqs := wireDaemon(http.StatusOK, stageOK)
			args := []string{"stage", "begin", "-command", "/flow", "-stage", "flow.implement"}
			if !c.noToken {
				args = append(args, "-session-token", tok)
			}
			if code, _, stderr := callWith(env, srv.URL, repo, append(args, c.extra...)...); code != 0 || stderr != "" {
				t.Fatalf("exit %d, stderr:\n%s", code, stderr)
			}
			got := stageBody(t, *reqs, "/api/v1/stages/begin")
			for k, v := range c.want {
				if got[k] != v {
					t.Errorf("%s = %v, want %v", k, got[k], v)
				}
			}
			for k, re := range c.match {
				if s, _ := got[k].(string); !regexp.MustCompile(re).MatchString(s) {
					t.Errorf("%s = %q, want it to match %s", k, got[k], re)
				}
			}
			for _, k := range c.set {
				if got[k] == nil || got[k] == "" {
					t.Errorf("%s was not sent: %v", k, got)
				}
			}
			for _, k := range c.absent {
				if v, ok := got[k]; ok {
					t.Errorf("%s = %v, want the field absent", k, v)
				}
			}
		})
	}
}

// TestStageBeginRefusals pins each caller mistake `stage begin` refuses as a
// usage error (exit 2) before the store is contacted -- were it contacted, the
// fallback would swallow the mistake as if it were a store outage: an
// undocumented stage key, a session token that is a shell substitution (the
// transcript records it unexpanded, so it could bind nothing), a Jira key
// beside a change name, a change given twice, and a -request that is not a
// positive number on /flow-interactive.
func TestStageBeginRefusals(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	const tok = "mf-session-token-20261024T000000Z"
	for _, c := range []struct {
		name   string
		extra  []string
		naming string
	}{
		{"an undocumented stage", []string{"-stage", "a stage nobody documented", "kan-16"}, ""},
		{"command substitution", []string{"-session-token", "mf-$(date +%s)-$$", "kan-16"}, "command substitution"},
		{"a backtick", []string{"-session-token", "mf-`date +%s`", "kan-16"}, "backtick"},
		{"a shell variable", []string{"-session-token", "mf-$SESSION_ID", "kan-16"}, "shell variable"},
		{"-change beside a positional", []string{"-change", "demo", "demo"}, ""},
		{"two positionals", []string{"demo", "extra"}, ""},
		{"-request on /flow", []string{"-request", "3", "kan-1061"}, "-request"},
		{"-request -1", []string{"-command", "/flow-interactive", "-request", "-1", "kan-1061"}, "-request"},
		{"-request 0", []string{"-command", "/flow-interactive", "-request", "0", "kan-1061"}, "-request"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, reqs := wireDaemon(http.StatusOK, `{}`)
			args := append([]string{"stage", "begin", "-command", "/flow", "-stage", "flow.implement", "-session-token", tok}, c.extra...)
			code, _, stderr := recordCall(t, srv.URL, repo, args...)
			if code != 2 || len(*reqs) != 0 || stderr == "" || !strings.Contains(stderr, c.naming) {
				t.Errorf("exit %d, %d requests, stderr %q; want 2, none, an error naming %q", code, len(*reqs), stderr, c.naming)
			}
		})
	}
}

// TestRunStageBeginWarnsOnSupersededRuns pins that a begin whose daemon answer
// names superseded runs still exits 0 but warns on stderr naming what was
// closed, so the marking slip is caught in the session that made it.
func TestRunStageBeginWarnsOnSupersededRuns(t *testing.T) {
	t.Parallel()
	srv, _ := wireDaemon(http.StatusOK, `{"stageRunId":42,"attempt":2,"superseded":[{"id":41,"command":"/flow","stage":"flow.review","attempt":1}]}`)
	code, _, stderr := recordCall(t, srv.URL, gitRepo(t), "stage", "begin", "-command", "/flow", "-stage", "flow.verify",
		"-harness", "claude-code", "-session-token", "ff-session-token-warn-abc-20261024T000000Z", "kan-618")
	if code != 0 || !strings.Contains(stderr, "superseded") || !strings.Contains(stderr, "flow.review") {
		t.Errorf("exit %d stderr %q, want 0 and a supersede warning naming flow.review", code, stderr)
	}
}

// TestStageEndBody pins what `stage end` sends: the outcome and the metrics
// its flags describe (deep enough to round-trip -findings' JSON), no metrics
// field at all when no metrics flag is given (the daemon must not be asked to
// merge an empty patch), and -request on /flow-interactive.
func TestStageEndBody(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	for _, c := range []struct {
		name   string
		extra  []string
		want   map[string]any
		absent []string
	}{
		{"outcome and metrics", []string{"-fix-rounds", "2", "-panel-rounds", "1", "-findings", `{"critical":0,"major":1}`, "-reason", "the Findings KPI wraps", "kan-16"},
			map[string]any{"outcome": "completed", "metrics.fix_rounds": 2.0, "metrics.panel_rounds": 1.0, "metrics.reason": "the Findings KPI wraps", "metrics.findings_by_severity.major": 1.0}, nil},
		{"no metrics flag", []string{"kan-16"}, map[string]any{"outcome": "completed"}, []string{"metrics"}},
		{"-request", []string{"-command", "/flow-interactive", "-request", "3", "kan-1061"}, map[string]any{"request": 3.0}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, reqs := wireDaemon(http.StatusOK, stageOK)
			args := append([]string{"stage", "end", "-command", "/flow", "-stage", "flow.implement", "-outcome", "completed"}, c.extra...)
			if code, _, stderr := recordCall(t, srv.URL, repo, args...); code != 0 || stderr != "" {
				t.Fatalf("exit %d, stderr:\n%s", code, stderr)
			}
			got := stageBody(t, *reqs, "/api/v1/stages/end")
			for k, v := range c.want {
				if at(got, k) != v {
					t.Errorf("%s = %v, want %v", k, at(got, k), v)
				}
			}
			for _, k := range c.absent {
				if v, ok := got[k]; ok {
					t.Errorf("%s = %v, want the field absent", k, v)
				}
			}
		})
	}
	t.Run("-request on /flow is refused", func(t *testing.T) {
		srv, reqs := wireDaemon(http.StatusOK, stageOK)
		code, _, stderr := recordCall(t, srv.URL, repo, "stage", "end", "-command", "/flow", "-stage", "flow.implement", "-request", "3", "-outcome", "completed", "kan-1061")
		if code != 2 || len(*reqs) != 0 || !strings.Contains(stderr, "-request") {
			t.Errorf("exit %d, %d requests, stderr %q; want 2, none, -request named", code, len(*reqs), stderr)
		}
	})
}

// TestStageEndRecordsScreenshot pins `stage end -screenshot`: an existing file
// is posted as metrics.screenshot, made absolute against -C; a missing one is a
// usage error before any write.
func TestStageEndRecordsScreenshot(t *testing.T) {
	repo := gitRepo(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "shot.png"), []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir) // a cwd other than -C: a relative -screenshot must resolve against -C
	srv, reqs := wireDaemon(http.StatusOK, stageOK)
	end := func(path string) (int, string) {
		*reqs = nil
		code, _, stderr := recordCall(t, srv.URL, repo, "stage", "end", "-command", "/flow", "-stage", "flow.implement", "-outcome", "completed", "-screenshot", path, "kan-16")
		return code, stderr
	}

	if code, stderr := end("shot.png"); code != 0 {
		t.Fatalf("exit=%d stderr=%q, want 0", code, stderr)
	}
	if got, want := at(stageBody(t, *reqs, "/api/v1/stages/end"), "metrics.screenshot"), filepath.Join(repo, "shot.png"); got != want {
		t.Errorf("metrics.screenshot = %v, want %s", got, want)
	}
	if code, stderr := end("missing.png"); code != 2 || len(*reqs) != 0 || !strings.Contains(stderr, "-screenshot missing.png") {
		t.Errorf("a missing file: exit=%d posts=%d stderr=%q, want 2 and no post", code, len(*reqs), stderr)
	}
}

// TestStageMarkFailsLoudlyWhenStoreUnreachable pins `stage begin`, `end` and
// `mark` against a dead flowd: one flowd-unreachable line, exit 1.
func TestStageMarkFailsLoudlyWhenStoreUnreachable(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	for _, c := range []struct {
		verb  string
		extra []string
	}{
		{"begin", []string{"-stage", "flow.implement", "-session-token", "mf-session-token-fallback-begin-20261024T000000Z", "kan-16"}},
		{"end", []string{"-stage", "flow.implement", "-outcome", "completed", "kan-16"}},
		{"mark", []string{"-stages", "flow.plan,flow.implement", "-session-token", "ff-session-token-mark-dead-20261024T000000Z", "kan-860"}},
	} {
		t.Run(c.verb, func(t *testing.T) {
			code, _, stderr := recordCall(t, deadPortAddr(t), repo, append([]string{"stage", c.verb, "-command", "/flow"}, c.extra...)...)
			if code != 1 || !strings.Contains(stderr, "flowd unreachable") || countLines(stderr) != 1 {
				t.Errorf("exit %d stderr %q, want 1 and exactly the flowd-unreachable line", code, stderr)
			}
		})
	}
}

// TestStageEndNoOpenRunNamesMissingBegin pins that a stage end the store
// answers with "no open stage run" (HTTP 404 -- the store was reached and
// answered definitively) names the missing begin instead of printing the
// flowd-unreachable line, and exits 1: an end that closes nothing is not a
// success.
func TestStageEndNoOpenRunNamesMissingBegin(t *testing.T) {
	t.Parallel()
	srv, _ := wireDaemon(http.StatusNotFound, "api: no open stage run for that change, command and stage")
	code, _, stderr := recordCall(t, srv.URL, gitRepo(t), "stage", "end", "-command", "/flow", "-stage", "flow.review", "-outcome", "completed", "kan-700-demo")
	if code != 1 || !strings.Contains(stderr, "no open stage run for kan-700-demo/flow.review — was `stage begin` recorded?") || strings.Contains(stderr, "flowd unreachable") {
		t.Errorf("exit %d stderr %q, want 1 and the missing-begin diagnosis without an unreachable line", code, stderr)
	}
}

// TestStageMarkBeginsAndEndsEachKey pins `flow stage mark` on a live store:
// every -stages key is begun and then ended `completed`, key by key in the
// order given, each begin carrying the session token and harness a `stage
// begin` would.
func TestStageMarkBeginsAndEndsEachKey(t *testing.T) {
	t.Parallel()
	srv, reqs := wireDaemon(http.StatusOK, stageOK)
	code, _, stderr := recordCall(t, srv.URL, gitRepo(t), "stage", "mark", "-command", "/flow-interactive", "-stages", "flow.plan,flow.implement",
		"-harness", "test-harness", "-session-token", "ff-token", "kan-860")
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d, stderr:\n%s", code, stderr)
	}
	var got []string
	for _, r := range *reqs {
		switch r.path {
		case "/api/v1/stages/begin":
			got = append(got, fmt.Sprintf("begin %v %v %v %v", r.body["stage"], r.body["sessionToken"], r.body["harness"], r.body["changeName"]))
		case "/api/v1/stages/end":
			got = append(got, fmt.Sprintf("end %v %v %v", r.body["stage"], r.body["outcome"], r.body["changeName"]))
		default:
			got = append(got, r.path)
		}
	}
	want := []string{
		"begin flow.plan ff-token test-harness kan-860", "end flow.plan completed kan-860",
		"begin flow.implement ff-token test-harness kan-860", "end flow.implement completed kan-860",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("store calls =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestStageMarkRefusals pins that every -stages key is validated before any
// store call: one undocumented key anywhere in the list is a usage error (exit
// 2) and the store is never contacted, so no earlier key is left half-marked.
// A missing -stages and a stray -stage are usage errors the same way, and so is
// -no-jira on a command other than /flow-interactive.
func TestStageMarkRefusals(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	for name, extra := range map[string][]string{
		"bad second key":  {"-stages", "flow.plan,flow.no-such-stage"},
		"bad first key":   {"-stages", "flow.no-such-stage,flow.plan"},
		"empty key":       {"-stages", "flow.plan,"},
		"missing -stages": nil,
		"stray -stage":    {"-stage", "flow.plan", "-stages", "flow.plan"},
		"-no-jira":        {"-stages", "flow.plan", "-no-jira"},
	} {
		t.Run(name, func(t *testing.T) {
			srv, reqs := wireDaemon(http.StatusOK, stageOK)
			args := append([]string{"stage", "mark", "-command", "/flow-fast", "-harness", "test-harness", "-session-token", "ff-mark-20261024T000000Z"}, extra...)
			if code, _, stderr := recordCall(t, srv.URL, repo, append(args, "kan-860")...); code != 2 || len(*reqs) != 0 {
				t.Errorf("exit %d, %d store calls, want 2 and none; stderr:\n%s", code, len(*reqs), stderr)
			}
		})
	}
}

// TestStageMarkRecordsSessionStartChoices pins that the /flow-interactive
// start mark's -no-jira and -new-session choices, given after the name too,
// reach the store as the flow.plan end's one-line reason.
func TestStageMarkRecordsSessionStartChoices(t *testing.T) {
	t.Parallel()
	srv, reqs := wireDaemon(http.StatusOK, stageOK)
	code, _, stderr := recordCall(t, srv.URL, gitRepo(t), "stage", "mark", "-command", "/flow-interactive", "-stages", "flow.plan",
		"interactive-20261209-1600", "-no-jira", "-new-session", "parallel\nwork")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr)
	}
	if got := at(stageBody(t, *reqs, "/api/v1/stages/end"), "metrics.reason"); got != "no jira; new session: parallel work" {
		t.Errorf("end reason = %v", got)
	}
}

// TestStageEndSendsTheCallerToken pins that `stage end` carries the token
// `stage begin` infers for the same caller, so the store closes that caller's
// own run, and none outside a harness session.
func TestStageEndSendsTheCallerToken(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	for _, c := range []struct {
		session string
		lead    []string
		want    any
	}{
		{"s1", []string{"-caller-agent", "a9"}, "cc-s1-a9"},
		{"", nil, nil},
	} {
		env := newTestEnv(t)
		env["CLAUDE_CODE_SESSION_ID"] = c.session
		srv, reqs := wireDaemon(http.StatusOK, stageOK)
		args := append(c.lead, "stage", "end", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-command", "/flow", "-stage", "flow.plan", "-outcome", "completed", "kan-860")
		if code, _, stderr := flowRun(env, args...); code != 0 {
			t.Fatalf("exit %d; stderr:\n%s", code, stderr)
		}
		if got := stageBody(t, *reqs, "/api/v1/stages/end")["sessionToken"]; got != c.want {
			t.Errorf("session %q: sessionToken = %v, want %v", c.session, got, c.want)
		}
	}
}

// TestStageEndReviewPanelResolvesWorktreeWithoutC pins that a completed /flow
// flow.review end run with no -C from the main checkout runs
// check-panel-findings-closed against the linked worktree carrying the change,
// not the cwd (the main checkout held no report file and the end was falsely
// refused).
func TestStageEndReviewPanelResolvesWorktreeWithoutC(t *testing.T) {
	repo := gitRepo(t)
	env := newTestEnv(t)
	wt := repoOf(t, repo).addWorktree(t, filepath.Join(t.TempDir(), "wt"), "wt")
	sdd := filepath.Join(wt, ".flow", "sdd")
	if err := os.MkdirAll(filepath.Join(sdd, "kan-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sdd, "panel-report-0-primary.md"), []byte("clean\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := "#!/usr/bin/env bash\ncase \"$*\" in\n" +
		"  *\"record dispatches\"*) echo '[{\"key\":\"panel-0-primary\",\"role\":\"reviewer\",\"slot\":\"primary\",\"outcome\":\"completed\"}]' ;;\n" +
		"  *\"state get\"*) echo '{\"worktrees\":{}}' ;;\n" +
		"  *) echo '[{\"ref\":\"F1\",\"status\":\"withdrawn: duplicate\",\"round\":0}]' ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "flow"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	srv, reqs := wireDaemon(http.StatusOK, stageOK)
	t.Chdir(repo)

	code, _, stderr := flowRun(env, "stage", "end", "-addr", srv.URL, "-timeout", "500ms",
		"-command", "/flow", "-stage", "flow.review", "-outcome", "completed", "kan-1")
	if code != 0 || len(*reqs) == 0 {
		t.Fatalf("exit=%d requests=%d, want 0 and the daemon reached; stderr:\n%s", code, len(*reqs), stderr)
	}
}

// TestStageResolvesTheRecordsAddress pins flow stage to the record family: with
// FLOW_ADDR at a dead port and FLOW_RECORDS_ADDR at a fake store, a stage begin
// reaches the records store, so a mark outlives the worktree's daemon.
func TestStageResolvesTheRecordsAddress(t *testing.T) {
	t.Parallel()
	srv, reqs := wireDaemon(http.StatusOK, stageOK)
	env := newTestEnv(t)
	env["FLOW_RECORDS_ADDR"] = srv.URL
	env["FLOW_ADDR"] = deadPortAddr(t)
	code, _, stderr := flowRun(env, "stage", "begin", "-timeout", "500ms", "-C", gitRepo(t),
		"-command", "/flow", "-stage", "flow.implement", "-session-token", "mf-session-token-20261024T000000Z", "kan-16")
	if code != 0 || len(*reqs) == 0 {
		t.Fatalf("exit = %d, requests = %d; stderr:\n%s", code, len(*reqs), stderr)
	}
}

// TestStageErrorPrintsOneLine pins that a stage error is one stderr line naming
// the verb and pointing at -h, never the usage block, exit 2; and that -h alone
// still prints usage and exits 0.
func TestStageErrorPrintsOneLine(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	for _, tc := range []struct {
		verb string
		args []string
	}{
		{"end", []string{"stage", "end", "-C", repo, "-command", "/flow", "-stage", "flow.verify", "kan-1"}},
		{"begin", []string{"stage", "begin", "-C", repo, "-command", "/flow", "-stage", "flow.nope", "-session-token", "mf-k1-20261024T002513Z", "kan-1"}},
		{"frob", []string{"stage", "frob"}},
	} {
		code, _, stderr := flowRun(newTestEnv(t), tc.args...)
		lines := strings.Split(strings.TrimRight(stderr, "\n"), "\n")
		if code != 2 || len(lines) != 1 ||
			!strings.HasPrefix(lines[0], "flow: stage "+tc.verb+": ") ||
			!strings.HasSuffix(lines[0], " (flow stage -h for usage)") ||
			strings.Contains(stderr, "usage:") {
			t.Errorf("%s: exit %d, stderr %q; want exit 2 and one line `flow: stage %s: <error> (flow stage -h for usage)`", tc.verb, code, stderr, tc.verb)
		}
	}
	if code, stdout, stderr := flowRun(newTestEnv(t), "stage", "-h"); code != 0 || stdout+stderr == "" {
		t.Errorf("-h: exit %d, want 0 and the usage", code)
	}
}

// TestStageCompletedCLI pins `flow stage completed`: exit 0 when flowd answers
// completed, 1 when it answers not, 2 when it cannot be reached, and the
// request names the project, change and stage.
func TestStageCompletedCLI(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	call := func(addr string) int {
		code, _, _ := recordCall(t, addr, repo, "stage", "completed", "-stage", "flow.self-review", "demo")
		return code
	}
	done, doneReqs := wireDaemon(http.StatusOK, `{"completed":true}`)
	if code := call(done.URL); code != 0 {
		t.Errorf("completed: exit = %d, want 0", code)
	}
	if got := (*doneReqs)[0].path; !strings.HasSuffix(got, "/demo/flow.self-review/completed") {
		t.Errorf("request path = %s", got)
	}
	notDone, _ := wireDaemon(http.StatusOK, `{"completed":false}`)
	if code := call(notDone.URL); code != 1 {
		t.Errorf("not completed: exit = %d, want 1", code)
	}
	if code := call(deadPortAddr(t)); code != 2 {
		t.Errorf("unreachable: exit = %d, want 2", code)
	}
}
