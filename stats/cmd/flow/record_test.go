package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/modelpolicy"
	"github.com/tweety53/agents/stats/internal/records"
)

// flowRun runs the CLI under env and returns its exit code, stdout and stderr.
func flowRun(env testEnv, args ...string) (int, string, string) {
	return flowRunStdin(env, "", args...)
}

// flowRunStdin is flowRun with stdin supplied.
func flowRunStdin(env testEnv, stdin string, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), routedDeps(), args, env.get, strings.NewReader(stdin), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// callWith runs the CLI under env with the connection flags spliced in after
// the leading verb words.
func callWith(env testEnv, addr, repo string, args ...string) (int, string, string) {
	n := 0
	for n < len(args) && !strings.HasPrefix(args[n], "-") {
		n++
	}
	full := append(slices.Clone(args[:n]), "-addr", addr, "-timeout", "500ms", "-C", repo)
	return flowRun(env, append(full, args[n:]...)...)
}

// recordCall is callWith in a fresh environment.
func recordCall(t *testing.T, addr, repo string, args ...string) (int, string, string) {
	t.Helper()
	return callWith(newTestEnv(t), addr, repo, args...)
}

// wireReq is one request a wireDaemon saw.
type wireReq struct {
	method, path string
	body         map[string]any
}

// wireDaemon is a fake flowd that answers every request with status and resp
// and records what it was sent.
func wireDaemon(status int, resp string) (*inProc, *[]wireReq) {
	var reqs []wireReq
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := readAll(r)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		reqs = append(reqs, wireReq{r.Method, r.URL.Path, body})
		w.WriteHeader(status)
		_, _ = w.Write([]byte(resp))
	}))
	return srv, &reqs
}

// --- a successful write prints one line and exits 0 ---

// TestRecordWritePrintsOneLineAndExitsZero pins what each write subcommand
// sends and what it says afterwards. The finding pair is the load-bearing
// one: the daemon answers 201 when the upsert inserted and 200 when it
// replaced, and the CLI must say "recorded:" for the first and "updated:"
// for the second.
func TestRecordWritePrintsOneLineAndExitsZero(t *testing.T) {
	t.Parallel()
	repo := recordRepo(t, "kan-258")
	finding := []string{"record", "finding", "-change", "kan-258", "-ref", "F1", "-round", "0", "-slot", "principles",
		"-severity", "major", "-status", "open", "-reproducer", "scripts/x.sh", "-note", "the note"}
	for _, c := range []struct {
		name         string
		args         []string
		status       int
		resp, stdout string
		method, path string
		want         map[string]any
		absent       []string
	}{
		{name: "dispatch", status: 201, method: "POST", path: "/kan-258/dispatches",
			args: []string{"record", "dispatch", "begin", "-effort", "default", "-agent-id", "none", "-change", "kan-258", "-task", "6",
				"-role", "implementer", "-model", "unknown (agent-defined)", "-key", "task-6-implementer", "-session-token", "mf-record-dispatch-ok"},
			resp:   `{"id":7,"seq":3,"role":"implementer","model":"opus","startedAt":"2026-01-02T03:04:05Z"}`,
			stdout: "recorded: dispatch 3\nRole: implementer\n",
			want: map[string]any{"role": "implementer", "model": "unknown (agent-defined)", "taskId": "6", "key": "task-6-implementer",
				"sessionToken": "mf-record-dispatch-ok", "startedAt": "0001-01-01T00:00:00Z"},
			absent: []string{"commitSha", "outcome"}},
		{name: "finding created", args: finding, status: 201, resp: `{"ref":"F1","dispatchSeq":2}`, stdout: "recorded: F1\n", method: "POST", path: "/kan-258/findings",
			want: map[string]any{"ref": "F1", "slot": "principles", "severity": "major", "note": "the note", "status": "open"}},
		{name: "finding updated", args: finding, status: 200, resp: `{"ref":"F1","dispatchSeq":2}`, stdout: "updated: F1\n", method: "POST", path: "/kan-258/findings"},
		{name: "status", args: []string{"record", "status", "-change", "kan-258", "-ref", "F1", "-status", "fixed"},
			status: 204, stdout: "updated: F1\n", method: "PATCH", path: "/kan-258/findings/F1", want: map[string]any{"status": "fixed"}},
		{name: "pass", args: []string{"record", "pass", "-change", "kan-258", "-round", "1", "-note", "not re-run — nothing new since its last read"},
			status: 201, resp: `{"id":11}`, stdout: "recorded: pass 11\n", method: "POST", path: "/kan-258/passes",
			want: map[string]any{"round": float64(1), "note": "not re-run — nothing new since its last read"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, reqs := wireDaemon(c.status, c.resp)
			code, stdout, stderr := recordCall(t, srv.URL, repo, c.args...)
			if code != 0 || stderr != "" || stdout != c.stdout {
				t.Fatalf("exit %d stdout %q stderr %q, want 0, %q and no stderr", code, stdout, stderr, c.stdout)
			}
			got := (*reqs)[len(*reqs)-1]
			if got.method != c.method || !strings.HasPrefix(got.path, "/api/v1/records/") || !strings.HasSuffix(got.path, c.path) {
				t.Errorf("request = %s %s, want %s .../%s", got.method, got.path, c.method, c.path)
			}
			for k, v := range c.want {
				if got.body[k] != v {
					t.Errorf("%s = %v on the wire, want %v", k, got.body[k], v)
				}
			}
			for _, k := range c.absent {
				if v, ok := got.body[k]; ok {
					t.Errorf("%s = %v on the wire, want the key absent", k, v)
				}
			}
		})
	}
}

// --- a record write fails loudly when flowd is down ---

// TestRecordWriteFailsLoudlyWhenStoreUnreachable pins the one failure path:
// a store that cannot be reached prints exactly one ⛔ line naming flowd
// as unreachable and exits 1, and nothing is written anywhere -- no state
// directory entry appears for a later replay.
func TestRecordWriteFailsLoudlyWhenStoreUnreachable(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args []string
		kind string
	}{
		{
			name: "dispatch",
			args: []string{"record", "dispatch", "begin", "-effort", "default", "-agent-id", "none", "-change", "kan-258", "-task", "6",
				"-role", "implementer", "-model", "opus", "-key", "task-6-implementer",
				"-session-token", "mf-record-dispatch-journal"},
			kind: "dispatch",
		},
		{
			name: "dispatch end",
			args: []string{"record", "dispatch", "end", "-change", "kan-258", "-key", "task-6-implementer",
				"-session-token", "mf-record-dispatch-journal", "-commit", "abc1234000000000000000000000000000000000",
				"-outcome", "completed"},
			kind: "dispatch-end",
		},
		{
			name: "finding",
			args: []string{"record", "finding", "-change", "kan-258", "-ref", "F1", "-round", "0",
				"-slot", "principles", "-severity", "major", "-status", "open",
				"-reproducer", "scripts/x.sh", "-note", "the note"},
			kind: "finding",
		},
		{
			name: "status",
			args: []string{"record", "status", "-change", "kan-258", "-ref", "F1", "-status", "fixed"},
			kind: "status",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := recordRepo(t, "kan-258")
			env := newTestEnv(t)

			// The connection flags are spliced in after the verb words
			// -- "record dispatch begin" is three, "record finding" is
			// two -- so the split is the leading run of non-flag tokens
			// rather than a fixed count.
			verbLen := 0
			for verbLen < len(tc.args) && !strings.HasPrefix(tc.args[verbLen], "-") {
				verbLen++
			}
			args := append([]string{}, tc.args[:verbLen]...)
			args = append(args, "-addr", deadPortAddr(t), "-timeout", "300ms", "-C", repo)
			args = append(args, tc.args[verbLen:]...)

			var stdout, stderr bytes.Buffer
			code := run(context.Background(), routedDeps(), args, env.get, strings.NewReader(""), &stdout, &stderr)

			if code != 1 {
				t.Fatalf("exit code = %d, want 1 (a dead flowd fails loudly); stderr:\n%s", code, stderr.String())
			}
			if got := countLines(stderr.String()); got != 1 {
				t.Errorf("stderr line count = %d, want exactly 1:\n%s", got, stderr.String())
			}
			if !strings.HasPrefix(stderr.String(), "⛔ flow: flowd unreachable") {
				t.Errorf("stderr = %q, want the ⛔ flowd-unreachable line", stderr.String())
			}
			if entries, _ := os.ReadDir(env.stateRoot()); len(entries) != 0 {
				t.Errorf("state root holds %d entries, want none -- nothing is queued for later", len(entries))
			}
		})
	}
}

// --- caller mistakes exit 2 ---

// TestRecordMissingRequiredFlagExitsTwo pins that a caller mistake is not a
// store failure: it exits 2 before the store is contacted.
func TestRecordMissingRequiredFlagExitsTwo(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args []string
	}{
		{"dispatch begin without -model", []string{"record", "dispatch", "begin", "-effort", "default", "-agent-id", "none", "-change", "kan-258",
			"-role", "implementer", "-key", "task-1-implementer", "-session-token", "mf-record-missing-model"}},
		{"dispatch begin without -change", []string{"record", "dispatch", "begin", "-effort", "default", "-agent-id", "none",
			"-role", "implementer", "-model", "opus", "-key", "task-1-implementer", "-session-token", "mf-record-missing-change"}},
		{"dispatch begin with retired -started-at", []string{"record", "dispatch", "begin", "-effort", "default", "-agent-id", "none", "-change", "kan-258",
			"-role", "implementer", "-model", "opus", "-key", "task-1-implementer", "-session-token", "mf-record-retired-started",
			"-started-at", "2026-01-02T03:04:05Z"}},
		{"dispatch begin without -key", []string{"record", "dispatch", "begin", "-effort", "default", "-agent-id", "none", "-change", "kan-258",
			"-role", "implementer", "-model", "opus", "-session-token", "mf-record-missing-key"}},
		{"dispatch end without -key", []string{"record", "dispatch", "end", "-change", "kan-258",
			"-session-token", "mf-record-missing-end-key"}},
		{"dispatch end with retired -ended-at", []string{"record", "dispatch", "end", "-change", "kan-258",
			"-key", "task-1-implementer", "-session-token", "mf-record-retired-ended",
			"-ended-at", "2026-01-02T03:44:05Z"}},
		{"finding without -note", []string{"record", "finding", "-change", "kan-258",
			"-ref", "F1", "-slot", "principles", "-severity", "major", "-status", "open"}},
		{"status without -ref", []string{"record", "status", "-change", "kan-258", "-status", "fixed"}},
		{"pass without -note", []string{"record", "pass", "-change", "kan-258"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := recordRepo(t, "kan-258")
			env := newTestEnv(t)

			args := append([]string{}, tc.args[:2]...)
			args = append(args, "-addr", deadPortAddr(t), "-timeout", "300ms", "-C", repo)
			args = append(args, tc.args[2:]...)

			var stdout, stderr bytes.Buffer
			code := run(context.Background(), routedDeps(), args, env.get, strings.NewReader(""), &stdout, &stderr)

			if code != 2 {
				t.Fatalf("exit code = %d, want 2 (a caller mistake); stderr:\n%s", code, stderr.String())
			}
		})
	}
}

// TestRecordWithNoSubcommandPrintsUsage pins that `flow record` alone is a
// usage error (exit 2), not silence.
func TestRecordWithNoSubcommandPrintsUsage(t *testing.T) {
	t.Parallel()
	if code, _, stderr := flowRun(newTestEnv(t), "record"); code != 2 {
		t.Fatalf("exit code = %d, want 2; stderr:\n%s", code, stderr)
	}
}

// dispatchBeginBody runs one `record dispatch begin` and returns the body it
// sent; extra flags follow (and so override) the defaults.
func dispatchBeginBody(t *testing.T, env testEnv, extra ...string) map[string]any {
	t.Helper()
	repo := recordRepo(t, "kan-327")
	srv, reqs := wireDaemon(http.StatusCreated, `{"id":7,"seq":1,"role":"reviewer","model":"sonnet","startedAt":"2026-01-02T03:04:05Z"}`)
	args := []string{"record", "dispatch", "begin", "-effort", "default", "-agent-id", "none", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
		"-change", "kan-327", "-role", "reviewer", "-model", "sonnet", "-key", "panel-1-principles", "-slot", "principles",
		"-session-token", "mf-record-diff-base"}
	if code, _, stderr := flowRun(env, append(args, extra...)...); code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr)
	}
	for _, r := range slices.Backward(*reqs) {
		if strings.HasSuffix(r.path, "/dispatches") && r.body != nil {
			return r.body
		}
	}
	t.Fatal("no dispatch body was sent")
	return nil
}

// TestRecordWriteRefusesA404 pins that a 404 from a reachable store is a
// caller mistake reported as a refusal -- never as an unreachable store --
// with a non-zero exit.
func TestRecordWriteRefusesA404(t *testing.T) {
	t.Parallel()
	repo := recordRepo(t, "kan-258")
	srv, _ := wireDaemon(http.StatusNotFound, `{"error":"store: nothing found"}`)
	for _, args := range [][]string{
		{"record", "dispatch", "end", "-change", "kan-258", "-key", "task-6-implementer", "-session-token", "mf-other-run", "-outcome", "completed"},
		{"record", "status", "-change", "kan-258", "-ref", "F99", "-status", "fixed"},
	} {
		code, _, stderr := recordCall(t, srv.URL, repo, args...)
		if code == 0 || !strings.Contains(stderr, "nothing found") || strings.Contains(stderr, "flowd unreachable") {
			t.Errorf("%v: exit %d stderr %q, want a refusal naming the store's answer and no unreachable warning", args[:2], code, stderr)
		}
	}
}

// TestRunRecordDecisionRefusesBadBody pins the caller-mistake path `flow
// record decision` shares with every other write verb: a body that is not
// valid JSON, or no decision (no tasks, or a task without paths), is refused before the store is
// ever contacted, exit 2, nothing
// written -- the validateFindingStatus posture the dispatch prompt
// names.
func TestRunRecordDecisionRefusesBadBody(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"not json", `{"class":"regular"}`, `{"tasks":[{"id":"1"}],"panel":[{"slots":["primary"]}],"visual":{"verify":"skipped"}}`, `{"tasks":[{"id":"1","paths":["./"]}],"panel":[{"slots":["primary"]}],"visual":{"verify":"skipped"}}`, `{"tasks":[{"id":"1","paths":["/a"]}],"panel":[{"slots":["primary"]}],"visual":{"verify":"skipped"}}`, `{"tasks":[{"id":"1","paths":["../a"]}],"panel":[{"slots":["primary"]}],"visual":{"verify":"skipped"}}`} {
		repo := gitRepo(t)
		env := newTestEnv(t)

		file := filepath.Join(t.TempDir(), "decision.json")
		if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
			t.Fatalf("write decision file: %v", err)
		}

		contacted := false
		srv := newInProc(genuineDaemon(func(w http.ResponseWriter, _ *http.Request) {
			contacted = true
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		}))

		var stdout, stderr bytes.Buffer
		code := run(context.Background(), routedDeps(),
			[]string{"record", "decision", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
				"-change", "kan-472", "-session-token", "mf-abc123", "-file", file},
			env.get, strings.NewReader(""), &stdout, &stderr)

		if code != 2 {
			t.Fatalf("%s: exit code = %d, want 2; stderr:\n%s", body, code, stderr.String())
		}
		if contacted {
			t.Errorf("%s: the store was contacted for a body that is no decision -- it must be refused first", body)
		}
	}
}

// TestRunRecordDecisionFailsLoudlyWhenUnreachable pins the loud failure
// every write verb carries: an unreachable store exits 1 with the
// flowd-unreachable line.
func TestRunRecordDecisionFailsLoudlyWhenUnreachable(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)

	file := filepath.Join(t.TempDir(), "decision.json")
	body := `{"tasks":[{"id":"1","depends":[],"paths":["a.go"]}],"panel":[{"slots":["primary"],"reason":"r"}],"visual":{"verify":"skipped","reason":"r"},"overrides":[]}`
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		t.Fatalf("write decision file: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), routedDeps(),
		[]string{"record", "decision", "-addr", deadPortAddr(t), "-timeout", "300ms", "-C", repo,
			"-change", "kan-472", "-session-token", "mf-abc123", "-file", file},
		env.get, strings.NewReader(""), &stdout, &stderr)

	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (a dead flowd fails loudly); stderr:\n%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "flowd unreachable") {
		t.Errorf("stderr = %q, want the flowd-unreachable line", stderr.String())
	}
}

// TestRunRecordDecisionsPrintsJSON pins `flow record decisions`' read
// contract -- `incidents`'/`verdicts`' own, verbatim: the store's array,
// printed as-is, and an empty array (never null) when the store holds none.
func TestRunRecordDecisionsPrintsJSON(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	t.Run("prints the array verbatim", func(t *testing.T) {
		repo := gitRepo(t)
		env := newTestEnv(t)

		body := `[{"id":2,"sessionToken":"mf-def","recordedAt":"2026-01-02T03:04:05Z","decision":{"class":"big"}},` +
			`{"id":1,"sessionToken":"mf-abc","recordedAt":"2026-01-01T00:00:00Z","decision":{"class":"small"}}]`
		var gotPath string
		srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(body))
		}))

		var stdout, stderr bytes.Buffer
		code := run(context.Background(), routedDeps(),
			[]string{"record", "decisions", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
				"-change", "kan-472"},
			env.get, strings.NewReader(""), &stdout, &stderr)

		if code != 0 {
			t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
		}
		if !strings.HasSuffix(gotPath, "/kan-472/decisions") {
			t.Errorf("request path = %s, want it to end in /kan-472/decisions", gotPath)
		}
		got := strings.TrimRight(stdout.String(), "\n")
		if got != body {
			t.Errorf("stdout = %s, want the store's array verbatim: %s", got, body)
		}
	})

	t.Run("no rows prints an empty array", func(t *testing.T) {
		repo := gitRepo(t)
		env["FLOW_STATE_DIR"] = t.TempDir()

		srv := newInProc(genuineDaemon(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[]`))
		}))

		var stdout, stderr bytes.Buffer
		code := run(context.Background(), routedDeps(),
			[]string{"record", "decisions", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
				"-change", "kan-472"},
			env.get, strings.NewReader(""), &stdout, &stderr)

		if code != 0 {
			t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr.String())
		}
		got := strings.TrimRight(stdout.String(), "\n")
		if got != "[]" {
			t.Errorf("stdout = %q, want exactly \"[]\"", got)
		}
	})

	t.Run("store unreachable exits non-zero", func(t *testing.T) {
		repo := gitRepo(t)
		env["FLOW_STATE_DIR"] = t.TempDir()

		var stdout, stderr bytes.Buffer
		code := run(context.Background(), routedDeps(),
			[]string{"record", "decisions", "-addr", deadPortAddr(t), "-timeout", "300ms", "-C", repo,
				"-change", "kan-472"},
			env.get, strings.NewReader(""), &stdout, &stderr)

		if code == 0 {
			t.Fatalf("exit code = 0, want non-zero for a failed read; stdout:\n%s", stdout.String())
		}
	})
}

// --- record roles: serves the dispatch-role vocabulary ---

// TestSkillDocRolesAreAllServed pins the skills' documented `-role` call
// sites to the served set, one direction deliberately: every role literal a
// run can copy out of skills/ must be one `flow record dispatch` accepts,
// so the documentation a run authors its dispatch calls from can never name
// a role the CLI refuses (KAN-595's trial-and-error cycle). The scan is
// whole-content, not line-based: a call site wrapped across lines -- the
// form skills/flow/review-panel.md's pass-log paragraphs already use --
// must reach the pin exactly as a same-line one does (F1, KAN-595's panel).
// The reverse holds nowhere in the tree: planner, conductor and red-partner
// are accepted but have no `-role <literal>` call site in living docs --
// the recordRoles comment is their documentation.
func TestSkillDocRolesAreAllServed(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..", "..", "skills")
	table, err := os.ReadFile(filepath.Join(root, "flow-contracts", "model-policy.md"))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := modelpolicy.Rows(table)
	if err != nil {
		t.Fatal(err)
	}
	served := slices.Clone(recordRoles)
	for _, e := range entries { // a roles-table role is served too
		served = append(served, e.Role)
	}
	var hits []string
	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".md") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range roleLiteralRe.FindAllStringSubmatchIndex(string(data), -1) {
			for role := range strings.SplitSeq(string(data[m[2]:m[3]]), "|") {
				if !slices.Contains(served, role) {
					hits = append(hits, fmt.Sprintf("%s:%d: -role %s is not a served dispatch role",
						path, 1+bytes.Count(data[:m[0]], []byte("\n")), role))
				}
			}
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("scanning %s: %v", root, walkErr)
	}
	for _, hit := range hits {
		t.Error(hit)
	}
}

// roleLiteralRe matches a literal `-role <word>` token: "-role", whitespace
// -- newlines included, so a call site wrapped after the flag still matches
// -- then the lowercase words that would follow it in a dispatch call, an
// alternation such as `-role explorer|planner` captured whole so each of its
// roles is checked, not only the first (kan-1075 self-review, R1). The
// prefix class is what keeps prose hyphenations from matching -- "one-role
// alike" and "one-role dispatch" carry a letter glued to the hyphen, and a
// flag token never does.
var roleLiteralRe = regexp.MustCompile(`(?:^|[^A-Za-z])-role\s+([a-z][a-z|-]*)`)

// TestRecordPassRefusesWithoutChange pins that `flow record pass` refuses a
// dropped -change before the store is contacted, so a dropped flag is a loud
// error rather than a mis-associated pass-log row discovered later.
func TestRecordPassRefusesWithoutChange(t *testing.T) {
	t.Parallel()
	srv, reqs := wireDaemon(http.StatusCreated, `{"id":1}`)
	code, _, stderr := recordCall(t, srv.URL, gitRepo(t), "record", "pass", "-note", "guard rc=1 (scripts/test-setup.sh)")
	if code != 2 || len(*reqs) != 0 || !strings.Contains(stderr, "-change is required") {
		t.Errorf("exit %d, %d requests, stderr %q; want 2, none, the missing flag named", code, len(*reqs), stderr)
	}
}

// TestRecordFindingCarriesItsFlagsOnTheWire pins that each optional finding
// flag reaches the POST body under the key the store reads, and that a flag
// not given leaves its key absent.
func TestRecordFindingCarriesItsFlagsOnTheWire(t *testing.T) {
	t.Parallel()
	repo := recordRepo(t, "kan-507")
	optional := []string{"supersedes", "regressionOf", "taskId", "category", "pattern"}
	for _, c := range []struct {
		name  string
		extra []string
		want  map[string]any
	}{
		{"no optional flag", nil, nil},
		{"-supersedes and -regression-of", []string{"-supersedes", "F1", "-regression-of", "F3"}, map[string]any{"supersedes": "F1", "regressionOf": "F3"}},
		{"-task", []string{"-task", "2"}, map[string]any{"taskId": "2"}},
		{"-category", []string{"-severity", "Minor", "-status", "deferred cosmetic, not worth a fix round", "-category", "cosmetic", "-reproducer", "none — cosmetic"},
			map[string]any{"category": "cosmetic"}},
		// The CLI forwards the caller's spelling; the store normalizes.
		{"-pattern", []string{"-pattern", "Restyled Row Loses its Handler!"}, map[string]any{"pattern": "Restyled Row Loses its Handler!"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, reqs := wireDaemon(http.StatusCreated, `{"ref":"F5"}`)
			args := append([]string{"record", "finding", "-change", "kan-507", "-ref", "F5", "-round", "1", "-slot", "principles",
				"-severity", "major", "-status", "open", "-reproducer", "scripts/x.sh", "-note", "the note"}, c.extra...)
			if code, _, stderr := recordCall(t, srv.URL, repo, args...); code != 0 {
				t.Fatalf("exit code = %d, want 0; stderr:\n%s", code, stderr)
			}
			body := (*reqs)[len(*reqs)-1].body
			for _, k := range optional {
				if v, ok := c.want[k]; ok && body[k] != v {
					t.Errorf("%s = %v on the wire, want %v", k, body[k], v)
				} else if !ok && body[k] != nil {
					t.Errorf("%s = %v on the wire, want the key absent", k, body[k])
				}
			}
		})
	}
}

func TestRecordFlagsDefaultToTheRecordsAddress(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env["FLOW_ADDR"] = "http://127.0.0.1:4174"
	env["FLOW_RECORDS_ADDR"] = "http://127.0.0.1:9999"

	var f recordIdentityFlags
	fset := flag.NewFlagSet("record", flag.ContinueOnError)
	registerRecordConnFlags(fset, &f, env.get)

	if f.addr != "http://127.0.0.1:9999" {
		t.Fatalf("record -addr default = %q, want the records address %q", f.addr, "http://127.0.0.1:9999")
	}
}

// TestRunRecordNextRoundAndRef pins the numbers a run opens with. next-round
// is one past the highest round any pass, finding, mutation or panel dispatch
// row carries, 0 for a change the store has never heard of. next-ref is one
// past the highest F<n> any finding row carries, compared as numbers, F1 for
// an unknown change. Neither prints anything on a failed read.
func TestRunRecordNextRoundAndRef(t *testing.T) {
	t.Parallel()
	repo := recordRepo(t, "demo")
	for _, tc := range []struct {
		name, verb, body string
		status           int
		want             string
	}{
		{"round: highest row's round plus one", "next-round", `{"change":"demo","dispatches":[],
		  "findings":[{"ref":"F1","round":2,"slot":"primary","severity":"Minor","note":"n","status":"fixed"}],
		  "passes":[{"id":1,"round":4,"note":"a"},{"id":2,"round":1,"note":"b"}],
		  "mutations":[{"id":1,"round":3,"path":"p","mutated":"m","test":"t"}]}`, http.StatusOK, "5"},
		{"round: a dispatch row alone", "next-round", `{"change":"demo","dispatches":[{"seq":1,"role":"panel-rerun","key":"panel-6-primary"}],
		  "findings":[],"passes":[{"id":1,"round":4,"note":"a"}],"mutations":[]}`, http.StatusOK, "7"},
		{"round: no rows", "next-round", ``, http.StatusNotFound, "0"},
		{"ref: highest ref plus one", "next-ref", `{"change":"demo","dispatches":[],
		  "findings":[{"ref":"F9","round":0,"slot":"primary","severity":"Minor","note":"n","status":"fixed"},
		              {"ref":"F10","round":3,"slot":"primary","severity":"Minor","note":"n","status":"open"}]}`, http.StatusOK, "F11"},
		{"ref: no rows", "next-ref", ``, http.StatusNotFound, "F1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := wireDaemon(tc.status, tc.body)
			code, stdout, stderr := recordCall(t, srv.URL, repo, "record", tc.verb, "-change", "demo")
			if code != 0 || strings.TrimSpace(stdout) != tc.want {
				t.Fatalf("exit %d stdout %q, want 0 and %s; stderr:\n%s", code, stdout, tc.want, stderr)
			}
		})
	}
	for _, verb := range []string{"next-round", "next-ref"} {
		t.Run(verb+": unreachable store prints nothing", func(t *testing.T) {
			if code, stdout, _ := recordCall(t, deadPortAddr(t), repo, "record", verb, "-change", "demo"); code == 0 || stdout != "" {
				t.Fatalf("exit %d stdout %q, want non-zero and empty", code, stdout)
			}
		})
	}
}

// TestRecordPassRefusesPlaceholderNotes pins `flow record pass`'s note
// checks, each refused (exit 2) before the store is contacted: a note opening
// with a marker label (a marker line recorded in the wrong place), a one-word
// placeholder, and a hand-written `dispatched:` line (the panel begin's own).
// Any other note passes them. The -addr is dead, so a regressed refusal
// prints the flowd-unreachable line (exit 1) instead.
func TestRecordPassRefusesPlaceholderNotes(t *testing.T) {
	t.Parallel()
	repo := recordRepo(t, "kan-258")
	for _, c := range []struct {
		note   string
		want   int
		naming string
	}{
		{"fix-mutation: stats/x.go — dropped the guard — TestX", 2, "flow record finding"},
		{"  finding-status: F9 fixed", 2, "flow record finding"},
		{"x", 2, "is one word"},
		{"  probe  ", 2, "is one word"},
		{"  dispatched: panel-4-primary on opus/low", 2, "flow record dispatch begin"},
		{"not dispatched — docs-only reduction: primary", 1, "flowd unreachable"},
	} {
		t.Run(c.note, func(t *testing.T) {
			code, _, stderr := recordCall(t, deadPortAddr(t), repo, "record", "pass", "-change", "kan-258", "-round", "4", "-note", c.note)
			if code != c.want || !strings.Contains(stderr, c.naming) {
				t.Errorf("exit %d stderr %q, want %d naming %q", code, stderr, c.want, c.naming)
			}
		})
	}
}

// TestRecordWriteRefusesAChangeNoCheckoutCarries pins the project-key
// sanity check: a run-record write for a change no checkout of the -C
// repository carries is refused before the store is contacted, so it never
// files the row under the wrong project; a change carried by a linked
// worktree, an archive or a /flow-fast .superpowers/sdd root is accepted
// from the main checkout.
func TestRecordWriteRefusesAChangeNoCheckoutCarries(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, root string
		linked     bool
		want       int
	}{
		{"no checkout carries the change", "", false, 2},
		{"a linked worktree carries it", "spectre/changes/kan-7", true, 0},
		{"only the archive carries it", "spectre/changes/archive/kan-7", false, 2},
		{"a flow-fast root carries it", ".superpowers/sdd/kan-7", true, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo := gitRepo(t)
			env := newTestEnv(t)
			holder := repo
			if c.linked {
				holder = repoOf(t, repo).addWorktree(t, filepath.Join(t.TempDir(), "wt"), "kan-7")
			}
			if c.root != "" {
				if err := os.MkdirAll(filepath.Join(holder, c.root), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			contacted := false
			srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/api/v1/changes/") {
					w.WriteHeader(http.StatusNotFound) // flowd holds no record of kan-7
					return
				}
				contacted = true
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"id":7,"seq":1,"role":"visual-verifier","model":"sonnet","endedAt":"2026-01-02T03:44:05Z"}`))
			}))
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), routedDeps(), []string{"record", "dispatch", "end", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
				"-change", "kan-7", "-key", "k", "-session-token", "mf-kan7-end", "-outcome", "completed"}, env.get, strings.NewReader(""), &stdout, &stderr)
			if code != c.want || contacted != (c.want == 0) {
				t.Fatalf("exit %d, contacted %v; want exit %d, contacted %v\nstderr:\n%s", code, contacted, c.want, c.want == 0, stderr.String())
			}
			if c.want != 0 && !strings.Contains(stderr.String(), `carries change "kan-7"`) {
				t.Errorf("stderr does not name the change:\n%s", stderr.String())
			}
		})
	}
}

// recordRepo is gitRepo carrying spectre/changes/<change> for every change
// named: a run-record write refuses a change no checkout of its repository
// carries (requireChangeCheckout).
func recordRepo(t *testing.T, changes ...string) string {
	t.Helper()
	repo := gitRepo(t)
	for _, c := range changes {
		if err := os.MkdirAll(filepath.Join(repo, "spectre", "changes", c), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return repo
}

// A name that resolves to a directory without being a change -- the archive
// root, a climb out of the tree -- is refused, not stat-matched.
func TestRequireChangeCheckoutRefusesNonChangeNames(t *testing.T) {
	t.Parallel()
	repo := recordRepo(t, "real")
	if err := os.MkdirAll(filepath.Join(repo, "spectre", "changes", "archive"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"archive", "..", "../changes", "real/..", "."} {
		if requireChangeCheckout(context.Background(), routedDeps(), deadPortAddr(t), 300*time.Millisecond, repo, c, io.Discard) == 0 {
			t.Errorf("change %q accepted", c)
		}
	}
	if requireChangeCheckout(context.Background(), routedDeps(), deadPortAddr(t), 300*time.Millisecond, repo, "real", io.Discard) != 0 {
		t.Error("real change refused")
	}
}

// fixtureCommit records a commit in repo's fake whose committer time is
// at, and returns its sha.
func fixtureCommit(t *testing.T, repo, at string) string {
	t.Helper()
	return repoOf(t, repo).commit(t, at)
}

// TestRecordFindingRefusesALocationWithNoLine pins that a non-empty
// -location naming no line is refused before the store is contacted, while
// a path:line range and an omitted -location are both accepted.
func TestRecordFindingRefusesALocationWithNoLine(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		location []string
		want     int
	}{
		{"prose", []string{"-location", "EditorScreen delete confirm"}, 2},
		{"range", []string{"-location", "stats/cmd/flow/record.go:12-20"}, 0},
		{"omitted", nil, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := recordRepo(t, "kan-258")
			env := newTestEnv(t)

			contacted := false
			srv := newInProc(genuineDaemon(func(w http.ResponseWriter, _ *http.Request) {
				contacted = true
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"ref":"F1","round":0,"slot":"principles","severity":"major","note":"n","status":"open"}`))
			}))

			args := append([]string{"record", "finding", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
				"-change", "kan-258", "-ref", "F1", "-round", "0", "-slot", "principles",
				"-severity", "major", "-status", "open", "-reproducer", "scripts/x.sh",
				"-note", "the note"}, tc.location...)
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), routedDeps(), args, env.get, strings.NewReader(""), &stdout, &stderr)
			if code != tc.want {
				t.Fatalf("exit code = %d, want %d; stderr:\n%s", code, tc.want, stderr.String())
			}
			if tc.want == 2 {
				if !strings.Contains(stderr.String(), "file:line") {
					t.Errorf("stderr does not name file:line:\n%s", stderr.String())
				}
				if contacted {
					t.Error("the store was contacted for a -location naming no line")
				}
			}
		})
	}
}

// TestRecordFindingFromAssignsRefs pins -from's numbering of a ref-less
// line (decision from-assigns-refs): each takes the next free ref above both
// the store's highest and every ref the file names, the refs are written
// into the file before anything is recorded so a re-run rewrites the same
// rows, and a failed store read records nothing and leaves the file as it
// was.
func TestRecordFindingFromAssignsRefs(t *testing.T) {
	t.Parallel()
	repo := recordRepo(t, "kan-918")
	env := newTestEnv(t)

	readStatus := http.StatusOK
	var gotPath string
	var posted []records.Finding
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			gotPath = r.URL.String()
			w.WriteHeader(readStatus)
			_, _ = w.Write([]byte(`{"change":"kan-918","dispatches":[],"findings":[` +
				`{"ref":"F1","round":0,"slot":"primary","severity":"Minor","note":"n","status":"fixed"},` +
				`{"ref":"F3","round":0,"slot":"primary","severity":"Minor","note":"n","status":"open"},` +
				`{"ref":"F2","round":0,"slot":"primary","severity":"Minor","note":"n","status":"open"}]}`))
			return
		}
		body, _ := io.ReadAll(r.Body)
		var f records.Finding
		if err := json.Unmarshal(body, &f); err != nil {
			t.Errorf("decode posted finding: %v\n%s", err, body)
		}
		posted = append(posted, f)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(body)
	}))

	file := filepath.Join(t.TempDir(), "findings-gated-1.jsonl")
	load := func() (int, string) {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), routedDeps(),
			[]string{"record", "finding", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "-change", "kan-918",
				"-slot", "primary", "-round", "0", "-status", "open", "-reproducer", "none — a gated pass", "-dispatch-seq", "4", "-from", file},
			env.get, strings.NewReader(""), &stdout, &stderr)
		return code, stderr.String()
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	refs := func() []string {
		var out []string
		for _, f := range posted {
			out = append(out, f.Ref)
		}
		return out
	}

	// (a) Two ref-less lines take F4 then F5, with the command line's own
	// slot, round and dispatch-seq and each line's own fields, and the file
	// now names them.
	write(`{"task":1,"severity":"Minor","location":"a.go:1","note":"x"}` + "\n" +
		`{"task":2,"severity":"Important","location":"b.go:2","note":"y"}` + "\n")
	if code, stderr := load(); code != 0 {
		t.Fatalf("(a) exit %d, want 0; stderr:\n%s", code, stderr)
	}
	if got := refs(); !slices.Equal(got, []string{"F4", "F5"}) {
		t.Fatalf("(a) posted %v, want [F4 F5]", got)
	}
	for i, want := range []struct{ task, severity, location, note string }{{"1", "Minor", "a.go:1", "x"}, {"2", "Important", "b.go:2", "y"}} {
		f := posted[i]
		if f.Slot != "primary" || f.Round != 0 || f.DispatchSeq == nil || *f.DispatchSeq != 4 ||
			f.TaskID != want.task || f.Severity != want.severity || f.Location != want.location || f.Note != want.note {
			t.Errorf("(a) posted[%d] = %+v, want slot primary, round 0, dispatch-seq 4 and %+v", i, f, want)
		}
	}
	data, _ := os.ReadFile(file)
	if !strings.Contains(string(data), `"ref":"F4"`) || !strings.Contains(string(data), `"ref":"F5"`) {
		t.Fatalf("(a) file does not name F4 and F5:\n%s", data)
	}

	// (b) Loading the rewritten file again rewrites F4 and F5, adding no F6.
	posted = nil
	if code, stderr := load(); code != 0 {
		t.Fatalf("(b) exit %d, want 0; stderr:\n%s", code, stderr)
	}
	if got := refs(); !slices.Equal(got, []string{"F4", "F5"}) {
		t.Fatalf("(b) posted %v, want [F4 F5] again", got)
	}

	// (c) A ref the file names above the store's highest raises the floor;
	// the line naming it keeps its bytes.
	posted = nil
	first := `{"ref":"F9","task":1,"severity":"Minor","location":"a.go:1","note":"x"}`
	write(first + "\n" + `{"task":2,"severity":"Minor","location":"b.go:2","note":"y"}` + "\n")
	if code, stderr := load(); code != 0 {
		t.Fatalf("(c) exit %d, want 0; stderr:\n%s", code, stderr)
	}
	if got := refs(); !slices.Equal(got, []string{"F9", "F10"}) {
		t.Fatalf("(c) posted %v, want [F9 F10]", got)
	}
	data, _ = os.ReadFile(file)
	if line := strings.SplitN(string(data), "\n", 2)[0]; line != first {
		t.Errorf("(c) first line rewritten to %q, want its bytes unchanged %q", line, first)
	}

	// (d) A failed run-record read exits 1 naming the file, posts nothing,
	// and leaves the file's bytes unchanged.
	posted = nil
	readStatus = http.StatusInternalServerError
	refless := `{"task":1,"severity":"Minor","location":"a.go:1","note":"x"}` + "\n"
	write(refless)
	code, stderr := load()
	if code != 1 || !strings.Contains(stderr, file) {
		t.Errorf("(d) exit %d stderr %q, want 1 naming %s", code, stderr, file)
	}
	if len(posted) != 0 {
		t.Errorf("(d) posted %v, want nothing", refs())
	}
	if data, _ := os.ReadFile(file); string(data) != refless {
		t.Errorf("(d) file rewritten to %q, want its bytes unchanged", data)
	}

	// (e) A null line is a malformed line reported by exit, never a panic.
	readStatus = http.StatusOK
	write(`{"ref":"F1","task":1,"severity":"Minor","location":"a.go:1","note":"x"}` + "\nnull\n")
	if code, stderr := load(); code != 2 || !strings.Contains(stderr, file+":2: a line must be a JSON object") {
		t.Errorf("(e) null line exit %d stderr %q, want 2 naming line 2 as not a JSON object", code, stderr)
	}

	// (e2) A present ref that is not a string is refused naming its line,
	// never renumbered: the file keeps its bytes and nothing is posted.
	posted = nil
	numRef := `{"ref":4,"task":1,"severity":"Minor","location":"a.go:1","note":"x"}` + "\n"
	write(numRef)
	if code, stderr := load(); code != 2 || !strings.Contains(stderr, file+":1: \"ref\" must be a string") {
		t.Errorf("(e2) numeric ref exit %d stderr %q, want 2 naming line 1", code, stderr)
	}
	if data, _ := os.ReadFile(file); string(data) != numRef || len(posted) != 0 {
		t.Errorf("(e2) file %q posted %v, want bytes unchanged and nothing posted", data, refs())
	}

	// (f) -ref beside -from is refused: each line names its own ref.
	var stdout, stderrF bytes.Buffer
	code = run(context.Background(), routedDeps(),
		[]string{"record", "finding", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "-change", "kan-918",
			"-ref", "F7", "-slot", "primary", "-round", "0", "-status", "open", "-reproducer", "none — a gated pass", "-from", file},
		env.get, strings.NewReader(""), &stdout, &stderrF)
	if code != 2 || !strings.Contains(stderrF.String(), "-ref") {
		t.Errorf("(f) -ref with -from exit %d stderr %q, want 2 naming -ref", code, stderrF.String())
	}
	for _, form := range []string{"-ref=F7", "--ref=F7"} {
		stdout.Reset()
		stderrF.Reset()
		code = run(context.Background(), routedDeps(),
			[]string{"record", "finding", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "-change", "kan-918",
				form, "-slot", "primary", "-round", "0", "-status", "open", "-reproducer", "none — a gated pass", "-from", file},
			env.get, strings.NewReader(""), &stdout, &stderrF)
		if code != 2 || !strings.Contains(stderrF.String(), "-ref and -from cannot be combined") {
			t.Errorf("(f) %s with -from exit %d stderr %q, want 2 refusing the combination", form, code, stderrF.String())
		}
	}

	// (g) The run-record read resolves the project from the command line's
	// -C, not the working directory.
	wantKey, _, err := routedDeps().projectKey(repo)
	if err != nil {
		t.Fatal(err)
	}
	gotPath = ""
	write(refless)
	if code, stderr := load(); code != 0 {
		t.Fatalf("(g) exit %d, want 0; stderr:\n%s", code, stderr)
	}
	if !strings.Contains(gotPath, wantKey) {
		t.Errorf("(g) run-record read %q, want it to name -C's project %q", gotPath, wantKey)
	}

	// (h) The rewrite keeps <, > and & literal rather than \u-escaping them.
	write(`{"task":1,"severity":"Minor","location":"a.go:1","note":"a<b && c>d"}` + "\n")
	if code, stderr := load(); code != 0 {
		t.Fatalf("(h) exit %d, want 0; stderr:\n%s", code, stderr)
	}
	if data, _ := os.ReadFile(file); !strings.Contains(string(data), `"note":"a<b && c>d"`) {
		t.Errorf("(h) rewritten file escaped the note:\n%s", data)
	}

	// (i) A rewrite that cannot write leaves the original bytes and mode,
	// and no temp file behind.
	if runtime.GOOS != "windows" && os.Getuid() != 0 {
		orig := `{"task":1,"severity":"Minor","location":"a.go:1","note":"x"}` + "\n"
		write(orig)
		if err := os.Chmod(file, 0o600); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Dir(file)
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		code, _ := load()
		_ = os.Chmod(dir, 0o700)
		if code == 0 {
			t.Errorf("(i) exit 0 with an unwritable directory, want non-zero")
		}
		if data, _ := os.ReadFile(file); string(data) != orig {
			t.Errorf("(i) original changed:\n%s", data)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 1 {
			t.Errorf("(i) %d entries in the directory, want only the file", len(entries))
		}
		// A writable rewrite keeps the file's mode.
		if code, stderr := load(); code != 0 {
			t.Fatalf("(i) exit %d, want 0; stderr:\n%s", code, stderr)
		}
		if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("(i) mode after rewrite = %v (%v), want 0600", fi.Mode().Perm(), err)
		}
	}
}

// TestRecordFindingFromFile pins `flow record finding -from <file>`: every
// non-blank JSON line is one finding, recorded in file order with the
// command line's own flags, a note carrying a tab, quotes and a `$` arrives
// intact, and a malformed line stops the run at its line number.
func TestRecordFindingFromFile(t *testing.T) {
	t.Parallel()
	repo := recordRepo(t, "kan-918")
	env := newTestEnv(t)

	var posted []records.Finding
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			// The -location line check's read of the change's worktrees.
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var f records.Finding
		if err := json.Unmarshal(body, &f); err != nil {
			t.Errorf("decode posted finding: %v\n%s", err, body)
		}
		posted = append(posted, f)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(body)
	}))

	file := filepath.Join(t.TempDir(), "findings.jsonl")
	lines := `{"ref":"F1","round":1,"slot":"primary","severity":"Important","location":"a.go:3","status":"open","reproducer":"scripts/x.sh","note":"tab\there \"q\" ${7:+-task $7}","dispatch-seq":4,"task":"3"}

{"ref":"F2","slot":"principles","severity":"Minor","status":"open","reproducer":"none — prose","note":"second"}
`
	if err := os.WriteFile(file, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), routedDeps(),
		[]string{"record", "finding", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "-change", "kan-918", "-from", file},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("record finding -from exit code = %d, want 0; stderr:\n%s", code, stderr.String())
	}
	if len(posted) != 2 || posted[0].Ref != "F1" || posted[1].Ref != "F2" {
		t.Fatalf("posted = %+v, want F1 then F2", posted)
	}
	if got := posted[0]; got.Round != 1 || got.TaskID != "3" || got.DispatchSeq == nil || *got.DispatchSeq != 4 ||
		got.Note != "tab\there \"q\" ${7:+-task $7}" {
		t.Errorf("F1 = %+v, want round 1, task 3, dispatch-seq 4 and the note byte for byte", got)
	}
	if got := posted[1]; got.Round != 0 || got.TaskID != "" {
		t.Errorf("F2 = %+v, want round 0 and no task", got)
	}
	if warn := stderr.String(); strings.Count(warn, "\n") != 1 || !strings.Contains(warn, "warning: no single dispatch raised F2") || strings.Contains(warn, "F1") {
		t.Errorf("stderr = %q, want one warning line naming F2 alone as unlinked", warn)
	}

	if err := os.WriteFile(file, []byte(`{"ref":"F3","slot":"primary","severity":"Minor","status":"open","reproducer":"none — x","note":"ok"}`+"\n{not json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	code = run(context.Background(), routedDeps(),
		[]string{"record", "finding", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "-change", "kan-918", "-from=" + file},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), file+":2:") {
		t.Errorf("malformed line 2: exit %d, stderr %q; want 2 naming %s:2", code, stderr.String(), file)
	}
	if len(posted) != 3 || posted[2].Ref != "F3" {
		t.Errorf("posted = %+v, want line 1 (F3) recorded before line 2 stopped the run", posted)
	}

	// A null reads as a missing key; a non-scalar value is refused.
	if err := os.WriteFile(file, []byte(`{"ref":"F4","slot":"primary","severity":"Minor","status":"open","reproducer":"none — x","note":"n","task":null}`+"\n"+`{"ref":"F5","slot":"primary","severity":"Minor","status":"open","reproducer":"none — x","note":["a"]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	code = run(context.Background(), routedDeps(),
		[]string{"record", "finding", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "-change", "kan-918", "-from", file},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), file+":2:") {
		t.Errorf("non-scalar line 2: exit %d, stderr %q; want 2 naming %s:2", code, stderr.String(), file)
	}
	if len(posted) != 4 || posted[3].Ref != "F4" || posted[3].TaskID != "" {
		t.Errorf("posted = %+v, want F4 recorded with no task and F5 refused", posted)
	}

	// A flag value that is the bare word `from` is not the -from flag.
	stderr.Reset()
	code = run(context.Background(), routedDeps(),
		[]string{"record", "finding", "-addr", srv.URL, "-timeout", "500ms", "-C", repo, "-change", "kan-918",
			"-note", "from", "-ref", "F6", "-slot", "primary", "-severity", "Minor", "-status", "open", "-reproducer", "none — x"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 0 || len(posted) != 5 || posted[4].Note != "from" {
		t.Errorf("-note from: exit %d, stderr %q, posted %+v; want F6 recorded with note \"from\"", code, stderr.String(), posted)
	}
}

// dispatchCall runs one `flow record dispatch <verb>` against a fake daemon
// and returns its exit code, stderr and how many requests the daemon saw.
func dispatchCall(t *testing.T, env testEnv, verb string, extra ...string) (int, string, int) {
	t.Helper()
	repo := recordRepo(t, "kan-327")
	env["FLOW_STATE_DIR"] = t.TempDir()

	requests := 0
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":7,"seq":1,"role":"visual-verifier","model":"opus","startedAt":"2026-01-02T03:04:05Z","endedAt":"2026-01-02T03:44:05Z"}`))
	}))

	args := []string{"record", "dispatch", verb, "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
		"-change", "kan-327", "-session-token", "mf-record-key-shape"}
	if verb == "begin" {
		args = append(args, "-role", "visual-verifier", "-model", "opus", "-effort", "default")
	}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), routedDeps(), append(args, extra...), env.get, strings.NewReader(""), &stdout, &stderr)
	return code, stderr.String(), requests
}

// TestRecordDispatchRefusesAnInventedAgentID pins kan-1009's unmeasured
// rows: a dispatch label passed as -agent-id blocks the daemon's stamp, so
// begin and end refuse anything but a harness id, inline or none.
func TestRecordDispatchRefusesAnInventedAgentID(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	for _, c := range []struct{ verb, id string }{{"begin", "task-11"}, {"end", "visual-verify"}} {
		code, stderr, requests := dispatchCall(t, env, c.verb, "-key", "verify-gymie", "-agent-id", c.id)
		if code != 2 || !strings.Contains(stderr, fmt.Sprintf("%q", c.id)) || !strings.Contains(stderr, "omit -agent-id") || requests != 0 {
			t.Errorf("%s -agent-id %s: exit %d, %d requests, stderr %q; want exit 2, 0 requests, the value named and omit -agent-id", c.verb, c.id, code, requests, stderr)
		}
	}
	for _, id := range []string{"a30f48a5e14b11392", "inline", "none"} {
		if code, stderr, _ := dispatchCall(t, env, "begin", "-key", "verify-gymie", "-agent-id", id); code != 0 {
			t.Errorf("begin -agent-id %s: exit %d, stderr %q; want 0", id, code, stderr)
		}
	}
}

// A landed change -- its worktree removed by cleanup, no checkout carrying
// it -- is still this repository's change while flowd holds its record.
func TestRequireChangeCheckoutAcceptsALandedChange(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/kan-7") {
			_, _ = w.Write([]byte(`{"state":"FINISHED"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	if requireChangeCheckout(context.Background(), routedDeps(), srv.URL, time.Second, repo, "kan-7", io.Discard) != 0 {
		t.Error("a landed change flowd holds a record of refused")
	}
	if requireChangeCheckout(context.Background(), routedDeps(), srv.URL, time.Second, repo, "kan-8", io.Discard) == 0 {
		t.Error("a change neither a checkout nor flowd carries accepted")
	}
}

// With no checkout carrying the change and flowd unreachable, the record
// lookup could not answer: that is the flowd-unreachable line and exit 1,
// not a refusal naming the wrong repository.
func TestRequireChangeCheckoutReportsAnUnreachableFlowd(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	code := requireChangeCheckout(context.Background(), routedDeps(), deadPortAddr(t), 300*time.Millisecond, gitRepo(t), "kan-11", &stderr)
	if code != 1 || !strings.HasPrefix(stderr.String(), "⛔ flow: flowd unreachable") || countLines(stderr.String()) != 1 {
		t.Errorf("code %d, stderr %q; want 1 and exactly the flowd-unreachable line", code, stderr.String())
	}
}

// A creating /flow run records its brainstorming dispatches before spectre new
// has made spectre/changes/<change>: its worktree on branch spectre/<change>
// already carries the change.
func TestRequireChangeCheckoutAcceptsTheChangeBranch(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	repoOf(t, repo).addWorktree(t, filepath.Join(t.TempDir(), "wt"), "spectre/kan-9")
	if requireChangeCheckout(context.Background(), routedDeps(), deadPortAddr(t), 300*time.Millisecond, repo, "kan-9", io.Discard) != 0 {
		t.Error("a worktree on spectre/kan-9 refused")
	}
	if requireChangeCheckout(context.Background(), routedDeps(), deadPortAddr(t), 300*time.Millisecond, repo, "kan-10", io.Discard) == 0 {
		t.Error("a change no worktree carries accepted")
	}
}

// recordServer serves *record on GET, records each POST body and answers it
// as a written dispatch (kan-1044 self-review, F1-b).
func recordServer(t *testing.T, record *string) (*inProc, *[]map[string]any) {
	t.Helper()
	var bodies []map[string]any
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/decisions") {
			_, _ = w.Write([]byte("[]"))
			return
		}
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/stage-runs") {
			_, _ = w.Write([]byte(`{"stageRuns":[{"startedAt":"2026-01-01T00:00:00Z"}]}`))
			return
		}
		if r.Method == http.MethodGet {
			if *record == "" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(*record))
			return
		}
		raw, _ := readAll(r)
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		bodies = append(bodies, b)
		if !strings.HasSuffix(r.URL.Path, "/end") {
			w.WriteHeader(http.StatusCreated) // a begin answers 201, as the store's does
		}
		_, _ = w.Write([]byte(`{"id":7,"seq":1,"role":"implementer","model":"opus"}`))
	}))
	return srv, &bodies
}

// TestRecordDispatchEndInlineDerivesItsStart pins kan-1044 self-review F1-b:
// a completed end of an inline task implementer row with -commit sends the
// start the back-fill would derive; a subagent row sends none.
func TestRecordDispatchEndInlineDerivesItsStart(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env["CLAUDE_CODE_SESSION_ID"] = ""
	repo := recordRepo(t, "kan-258")
	fixtureCommit(t, repo, "2026-10-21T11:02:00Z")
	sha := fixtureCommit(t, repo, "2026-10-21T11:10:31Z")
	reviewer := `,{"key":"task-8-reviewer","agentId":"a2","role":"reviewer","outcome":"completed","startedAt":"2026-10-21T11:02:00Z","endedAt":"2026-10-21T11:06:00Z"}`
	for _, tc := range []struct{ name, agent, other, want string }{
		{"inline", "inline", "", "2026-10-21T11:02:00Z"},
		{"subagent", "a1", "", ""},
		{"inline after a reviewer", "inline", reviewer, "2026-10-21T11:06:00Z"},
	} {
		record := `{"change":"kan-258","dispatches":[{"key":"task-9-implementer","agentId":"` + tc.agent +
			`","role":"implementer","sessionToken":"mf-end-derive","startedAt":"2026-10-21T11:10:25Z"}` + tc.other + `]}`
		srv, bodies := recordServer(t, &record)
		args := []string{"record", "dispatch", "end", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-change", "kan-258", "-key", "task-9-implementer", "-session-token", "mf-end-derive",
			"-outcome", "completed", "-commit", sha}
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), routedDeps(), args, env.get, strings.NewReader(""), &stdout, &stderr); code != 0 {
			t.Fatalf("%s: exit %d; stderr:\n%s", tc.name, code, stderr.String())
		}
		got, _ := (*bodies)[0]["startedAt"].(string)
		if len(*bodies) != 1 || got != tc.want {
			t.Errorf("%s: bodies = %v, want startedAt %q", tc.name, *bodies, tc.want)
		}
	}
}

// TestRecordDispatchBeginPrintsTheLaunchLines pins decision
// sr3-begin-prints-launch-lines: a live begin prints, after its recorded:
// line, the row's description opening and, where the row decides it, its
// Role line; a back-fill and an inline row print only the recorded: line.
func TestRecordDispatchBeginPrintsTheLaunchLines(t *testing.T) {
	t.Parallel()
	repo := recordRepo(t, "kan-258", "kan-259")
	env := newTestEnv(t)
	plan := "# plan\n\n- [ ] 1. one\n- [ ] 2. two\n  - [ ] 3. nested step, not a task\n- [ ] 3. three\n"
	if err := os.WriteFile(filepath.Join(repo, "spectre", "changes", "kan-258", "tasks.md"), []byte(plan), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":1,"seq":7}`))
	}))
	begin := func(change, role, key string, extra ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		argv := append([]string{"record", "dispatch", "begin", "-effort", "default", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
			"-change", change, "-role", role, "-model", "opus", "-key", key,
			"-session-token", "mf-record-launch-lines"}, extra...)
		code := run(context.Background(), routedDeps(), argv, env.get, strings.NewReader(""), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	for _, c := range []struct {
		change, role, key string
		extra             []string
		want              string
	}{
		{"kan-258", "implementer", "task-2-implementer", nil, "recorded: dispatch 7\ndescription: Task 2/3\nRole: implementer\n"},
		{"kan-258", "reviewer", "task-1+3-reviewer", nil, "recorded: dispatch 7\ndescription: task-1+3-reviewer\n"},
		{"kan-258", "reviewer", "task-1-reviewer-fix-1", nil, "recorded: dispatch 7\ndescription: task-1-reviewer-fix-1\n"},
		{"kan-258", "panel-fix", "task-1-implementer-fix-1", nil, "recorded: dispatch 7\ndescription: Task 1/3\nRole: panel-fix\n"},
		{"kan-258", "panel-fix", "task-1-implementer-recommit-1", nil, "recorded: dispatch 7\ndescription: Task 1/3\nRole: panel-fix\n"},
		{"kan-259", "reviewer", "panel-2-primary", []string{"-slot", "primary"}, "recorded: dispatch 7\ndescription: panel-2-primary\n"},
		{"kan-258", "panel-fix", "panel-fix-3", nil, "recorded: dispatch 7\ndescription: panel-fix-3\nRole: panel-fix\n"},
		{"kan-258", "panel-fix", "panel-2-minor-fix", nil, "recorded: dispatch 7\ndescription: panel-2-minor-fix\nRole: minor-fix\n"},
		{"kan-258", "reviewer", "fix-2-review", nil, "recorded: dispatch 7\ndescription: fix-2-review\nRole: panel-reviewer\n"},
		{"kan-258", "implementer", "fix-2-implementer", nil, "recorded: dispatch 7\ndescription: fix-2-implementer\nRole: implementer\n"},
		{"kan-258", "planner", "plan-short-2", nil, "recorded: dispatch 7\ndescription: plan-short-2\n"},
		{"kan-258", "visual-verifier", "visual-verify-2", []string{"-diff-base", "abc123"}, "recorded: dispatch 7\ndescription: visual-verify-2\nRole: visual-verifier\n"},
		{"kan-258", "implementer", "task-1-implementer", []string{"-started-at", "2026-10-30T09:00:00Z"}, "recorded: dispatch 7\n"},
		{"kan-259", "implementer", "task-1-implementer", nil, "recorded: dispatch 7\nRole: implementer\n"},
	} {
		code, stdout, stderr := begin(c.change, c.role, c.key, c.extra...)
		if code != 0 {
			t.Errorf("-key %s: exit %d, want 0; stderr:\n%s", c.key, code, stderr)
			continue
		}
		if stdout != c.want {
			t.Errorf("-key %s: stdout = %q, want %q", c.key, stdout, c.want)
		}
	}
}

// TestRecordRefusesARoundBeyondTheNext pins kan-1088 self-review F3: after
// round 0, pass, finding and mutation refuse -round 7 and name the allowed
// maximum, 1, while round 0 on a run with no rounds is accepted.
func TestRecordRefusesARoundBeyondTheNext(t *testing.T) {
	t.Parallel()
	repo := recordRepo(t, "kan-258")
	env := newTestEnv(t)
	if err := os.WriteFile(filepath.Join(repo, "render.go"), []byte("package x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	record := `{"change":"kan-258"}`
	posts := 0
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/records/") {
			_, _ = w.Write([]byte(record))
			return
		}
		posts++
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":1,"round":0}`))
	}))
	base := []string{"-addr", srv.URL, "-timeout", "500ms", "-C", repo, "-change", "kan-258"}
	cmds := map[string][]string{
		"pass":    {"-note", "not re-run — nothing new"},
		"finding": {"-ref", "F1", "-slot", "primary", "-severity", "Minor", "-status", "open", "-reproducer", "none — prose", "-note", "a finding"},
	}
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), routedDeps(), append(append([]string{"record", "pass"}, base...), append(cmds["pass"], "-round", "0")...), env.get, strings.NewReader(""), &stdout, &stderr); code != 0 || posts != 1 {
		t.Fatalf("round 0 on an empty run: exit %d, posts %d; want 0 and one (stderr %q)", code, posts, stderr.String())
	}
	record = `{"change":"kan-258","passes":[{"id":1,"round":0,"note":"not re-run"}]}`
	for kind, flags := range cmds {
		stderr.Reset()
		code := run(context.Background(), routedDeps(), append(append([]string{"record", kind}, base...), append(flags, "-round", "7")...), env.get, strings.NewReader(""), &stdout, &stderr)
		if code != 2 || posts != 1 {
			t.Errorf("%s -round 7: exit %d, posts %d; want 2 and no new write (stderr %q)", kind, code, posts, stderr.String())
		}
		if !strings.Contains(stderr.String(), "allows now is 1") {
			t.Errorf("%s -round 7: stderr %q names no allowed maximum 1", kind, stderr.String())
		}
	}
}

// TestRecordDispatchBeginWritesNoPassRow: the record renders a round's
// `dispatched:` line from its panel dispatch rows, so no begin -- a panel
// slot's included -- writes a pass row restating it.
func TestRecordDispatchBeginWritesNoPassRow(t *testing.T) {
	t.Parallel()
	repo := recordRepo(t, "kan-258")
	env := newTestEnv(t)
	begin := func(t *testing.T, refuse bool, args ...string) (int, string, []records.Pass) {
		t.Helper()
		var passes []records.Pass
		srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/decisions"):
				_, _ = w.Write([]byte("[]"))
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/stage-runs"):
				_, _ = w.Write([]byte(`{"stageRuns":[{"startedAt":"2026-01-01T00:00:00Z"}]}`))
			case r.Method == http.MethodGet:
				_, _ = w.Write([]byte(`{"dispatches":[{"seq":1,"key":"panel-3-merger","role":"merger","model":"opus","outcome":"completed","startedAt":"2026-01-02T03:04:05Z","endedAt":"2026-01-02T03:05:05Z"}]}`))
			case strings.HasSuffix(r.URL.Path, "/passes"):
				var p records.Pass
				if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
					t.Errorf("decode pass: %v", err)
				}
				passes = append(passes, p)
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":9}`))
			case refuse:
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"refused"}`))
			default:
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":1,"seq":1}`))
			}
		}))
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), routedDeps(), append([]string{"record", "dispatch", "begin", "-agent-id", "none", "-addr", srv.URL, "-timeout", "2s", "-C", repo,
			"-change", "kan-258", "-session-token", "mf-record-pass-row"}, args...), env.get, strings.NewReader(""), &stdout, &stderr)
		return code, stdout.String() + stderr.String(), passes
	}
	panel := []string{"-role", "reviewer", "-slot", "primary", "-model", "sonnet", "-effort", "low", "-diff-base", "a515c200", "-key", "panel-4-primary"}
	code, out, passes := begin(t, false, panel...)
	if code != 0 || len(passes) != 0 || strings.Contains(out, "recorded: pass") {
		t.Fatalf("panel begin: exit %d, passes %+v; output:\n%s", code, passes, out)
	}
	if code, out, passes := begin(t, true, panel...); code == 0 || len(passes) != 0 {
		t.Errorf("refused begin: exit %d, passes %+v; output:\n%s", code, passes, out)
	}
	if code, out, passes := begin(t, false, "-role", "implementer", "-model", "opus", "-effort", "low", "-task", "1", "-key", "task-1-implementer"); code != 0 || len(passes) != 0 {
		t.Errorf("implementer begin: exit %d, passes %+v; output:\n%s", code, passes, out)
	}
}

// TestRecordDispatchAdmitsFirstReviewAfterPlanningPassRows pins decision
// merger-gate-needs-a-reviewer-round: a round holding only planning pass rows
// and no reviewer dispatch has nothing for a merger to read, so the first
// panel round after it begins.
func TestRecordDispatchAdmitsFirstReviewAfterPlanningPassRows(t *testing.T) {
	t.Parallel()
	repo := recordRepo(t, "kan-258")
	env := newTestEnv(t)
	posts := 0
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/records/") {
			_, _ = w.Write([]byte(`{"change":"kan-258","passes":[{"round":0,"note":"auto-resolved: x"}],"dispatches":[]}`))
			return
		}
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/dispatches") {
			posts++
		}
		w.WriteHeader(http.StatusCreated) // a begin answers 201, as the store's does
		_, _ = w.Write([]byte(`{"id":7,"seq":1,"role":"reviewer","model":"opus"}`))
	}))
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), routedDeps(), []string{"record", "dispatch", "begin", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
		"-change", "kan-258", "-role", "reviewer", "-model", "opus", "-key", "panel-1-primary", "-slot", "primary",
		"-session-token", "mf-record-merger", "-effort", "default"}, env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 0 || posts != 1 {
		t.Errorf("exit %d, dispatch posts %d; want 0 and 1; stderr:\n%s", code, posts, stderr.String())
	}
}

// TestRecordFindingRefusesALineBeyondItsFile pins decision
// location-line-checked-at-record: a -location whose first line is past
// its file's last line in every worktree holding it is refused, nothing
// posted; a path no worktree holds is admitted as before.
func TestRecordFindingRefusesALineBeyondItsFile(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	env := newTestEnv(t)
	p := filepath.Join(repo, "stats/internal/guard/readygroups.go")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(strings.Repeat("x\n", 281)), 0o644); err != nil {
		t.Fatal(err)
	}

	record := func(t *testing.T, args ...string) (int, string, int) {
		t.Helper()
		posts := 0
		srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"worktrees":{}}`))
				return
			}
			posts++
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"ref":"F1","round":0,"slot":"mutation","severity":"major","note":"n","status":"open"}`))
		}))
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), routedDeps(),
			append([]string{"record", "finding", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
				"-change", "kan-258", "-round", "0", "-slot", "mutation", "-severity", "major",
				"-status", "open", "-reproducer", "scripts/x.sh", "-note", "n"}, args...),
			env.get, strings.NewReader(""), &stdout, &stderr)
		return code, stderr.String(), posts
	}

	t.Run("a line past the file's end is refused", func(t *testing.T) {
		code, stderr, posts := record(t, "-ref", "F1", "-location", "stats/internal/guard/readygroups.go:708")
		if code != 2 || posts != 0 {
			t.Fatalf("exit %d, posts %d; want 2, 0; stderr:\n%s", code, posts, stderr)
		}
		for _, want := range []string{"stats/internal/guard/readygroups.go", "708", "281"} {
			if !strings.Contains(stderr, want) {
				t.Errorf("stderr does not name %q:\n%s", want, stderr)
			}
		}
	})
	for _, loc := range []string{"stats/internal/guard/readygroups.go:281", "stats/internal/guard/readygroups.go:200-708", "gone/Missing.go:9999"} {
		t.Run("admits "+loc, func(t *testing.T) {
			if code, stderr, posts := record(t, "-ref", "F1", "-location", loc); code != 0 || posts != 1 {
				t.Fatalf("exit %d, posts %d; want 0, 1; stderr:\n%s", code, posts, stderr)
			}
		})
	}
	t.Run("-from is refused the same way", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "findings-0.jsonl")
		if err := os.WriteFile(file, []byte(`{"ref":"F1","location":"stats/internal/guard/readygroups.go:708"}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if code, stderr, posts := record(t, "-from", file); code != 2 || posts != 0 {
			t.Fatalf("exit %d, posts %d; want 2, 0; stderr:\n%s", code, posts, stderr)
		}
	})
}

// changeWorktree is a repository checked out on branch name and carrying
// .superpowers/sdd/<name>/ -- a change's worktree, as inferChange reads it.
func changeWorktree(t *testing.T, name string) string {
	t.Helper()
	repo := gitRepo(t)
	repoOf(t, repo).checkout(repo, name)
	if err := os.MkdirAll(filepath.Join(repo, ".superpowers", "sdd", name), 0o755); err != nil {
		t.Fatal(err)
	}
	return repo
}

func TestInferChange(t *testing.T) {
	t.Parallel()
	wt := changeWorktree(t, "kan-7")
	sub := filepath.Join(wt, ".superpowers", "sdd", "kan-7")
	if got := inferChange(routedDeps(), sub); got != "kan-7" {
		t.Errorf("inferChange(routedDeps(), worktree subdir) = %q, want kan-7", got)
	}
	// A branch whose checkout carries no change directory names no change:
	// the main checkout on its base branch.
	if got := inferChange(routedDeps(), gitRepo(t)); got != "" {
		t.Errorf("inferChange(routedDeps(), main checkout) = %q, want empty", got)
	}
	// A /flow change's branch carries the spectre/ prefix.
	sp := gitRepo(t)
	repoOf(t, sp).checkout(sp, "spectre/kan-8")
	if err := os.MkdirAll(filepath.Join(sp, "spectre", "changes", "kan-8"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := inferChange(routedDeps(), sp); got != "kan-8" {
		t.Errorf("inferChange(routedDeps(), spectre branch) = %q, want kan-8", got)
	}
}

// A parallel executor's worktree is on <name>-r<n> and carries the change's
// .superpowers/sdd/<name>/; a branch merely shaped like it, with no such
// directory, names no change.
func TestInferChangeExecutorBranch(t *testing.T) {
	t.Parallel()
	wt := changeWorktree(t, "kan-9")
	repoOf(t, wt).checkout(wt, "kan-9-r2")
	if got := inferChange(routedDeps(), wt); got != "kan-9" {
		t.Errorf("inferChange(routedDeps(), kan-9-r2 worktree) = %q, want kan-9", got)
	}
	bare := gitRepo(t)
	repoOf(t, bare).checkout(bare, "foo-r2")
	if got := inferChange(routedDeps(), bare); got != "" {
		t.Errorf("inferChange(routedDeps(), foo-r2, no change dir) = %q, want empty", got)
	}
}

func TestResolveHarnessUnderClaudeCode(t *testing.T) {
	t.Parallel()
	env := testEnv{"FLOW_HARNESS": "", "CLAUDECODE": "1"}
	if got := resolveHarness("", env.get); got != "claude-code" {
		t.Errorf("resolveHarness under CLAUDECODE=1 = %q, want claude-code", got)
	}
	if got := resolveHarness("codex", env.get); got != "codex" {
		t.Errorf("explicit -harness = %q, want codex", got)
	}
	env["CLAUDECODE"] = ""
	if got := resolveHarness("", env.get); got != defaultHarness {
		t.Errorf("resolveHarness outside a harness = %q, want %q", got, defaultHarness)
	}
}

// sessionStore records every begin/record body it is sent.
type sessionStore struct {
	mu     sync.Mutex
	bodies []map[string]any
}

func (s *sessionStore) server(t *testing.T) *inProc {
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		body["path"] = r.URL.Path
		s.bodies = append(s.bodies, body)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"stageRunId":1,"attempt":1,"id":7,"seq":1,"role":"implementer","model":"sonnet"}`))
	}))
	return srv
}

// A begin naming no change or harness, run inside a change's worktree
// under Claude Code, carries the worktree's change and claude-code; every
// explicit flag still wins.
func TestStageBeginInfersChangeAndHarness(t *testing.T) {
	t.Parallel()
	wt := changeWorktree(t, "kan-9")
	env := newTestEnv(t)
	env["FLOW_HARNESS"], env["CLAUDECODE"] = "", "1"
	st := &sessionStore{}
	srv := st.server(t)

	begin := func(extra ...string) map[string]any {
		t.Helper()
		var stdout, stderr bytes.Buffer
		args := append([]string{"stage", "begin", "-addr", srv.URL, "-timeout", "500ms", "-C", wt,
			"-command", "/flow", "-stage", "flow.implement", "-session-token", "mf-k9"}, extra...)
		if code := run(context.Background(), routedDeps(), args, env.get, strings.NewReader(""), &stdout, &stderr); code != 0 {
			t.Fatalf("exit %d; stderr:\n%s", code, stderr.String())
		}
		return st.bodies[len(st.bodies)-1]
	}

	if got := begin(); got["changeName"] != "kan-9" || got["harness"] != "claude-code" {
		t.Errorf("inferred begin = change %v harness %v, want kan-9, claude-code", got["changeName"], got["harness"])
	}
	if got := begin("-harness", "codex", "other"); got["changeName"] != "other" || got["harness"] != "codex" {
		t.Errorf("explicit begin = change %v harness %v, want other, codex", got["changeName"], got["harness"])
	}
}

// Outside a change's worktree, with no change named, begin is a usage error.
func TestStageBeginWithoutChangeOutsideWorktreeIsRefused(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), routedDeps(), []string{"stage", "begin", "-addr", deadPortAddr(t), "-timeout", "300ms", "-C", gitRepo(t),
		"-command", "/flow", "-stage", "flow.implement"}, env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit %d, want 2; stderr:\n%s", code, stderr.String())
	}
}

// A dispatch end naming no -change, inside the change's worktree, closes the
// row of the worktree's change.
func TestRecordDispatchEndInfersChange(t *testing.T) {
	t.Parallel()
	wt := changeWorktree(t, "kan-10")
	env := newTestEnv(t)
	st := &sessionStore{}
	srv := st.server(t)
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), routedDeps(), []string{"record", "dispatch", "end", "-addr", srv.URL, "-timeout", "500ms", "-C", wt,
		"-key", "impl-1", "-session-token", "mf-kan10-tok", "-outcome", "completed"}, env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d; stderr:\n%s", code, stderr.String())
	}
	got := st.bodies[len(st.bodies)-1]
	if !strings.Contains(got["path"].(string), "/kan-10/") || got["sessionToken"] != "mf-kan10-tok" {
		t.Errorf("dispatch end = path %v token %v, want the kan-10 route and mf-kan10-tok", got["path"], got["sessionToken"])
	}
}

// The session token is the calling agent's: with no -session-token, a
// dispatch end under Claude Code carries cc-<session>-<agent>, a subagent's
// call (here named outright by -caller-agent) its own,
// the main thread's "main" -- so an executor's marks never supersede its
// coordinator's. With no harness session it is still required.
func TestRecordDispatchEndInfersCallerToken(t *testing.T) {
	t.Parallel()
	wt := changeWorktree(t, "kan-11")
	st := &sessionStore{}
	srv := st.server(t)
	end := func(env testEnv, lead ...string) (int, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		args := append(lead, "record", "dispatch", "end", "-addr", srv.URL, "-timeout", "500ms", "-C", wt,
			"-key", "impl-1", "-outcome", "completed")
		code := run(context.Background(), routedDeps(), args, env.get, strings.NewReader(""), &stdout, &stderr)
		return code, stderr.String()
	}
	env := newTestEnv(t)
	env["CLAUDE_CODE_SESSION_ID"] = "s-11"
	if code, errs := end(env); code != 0 || st.bodies[len(st.bodies)-1]["sessionToken"] != "cc-s-11-main" {
		t.Fatalf("main thread: exit %d token %v, want cc-s-11-main; stderr:\n%s", code, st.bodies[len(st.bodies)-1]["sessionToken"], errs)
	}
	if code, errs := end(env, "-caller-agent", "a7"); code != 0 || st.bodies[len(st.bodies)-1]["sessionToken"] != "cc-s-11-a7" {
		t.Fatalf("subagent: exit %d token %v, want cc-s-11-a7; stderr:\n%s", code, st.bodies[len(st.bodies)-1]["sessionToken"], errs)
	}
	if code, errs := end(newTestEnv(t)); code != 2 || !strings.Contains(errs, "-session-token") {
		t.Fatalf("no session: exit %d, want 2 naming -session-token; stderr:\n%s", code, errs)
	}
}

// A stage begin with no -session-token under Claude Code carries the calling
// agent's token, not a per-mark one, so its next begin supersedes its own run.
func TestStageBeginInfersCallerToken(t *testing.T) {
	t.Parallel()
	wt := changeWorktree(t, "kan-13")
	env := newTestEnv(t)
	env["CLAUDE_CODE_SESSION_ID"] = "s-13"
	st := &sessionStore{}
	srv := st.server(t)
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), routedDeps(), []string{"-caller-agent", "b2", "stage", "begin", "-addr", srv.URL, "-timeout", "500ms", "-C", wt,
		"-command", "/flow", "-stage", "flow.implement"}, env.get, strings.NewReader(""), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d; stderr:\n%s", code, stderr.String())
	}
	if got := st.bodies[len(st.bodies)-1]["sessionToken"]; got != "cc-s-13-b2" {
		t.Errorf("token = %v, want cc-s-13-b2", got)
	}
}

// interactive land takes its change from the worktree: past the usage check
// it refuses the dirty tree (exit 1), never the missing -change (exit 2).
func TestInteractiveLandInfersChange(t *testing.T) {
	t.Parallel()
	wt := changeWorktree(t, "kan-12")
	repoOf(t, wt).on(wt, "?? dirty\n", "status", "--porcelain", "--untracked-files=all")
	env := newTestEnv(t)
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), routedDeps(), []string{"interactive", "land", "-addr", deadPortAddr(t), "-C", wt, "-n", "1"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "not clean") {
		t.Fatalf("exit %d, want 1 refusing the dirty tree; stderr:\n%s", code, stderr.String())
	}
	stderr.Reset()
	code = run(context.Background(), routedDeps(), []string{"interactive", "land", "-addr", deadPortAddr(t), "-C", gitRepo(t), "-n", "1"},
		env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 2 {
		t.Fatalf("outside a change worktree: exit %d, want 2; stderr:\n%s", code, stderr.String())
	}
}

// A record naming no -change outside a change's worktree is a usage error,
// and never reaches the store.
func TestRecordWithoutChangeOutsideWorktreeIsRefused(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	st := &sessionStore{}
	srv := st.server(t)
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), routedDeps(), []string{"record", "request", "begin", "-addr", srv.URL, "-timeout", "300ms", "-C", gitRepo(t),
		"-n", "1", "-title", "t"}, env.get, strings.NewReader(""), &stdout, &stderr)
	if code != 2 || len(st.bodies) != 0 {
		t.Fatalf("exit %d, %d writes, want 2 and none; stderr:\n%s", code, len(st.bodies), stderr.String())
	}
}

// TestLaunchRoleIDFixKeysAreAnchored pins the fix-key regex anchors: only a
// fix's own fix-<k>-review / fix-<k>-implementer key maps to a role, never a
// key that merely contains one (pipeline-fix-2-review).
func TestLaunchRoleIDFixKeysAreAnchored(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ role, key, want string }{
		{"reviewer", "fix-2-review", "panel-reviewer"},
		{"reviewer", "pipeline-fix-2-review", ""},
		{"reviewer", "fix-2-reviewer", ""},
		{"implementer", "fix-2-implementer", "implementer"},
		{"implementer", "pipeline-fix-2-implementer", ""},
		{"implementer", "fix-2-implementer-x", ""},
	} {
		if got := launchRoleID(c.role, c.key); got != c.want {
			t.Errorf("launchRoleID(%q, %q) = %q, want %q", c.role, c.key, got, c.want)
		}
	}
}

// TestRecordFindingAndStatusValidateBeforeTheStore pins the write-time
// validation `record finding` and `record status` share, one case per rule:
// a refused input exits 2 before the store is contacted -- were it checked
// after, the fallback would swallow the caller's own mistake as if it were a
// store outage -- naming what it accepts; a well-formed one reaches the
// store.
//   - status: open, fixed, or withdrawn with a reason (whitespace-only is
//     none); a reproducer of any shape, or none, is not checked.
//   - category (F10, review panel round 0): only on a deferral, and a known
//     word.
//   - a deferral beside any severity but Minor, either case (KAN-508's F5).
//   - -ref, -supersedes, -regression-of are F<positive int> (kan-964 stored
//     two rows keyed by commit shas, a shape only `flow self-review finding`
//     takes).
func TestRecordFindingAndStatusValidateBeforeTheStore(t *testing.T) {
	t.Parallel()
	repo := recordRepo(t, "kan-258")
	env := newTestEnv(t)
	var mu sync.Mutex
	contacted := 0
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		contacted++
		mu.Unlock()
		if r.Method == http.MethodPatch {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ref":"F1","round":0,"slot":"principles","severity":"major","note":"n","status":"open"}`))
	}))
	// finding is a well-formed `record finding` with set overriding flags.
	finding := func(set ...string) []string {
		flags := map[string]string{"-ref": "F1", "-round": "0", "-slot": "principles", "-severity": "major",
			"-status": "open", "-reproducer": "scripts/x.sh", "-note": "the note"}
		order := []string{"-ref", "-round", "-slot", "-severity", "-status", "-reproducer", "-note"}
		for i := 0; i+1 < len(set); i += 2 {
			if _, ok := flags[set[i]]; !ok {
				order = append(order, set[i])
			}
			flags[set[i]] = set[i+1]
		}
		args := []string{"record", "finding", "-change", "kan-258"}
		for _, f := range order {
			args = append(args, f, flags[f])
		}
		return args
	}
	status := func(set ...string) []string {
		return append([]string{"record", "status", "-change", "kan-258", "-ref", "F1"}, set...)
	}
	deferred := []string{"-status", "deferred cosmetic dead code", "-category", "cosmetic", "-reproducer", "none — wording only"}

	for _, c := range []struct {
		name   string
		args   []string
		reach  bool     // exit 0 having reached the store; else exit 2 before it
		naming []string // what a refusal's stderr names
	}{
		{"finding open with a command reproducer", finding(), true, nil},
		{"finding withdrawn with a reason and a none reproducer", finding("-status", "withdrawn duplicate of F1", "-reproducer", "none — duplicate"), true, nil},
		{"finding open with no reproducer", finding("-reproducer", ""), true, nil},
		{"finding with an unknown status", finding("-status", "in-review"), false, []string{"open", "fixed", "withdrawn"}},
		{"finding withdrawn with no reason", finding("-status", "withdrawn"), false, []string{"withdrawn"}},
		{"finding withdrawn with a blank reason", finding("-status", "withdrawn   "), false, []string{"withdrawn"}},
		{"status with an unknown status", status("-status", "in-review"), false, []string{"open", "fixed", "withdrawn"}},
		{"status withdrawn with no reason", status("-status", "withdrawn"), false, []string{"withdrawn"}},
		{"status withdrawn with a blank reason", status("-status", "withdrawn   "), false, []string{"withdrawn"}},
		{"status with a category on fixed", status("-status", "fixed", "-category", "cosmetic"), false, nil},
		{"status with an unknown category", status("-status", "deferred whatever", "-category", "nobody-heard-of-this"), false, nil},
		{"finding with a category on open", finding("-severity", "Minor", "-category", "doc-only"), false, nil},
		{"finding deferring a Critical", finding(append([]string{"-severity", "Critical"}, deferred...)...), false, nil},
		{"finding deferring an Important", finding(append([]string{"-severity", "Important"}, deferred...)...), false, nil},
		{"finding deferring a Minor", finding(append([]string{"-severity", "Minor"}, deferred...)...), true, nil},
		{"finding deferring a lowercase minor", finding(append([]string{"-severity", "minor"}, deferred...)...), true, nil},
		{"finding withdrawn with no space before the reason", finding("-status", "withdrawnfoo"), false, nil},
		{"status deferred with no reason", status("-status", "deferred   "), false, nil},
		{"status deferredfoo", status("-status", "deferredfoo"), false, nil},
		{"status deferred with a reason", status("-status", "deferred cosmetic, not worth a fix round"), true, nil},
		{"green withdrawal with no run", status("-status", "withdrawn already green at HEAD after the task-27 fix; no change needed"), false, []string{"exit"}},
		{"green withdrawal, the test passes", status("-status", "withdrawn the test passes at HEAD"), false, []string{"exit"}},
		{"green withdrawal with a failing run", status("-status", "withdrawn already green: go test ./internal/guard -run TestX, exit 1"), false, []string{"exit"}},
		{"green withdrawal with a passing run", status("-status", "withdrawn already green at HEAD: go test ./internal/guard -run TestX -count=1, exit 0"), true, nil},
		{"green withdrawal, exit spelled Exit 0", status("-status", "withdrawn already green: go test ./internal/guard -run TestX, Exit 0"), true, nil},
		{"withdrawn as a duplicate", status("-status", "withdrawn duplicate of F1"), true, nil},
		{"-ref a sha", finding("-ref", "d1650b7"), false, []string{"-ref ", "F<n>"}},
		{"-ref F0", finding("-ref", "F0"), false, []string{"-ref ", "F<n>"}},
		{"-ref F01", finding("-ref", "F01"), false, []string{"-ref ", "F<n>"}},
		{"-ref f3", finding("-ref", "f3"), false, []string{"-ref ", "F<n>"}},
		{"-ref F-1", finding("-ref", "F-1"), false, []string{"-ref ", "F<n>"}},
		{"-supersedes a sha", finding("-supersedes", "1e728c4"), false, []string{"-supersedes ", "F<n>"}},
		{"-regression-of a Jira key", finding("-regression-of", "KAN-9"), false, []string{"-regression-of ", "F<n>"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			mu.Lock()
			before := contacted
			mu.Unlock()
			args := append([]string{c.args[0], c.args[1], "-addr", srv.URL, "-timeout", "500ms", "-C", repo}, c.args[2:]...)
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), routedDeps(), args, env.get, strings.NewReader(""), &stdout, &stderr)
			mu.Lock()
			reached := contacted > before
			mu.Unlock()
			switch {
			case c.reach && (code != 0 || !reached):
				t.Fatalf("exit=%d reached=%v, want 0 having reached the store; stderr:\n%s", code, reached, stderr.String())
			case !c.reach && (code != 2 || reached):
				t.Fatalf("exit=%d reached=%v, want 2 before the store; stderr:\n%s", code, reached, stderr.String())
			}
			for _, w := range c.naming {
				if !strings.Contains(stderr.String(), w) {
					t.Errorf("stderr does not name %q:\n%s", w, stderr.String())
				}
			}
		})
	}
}

// TestRecordDispatchBeginChecksRoleAndTokenBeforeTheStore pins dispatch
// begin's role allowlist and session-token rule, one case per role kind:
//   - accepted, reaching the store: a roles-table role (whichever coarse name
//     the caller could have typed instead), runner and merger (folds a panel
//     round's reports, review-panel.md) here; planner (plan.md's design,
//     artifacts and plan steps, flow.document-fix); explorer (an Explore
//     subagent of flow.brainstorm, kan-1033); conductor (runs implement.md,
//     review-panel.md and verify.md).
//   - refused with exit 2 before the store, exactly as `stage begin` checks
//     its stage key -- were it checked after, the fallback would swallow the
//     caller's own mistake as a store outage: an unknown role, naming the
//     accepted ones; verifier (a lint or test run is no dispatch, a visual
//     verify records visual-verifier); a session token carrying a shell
//     substitution (it lands in every transcript as the same unexpanded
//     string, so the harvest binding it exists for would bind nothing).
func TestRecordDispatchBeginChecksRoleAndTokenBeforeTheStore(t *testing.T) {
	t.Parallel()
	repo := recordRepo(t, "kan-258")
	env := newTestEnv(t)
	var mu sync.Mutex
	writes := 0
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/policy" { // the roles table the role is checked against
			_, _ = w.Write([]byte(`{"runner":{"base":[],"optin":[]},"merger":{"base":[],"optin":[]}}`))
			return
		}
		mu.Lock()
		writes++
		mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":1,"seq":1}`))
	}))
	for _, c := range []struct {
		role, model, key, token string
		reach                   bool
		naming                  []string
	}{
		{"runner", "haiku", "runner-1", "mf-record-roles-table", true, nil},
		{"planner", "opus", "task-1-implementer", "mf-record-planner-role", true, nil},
		{"explorer", "sonnet", "explore-1", "mf-record-explorer-role", true, nil},
		{"merger", "sonnet", "panel-0-merger", "mf-record-merger-role", true, nil},
		{"conductor", "sonnet", "conductor", "mf-record-conductor-role", true, nil},
		{"architect", "opus", "task-1-implementer", "mf-record-unknown-role", false,
			[]string{"implementer", "reviewer", "panel-fix", "red-partner", "planner", "conductor"}},
		{"verifier", "sonnet", "task-1-implementer", "mf-record-verifier-role", false, nil},
		{"implementer", "opus", "task-1-implementer", "mf-$(date +%s)", false, []string{"command substitution"}},
	} {
		t.Run(c.role+" "+c.token, func(t *testing.T) {
			mu.Lock()
			before := writes
			mu.Unlock()
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), routedDeps(),
				[]string{"record", "dispatch", "begin", "-effort", "default", "-agent-id", "none", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
					"-change", "kan-258", "-role", c.role, "-model", c.model, "-key", c.key, "-session-token", c.token},
				env.get, strings.NewReader(""), &stdout, &stderr)
			mu.Lock()
			reached := writes > before
			mu.Unlock()
			switch {
			case c.reach && (code != 0 || !reached):
				t.Fatalf("exit=%d reached=%v, want 0 having reached the store; stderr:\n%s", code, reached, stderr.String())
			case !c.reach && (code != 2 || reached):
				t.Fatalf("exit=%d reached=%v, want 2 before the store; stderr:\n%s", code, reached, stderr.String())
			}
			for _, w := range c.naming {
				if !strings.Contains(stderr.String(), w) {
					t.Errorf("stderr does not name %q:\n%s", w, stderr.String())
				}
			}
		})
	}
}

// TestDispatchEndValidatesItsFlagsBeforeTheStore pins `record dispatch
// end`'s caller-mistake refusals, one case per rule: each exits 2 before the
// store is contacted, naming what it needs; its well-formed counterpart
// reaches the store, carrying what the wire is asserted to hold.
//   - -outcome is the closed set every contract names (free text such as
//     `done`, `approve` is refused); blocked needs a -cause, the prose
//     footnote this flag exists to retire, and a -cause rides only beside
//     blocked; -cause is environment, test-failure or missing-fixture (the
//     recordRoles/recordEfforts precedent); -cause-detail needs a -cause.
//   - -closes-loop is gone: an unknown flag.
//   - -tokens is key=value pairs of the known keys, each once and a
//     non-negative number; under Claude Code (CLAUDE_CODE_SESSION_ID set)
//     it is refused, since the harvester credits that row from the
//     transcript and a report would overwrite it.
//   - -commit is a full 40-hex sha; its committer time rides as commitAt,
//     so the store can refuse an inline row begun after it (kan-1003), and a
//     sha no worktree knows sends none.
//   - skipped is an outcome: run-verify-list ends an all-skipped run with
//     it, and a refusal would leave that row open.
func TestDispatchEndValidatesItsFlagsBeforeTheStore(t *testing.T) {
	t.Parallel()
	repo := recordRepo(t, "kan-510")
	known := fixtureCommit(t, repo, "2026-10-21T11:10:31Z")
	var mu sync.Mutex
	calls := 0        // every store call but a pass row
	var ends [][]byte // the dispatch end bodies
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/passes") { // a panel end's own pass row (kan-1086 self-review, F8)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":1}`))
			return
		}
		b, _ := readAll(r)
		mu.Lock()
		calls++
		if strings.HasSuffix(r.URL.Path, "/dispatches/end") {
			ends = append(ends, b)
		}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":7,"seq":1,"role":"visual-verifier","model":"sonnet","endedAt":"2026-01-02T03:44:05Z"}`))
	}))
	type tc struct {
		name   string
		args   []string
		claude bool           // CLAUDE_CODE_SESSION_ID set
		wire   map[string]any // nil: refused with exit 2 before the store
		naming []string
		absent []string // keys the wire must not carry
	}
	outcomes := "completed, clean, fix, blocked, aborted, fallback, timed-out"
	cases := []tc{
		{name: "blocked without a cause", args: []string{"-outcome", "blocked"}},
		{name: "an unknown cause", args: []string{"-outcome", "blocked", "-cause", "weather"}, naming: []string{"environment", "test-failure", "missing-fixture"}},
		{name: "a cause beside no outcome", args: []string{"-cause", "environment"}},
		{name: "blocked with a cause", args: []string{"-outcome", "blocked", "-cause", "environment"}, wire: map[string]any{"cause": "environment"}},
		{name: "a cause detail without a cause", args: []string{"-outcome", "completed", "-cause-detail", "/tmp/verify.log"}},
		{name: "a cause detail with a cause", args: []string{"-outcome", "blocked", "-cause", "test-failure", "-cause-detail", "/tmp/verify.log"},
			wire: map[string]any{"cause": "test-failure", "causeDetail": "/tmp/verify.log"}},
		{name: "-closes-loop", args: []string{"-outcome", "completed", "-closes-loop"}, naming: []string{"closes-loop"}},
		{name: "-tokens under Claude Code", args: []string{"-tokens", "input=1,output=2"}, claude: true, naming: []string{"-tokens", "CLAUDE_CODE_SESSION_ID"}},
		{name: "-tokens outside Claude Code", args: []string{"-tokens", "input=1,cache-read=2"}, wire: map[string]any{"tokens": map[string]any{"input": 1.0, "output": 0.0, "cache_read": 2.0, "cache_creation": 0.0}}},
		{name: "no optional flag", wire: map[string]any{"key": "visual-verify", "sessionToken": "ff-kan510-end-cause", "endedAt": "0001-01-01T00:00:00Z"},
			absent: []string{"agentId", "tokens", "diffBase", "commitSha", "outcome"}},
		{name: "-agent-id given", args: []string{"-agent-id", "a0123456789abcdef"}, wire: map[string]any{"agentId": "a0123456789abcdef"}},
		// "none" is the word for "the harness exposes no id"; it must reach the wire as an absent key, and an end that omits the flag must never clear an id begin recorded.
		{name: "-agent-id none", args: []string{"-agent-id", "none"}, wire: map[string]any{}, absent: []string{"agentId"}},
		{name: "-diff-base", args: []string{"-diff-base", "aa758b6a,79c0541d"}, wire: map[string]any{"diffBase": "aa758b6a,79c0541d"}},
		{name: "an abbreviated commit", args: []string{"-commit", "99153ab4"}, naming: []string{"40"}},
		{name: "an unknown full commit", args: []string{"-commit", "99153ab4" + strings.Repeat("0", 32)}, wire: map[string]any{}, absent: []string{"commitAt"}},
		{name: "a known commit", args: []string{"-commit", known, "-outcome", "completed"}, wire: map[string]any{"commitAt": "2026-10-21T11:10:31Z", "commitSha": known, "outcome": "completed"}},
	}
	for _, o := range []string{"completed", "timed-out", "aborted"} {
		cases = append(cases, tc{name: "a cause beside " + o, args: []string{"-outcome", o, "-cause", "environment"}})
	}
	for _, o := range []string{"done", "approve", "Completed"} {
		cases = append(cases, tc{name: "outcome " + o, args: []string{"-outcome", o}, naming: []string{outcomes}})
	}
	for _, o := range recordOutcomes {
		args := []string{"-outcome", o}
		if o == "blocked" {
			args = append(args, "-cause", "environment")
		}
		cases = append(cases, tc{name: "outcome " + o, args: args, wire: map[string]any{"outcome": o}})
	}
	for _, v := range []struct{ name, value string }{
		{"no equals sign", "input"},
		{"unknown key", "bandwidth=5"},
		{"duplicate key", "input=1,input=2"},
		{"negative", "input=-3"},
		{"not a number", "input=many"},
		{"missing value", "input="},
	} {
		cases = append(cases, tc{name: "-tokens " + v.name, args: []string{"-tokens", v.value}, naming: []string{"-tokens"}})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := newTestEnv(t)
			env["FLOW_STATE_DIR"] = t.TempDir()
			env["CLAUDE_CODE_SESSION_ID"] = ""
			if c.claude {
				env["CLAUDE_CODE_SESSION_ID"] = "s"
			}
			mu.Lock()
			beforeCalls, beforeEnds := calls, len(ends)
			mu.Unlock()
			var stdout, stderr bytes.Buffer
			args := append([]string{"record", "dispatch", "end", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
				"-change", "kan-510", "-key", "visual-verify", "-session-token", "ff-kan510-end-cause"}, c.args...)
			code := run(context.Background(), routedDeps(), args, env.get, strings.NewReader(""), &stdout, &stderr)
			mu.Lock()
			contacted, sent := calls > beforeCalls, ends[beforeEnds:]
			mu.Unlock()
			if c.wire == nil {
				if code != 2 || contacted {
					t.Fatalf("exit=%d contacted=%v, want 2 before the store; stderr:\n%s", code, contacted, stderr.String())
				}
				for _, w := range c.naming {
					if !strings.Contains(stderr.String(), w) {
						t.Errorf("stderr does not name %q:\n%s", w, stderr.String())
					}
				}
				return
			}
			if code != 0 || len(sent) != 1 {
				t.Fatalf("exit=%d writes=%d, want 0 and one write; stderr:\n%s", code, len(sent), stderr.String())
			}
			var body map[string]any
			if err := json.Unmarshal(sent[0], &body); err != nil {
				t.Fatalf("decode %s: %v", sent[0], err)
			}
			for k, v := range c.wire {
				if fmt.Sprint(body[k]) != fmt.Sprint(v) {
					t.Errorf("%s = %v on the wire, want %v", k, body[k], v)
				}
			}
			for _, k := range c.absent {
				if v, ok := body[k]; ok {
					t.Errorf("%s = %v on the wire, want none", k, v)
				}
			}
		})
	}
}

// TestRecordFindingsAndDispatchesReadTheRecord pins the two read verbs, one
// case per outcome, for each verb:
//   - rows: the record's rows come back as a JSON array on stdout in the
//     store's order, carrying what their guards read (a finding's
//     ref/status/reproducer; a dispatch's seq/key/role/sessionToken, what
//     check-panel-fix-single-dispatch filters and counts on).
//   - a change the store never heard of (404) has no rows -- a fact, not an
//     error: `[]`, exit 0.
//   - an existing change whose rows arrive null prints `[]`, never `null`:
//     the guards' jq pipelines start with `.[]` and crash on a top-level
//     null under set -euo pipefail (kan-271 F5, kan-482 M3).
//   - an unreachable store never reports success for a question it could not
//     answer: non-zero, no JSON array on stdout, the cause naming the verb.
//   - no -change is the caller mistake every record verb refuses: exit 2.
func TestRecordFindingsAndDispatchesReadTheRecord(t *testing.T) {
	t.Parallel()
	repo := recordRepo(t, "demo")
	const findings = `[
	  {"ref":"F1","round":0,"slot":"Bugbot","severity":"Minor","location":"a.go:1","note":"n1","status":"fixed","reproducer":"none — prose only"},
	  {"ref":"F2","round":0,"slot":"Security","severity":"Major","location":"b.go:2","note":"n2","status":"open","reproducer":"scripts/x.sh"}]`
	const dispatches = `[
	  {"id":1,"seq":1,"key":"panel-fix-1","role":"panel-fix","model":"sonnet","sessionToken":"mf-tok","startedAt":"2026-09-10T09:00:00Z"},
	  {"id":2,"seq":2,"key":"panel-fix-1-retry","role":"panel-fix","model":"sonnet","sessionToken":"mf-tok","startedAt":"2026-09-10T09:05:00Z"}]`
	record := func(f, d string) string { return `{"change":"demo","findings":` + f + `,"dispatches":` + d + `}` }
	type row struct {
		Ref          string `json:"ref,omitempty"`
		Status       string `json:"status,omitempty"`
		Reproducer   string `json:"reproducer,omitempty"`
		Seq          int    `json:"seq,omitempty"`
		Key          string `json:"key,omitempty"`
		Role         string `json:"role,omitempty"`
		SessionToken string `json:"sessionToken,omitempty"`
	}
	for _, c := range []struct {
		name, verb string
		body       string // "" answers 404; "dead" is an unreachable store
		want       []row  // nil: a refusal
		code       int
	}{
		{"findings rows", "findings", record(findings, "[]"), []row{
			{Ref: "F1", Status: "fixed", Reproducer: "none — prose only"},
			{Ref: "F2", Status: "open", Reproducer: "scripts/x.sh"}}, 0},
		{"dispatches rows", "dispatches", record("[]", dispatches), []row{
			{Seq: 1, Key: "panel-fix-1", Role: "panel-fix", SessionToken: "mf-tok"},
			{Seq: 2, Key: "panel-fix-1-retry", Role: "panel-fix", SessionToken: "mf-tok"}}, 0},
		{"findings of an unknown change", "findings", "", []row{}, 0},
		{"dispatches of an unknown change", "dispatches", "", []row{}, 0},
		{"null findings", "findings", record("null", dispatches), []row{}, 0},
		{"null dispatches", "dispatches", record(findings, "null"), []row{}, 0},
		{"findings from a dead store", "findings", "dead", nil, 1},
		{"dispatches from a dead store", "dispatches", "dead", nil, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := newTestEnv(t)
			addr := deadPortAddr(t)
			if c.body != "dead" {
				addr = newInProc(genuineDaemon(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet {
						t.Errorf("%s sent a %s request; a read only reads", c.verb, r.Method)
					}
					if c.body == "" {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					_, _ = w.Write([]byte(c.body))
				})).URL
			}
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), routedDeps(),
				[]string{"record", c.verb, "-addr", addr, "-timeout", "500ms", "-C", repo, "-change", "demo"},
				env.get, strings.NewReader(""), &stdout, &stderr)
			if c.want == nil {
				if code == 0 || strings.Contains(stdout.String(), "[") || !strings.Contains(stderr.String(), "("+c.verb+": ") {
					t.Fatalf("exit=%d stdout=%q stderr=%q, want non-zero, no array, the cause naming %s", code, stdout.String(), stderr.String(), c.verb)
				}
				return
			}
			if code != 0 {
				t.Fatalf("exit=%d, want 0; stderr:\n%s", code, stderr.String())
			}
			if len(c.want) == 0 && strings.TrimRight(stdout.String(), "\n") != "[]" {
				t.Fatalf("stdout = %q, want exactly []", stdout.String())
			}
			var got []row
			if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
				t.Fatalf("decode stdout as JSON array: %v\nstdout:\n%s", err, stdout.String())
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("rows = %+v, want %+v", got, c.want)
			}
		})
	}
	t.Run("findings without -change", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), routedDeps(), []string{"record", "findings", "-C", repo}, newTestEnv(t).get, strings.NewReader(""), &stdout, &stderr)
		if code != 2 || !strings.Contains(stderr.String(), "-change is required") {
			t.Errorf("exit=%d stderr=%q, want 2 naming -change as required", code, stderr.String())
		}
	})
}

// TestRecordDispatchBeginCarriesItsFlagsOnTheWire pins what a begin's body
// carries, one case per flag: a value given reaches the body as recorded,
// and a flag not given leaves its key absent -- absence, not an empty value,
// since an empty one is a value the store would keep and a reader could
// mistake for one that was recorded.
//   - -diff-base: the sha a panel slot's delta re-run starts from, the only
//     record of what that slot read.
//   - -pair-pick: the pair judge's `<source>: <reason>` (KAN-1119).
//   - the harness session (CLAUDE_CODE_SESSION_ID), binding a row no stage
//     run's token reaches (KAN-967).
//   - -effort: each accepted word verbatim; an explicit default is the
//     literal "default" (the dispatcher set none, a known fact).
//   - -model: every Claude spelling, with or without claude-, any version
//     suffix, under its family (kan-939, kan-1104 F17); any other verbatim.
//   - -request: a positive request number (kan-1081 F5).
func TestRecordDispatchBeginCarriesItsFlagsOnTheWire(t *testing.T) {
	t.Parallel()
	const base = "0f1e2d3c4b5a69788796a5b4c3d2e1f009182736"
	type tc struct {
		name    string
		args    []string
		session string
		want    map[string]any
		absent  []string
	}
	cases := []tc{
		{name: "no optional flag", absent: []string{"diffBase", "pairPick", "request", "agentId"}},
		{name: "-agent-id", args: []string{"-agent-id", "a0123456789abcdef"}, want: map[string]any{"agentId": "a0123456789abcdef"}},
		{name: "-diff-base", args: []string{"-diff-base", base}, want: map[string]any{"diffBase": base}},
		{name: "-pair-pick", args: []string{"-pair-pick", "judge: a docs-only plan"}, want: map[string]any{"pairPick": "judge: a docs-only plan"}},
		{name: "the session", session: "session-kan967", want: map[string]any{"sessionId": "session-kan967"}},
		{name: "-request", args: []string{"-request", "12"}, want: map[string]any{"request": float64(12)}},
	}
	for _, e := range []string{"default", "low", "medium", "high", "xhigh", "max"} {
		cases = append(cases, tc{name: "-effort " + e, args: []string{"-effort", e}, want: map[string]any{"effort": e}})
	}
	for given, want := range map[string]string{
		"claude-opus-5-5":           "opus",
		"claude-opus-5-5[1m]":       "opus",
		"opus-5":                    "opus",
		"opus":                      "opus",
		"claude-sonnet-4-6":         "sonnet",
		"sonnet-5-5":                "sonnet",
		"claude-fable-5-2":          "fable",
		"claude-haiku-4-5-20251001": "haiku",
		"sonnet-x":                  "sonnet-x",
		"glm-5.3-flash":             "glm-5.3-flash",
		"GLM-5.3-Flash":             "GLM-5.3-Flash",
	} {
		cases = append(cases, tc{name: "-model " + given, args: []string{"-model", given}, want: map[string]any{"model": want}})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			env := newTestEnv(t)
			env["CLAUDE_CODE_SESSION_ID"] = c.session
			sent := dispatchBeginBody(t, env, c.args...)
			for k, v := range c.want {
				if sent[k] != v {
					t.Errorf("%s = %v, want %v", k, sent[k], v)
				}
			}
			for _, k := range c.absent {
				if v, ok := sent[k]; ok {
					t.Errorf("%s = %v, want the key absent", k, v)
				}
			}
		})
	}
}

// TestRecordDispatchBeginRefusesBadEffortAndRequest pins begin's
// -effort and -request refusals, each exit 2 before the store is contacted
// (a caller mistake reaching the store would only ever be refused there):
// an omitted -effort is never recorded as default; an unknown word names the
// accepted ones; `unknown` names the default rule (model-policy.md) -- an
// invented `high` was recorded once after a refusal without it (kan-988);
// a negative -request (kan-1081 F5).
func TestRecordDispatchBeginRefusesBadEffortAndRequest(t *testing.T) {
	t.Parallel()
	repo := recordRepo(t, "kan-258")
	env := newTestEnv(t)
	contacted := false
	srv := newInProc(genuineDaemon(func(w http.ResponseWriter, _ *http.Request) {
		contacted = true
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":1,"seq":1}`))
	}))
	for _, c := range []struct {
		name   string
		args   []string
		naming []string
	}{
		{"no -effort", nil, []string{"-effort"}},
		{"an unknown effort", []string{"-effort", "extreme"}, []string{"low", "medium", "high", "default"}},
		{"effort unknown", []string{"-effort", "unknown"}, []string{"an effort the session does not state is recorded as default, never guessed"}},
		{"a negative request", []string{"-effort", "default", "-request", "-1"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), routedDeps(), append([]string{"record", "dispatch", "begin", "-agent-id", "none", "-addr", srv.URL, "-timeout", "500ms", "-C", repo,
				"-change", "kan-258", "-role", "implementer", "-model", "opus", "-key", "task-1-implementer", "-session-token", "mf-record-effort"}, c.args...),
				env.get, strings.NewReader(""), &stdout, &stderr)
			if code != 2 || contacted {
				t.Fatalf("exit=%d contacted=%v, want 2 before the store; stderr:\n%s", code, contacted, stderr.String())
			}
			for _, w := range c.naming {
				if !strings.Contains(stderr.String(), w) {
					t.Errorf("stderr does not name %q:\n%s", w, stderr.String())
				}
			}
		})
	}
}
