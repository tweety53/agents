package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/records"
)

// confidenceRun drives `flow confidence <args>` against a daemon answering
// with handler and returns the exit code and both streams.
// The gap judge is absent, so every gap is admitted with a warning.
func confidenceRun(t *testing.T, handler http.HandlerFunc, args ...string) (int, string, string) {
	t.Helper()
	return confidenceRunJudged(t, "", handler, args...)
}

// confidenceRunJudged is confidenceRun with a gap judge printing answer, the model's result text, and the
// pair-judge role on sonnet/flow-low; an empty answer is a judge that cannot run.
func confidenceRunJudged(t *testing.T, answer string, handler http.HandlerFunc, args ...string) (int, string, string) {
	t.Helper()
	bin := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("flow", `[ "$1 $2" = "policy get" ] && { printf '%s\n' '{"pair-judge":{"base":["sonnet/flow-low"],"optin":[],"marked":[]}}'; exit 0; }`+"\nexit 1\n")
	env := newTestEnv(t)
	env["PATH"] = bin + string(os.PathListSeparator) + os.Getenv("PATH")
	env["FLOW_PAIR_JUDGE_CMD"] = filepath.Join(bin, "absent")
	if answer != "" {
		res, _ := json.Marshal(map[string]string{"result": answer})
		write("judge", "printf '%s ' \"$@\" > "+filepath.Join(bin, "argv")+"\ncat > "+filepath.Join(bin, "stdin")+"\nprintf '%s' '"+string(res)+"'\n")
		env["FLOW_PAIR_JUDGE_CMD"] = filepath.Join(bin, "judge")
	}
	srv := httptest.NewServer(genuineDaemon(handler))
	t.Cleanup(srv.Close)
	var stdout, stderr strings.Builder
	argv := append([]string{"confidence", args[0], "-addr", srv.URL, "-timeout", "500ms"}, args[1:]...)
	code := run(context.Background(), argv, env.get, strings.NewReader(""), &stdout, &stderr)
	if answer != "" {
		for _, f := range []string{"argv", "stdin"} {
			b, _ := os.ReadFile(filepath.Join(bin, f))
			stderr.WriteString("\njudge " + f + ": " + string(b))
		}
	}
	return code, stdout.String(), stderr.String()
}

// TestConfidenceRecordFilesOnlyAdmittedGaps: the pair-judge role's pair judges every -gap; a dropped gap is
// printed with its reason and not filed, a kept one is filed with the tags; with every gap dropped the score is
// filed with no gap and no tag; a judge that cannot run admits every gap, with a warning.
func TestConfidenceRecordFilesOnlyAdmittedGaps(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	args := []string{"record", "-C", repo, "-change", "kan-1", "-stage", "implement", "-task", "2", "-score", "70",
		"-gap", "no guard checks a capture is fresh", "-gap", "NS9 row 4 is 3px low", "-tag", "capture-freshness"}
	cases := []struct {
		name, answer, gaps, tags, stdout, stderr string
	}{
		{"one kept", `{"verdicts":[{"keep":true,"reason":"a missing guard"},{"keep":false,"reason":"one frame row"}]}`,
			"no guard checks a capture is fresh", "capture-freshness", "dropped gap: NS9 row 4 is 3px low — one frame row\ngap judge: 1 of 2 gaps kept (judge ", "--model sonnet --effort low"},
		{"all dropped", `{"verdicts":[{"keep":false,"reason":"r1"},{"keep":false,"reason":"r2"}]}`,
			"", "", "dropped gap: no guard checks a capture is fresh — r1\ndropped gap: NS9 row 4 is 3px low — r2\ngap judge: 0 of 2 gaps kept (judge ", `judge stdin: ["no guard checks a capture is fresh","NS9 row 4 is 3px low"]`},
		{"wrong count", `{"verdicts":[{"keep":false,"reason":"r1"}]}`,
			"no guard checks a capture is fresh|NS9 row 4 is 3px low", "capture-freshness", "", "every gap admitted — the answer holds 1 verdicts for 2 gaps"},
		{"verdict without keep", `{"verdicts":[{},{"keep":false,"reason":"r2"}]}`,
			"no guard checks a capture is fresh|NS9 row 4 is 3px low", "capture-freshness", "", "every gap admitted — verdict 1 carries no keep"},
		{"null verdicts", `{"verdicts":[null,null]}`,
			"no guard checks a capture is fresh|NS9 row 4 is 3px low", "capture-freshness", "", "every gap admitted — verdict 1 carries no keep"},
		{"no judge", "", "no guard checks a capture is fresh|NS9 row 4 is 3px low", "capture-freshness", "", "every gap admitted"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var got records.ConfidenceEstimate
			code, stdout, stderr := confidenceRunJudged(t, c.answer, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/api/v1/confidence/") {
					b, _ := io.ReadAll(r.Body)
					_ = json.Unmarshal(b, &got)
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":1}`))
			}, args...)
			if code != 0 || got.Score != 70 || strings.Join(got.Gaps, "|") != c.gaps || strings.Join(got.Tags, "|") != c.tags {
				t.Errorf("exit %d, filed %+v — want gaps %q, tags %q", code, got, c.gaps, c.tags)
			}
			if !strings.HasPrefix(stdout, c.stdout) || (c.stdout == "") != (stdout == "") || !strings.Contains(stderr, c.stderr) {
				t.Errorf("stdout %q stderr %q — want stdout %q, stderr holding %q", stdout, stderr, c.stdout, c.stderr)
			}
		})
	}
}

// TestConfidenceRecordPostsTheEstimate: every flag reaches the store's route
// for the change, each -gap and -tag in order.
func TestConfidenceRecordPostsTheEstimate(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	var gotPath string
	var got records.ConfidenceEstimate
	code, _, stderr := confidenceRun(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.Method + " " + r.URL.Path
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":1}`))
	}, "record", "-C", repo, "-change", "kan-1", "-stage", "implement", "-task", "2+3", "-score", "85",
		"-gap", "the fixture is missing", "-gap", "task 3's order is unstated", "-tag", "missing-fixture", "-tag", "ordering")
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	if !strings.HasPrefix(gotPath, "POST /api/v1/confidence/") || !strings.HasSuffix(gotPath, "/kan-1") {
		t.Errorf("request = %s", gotPath)
	}
	if got.Stage != "implement" || got.Task != "2+3" || got.Score != 85 ||
		strings.Join(got.Gaps, "|") != "the fixture is missing|task 3's order is unstated" || strings.Join(got.Tags, "|") != "missing-fixture|ordering" {
		t.Errorf("body = %+v", got)
	}
}

// TestConfidenceRecordExits: 100 is sent to the store like any score; a store refusal
// is exit 2; a store that cannot take the row is one warning and exit 0, so
// an implementer never stops on it; a missing -change is exit 2.
func TestConfidenceRecordExits(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	base := []string{"record", "-C", repo, "-change", "kan-1", "-stage", "plan", "-disposition", "later", "-gap", "g", "-tag", "t"}
	calls := 0
	answer := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/v1/changes/find") { // the project lookup, not a write
				_, _ = w.Write([]byte(`{"source":"store","complete":true,"records":[]}`))
				return
			}
			calls++
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":"no"}`))
		}
	}
	if code, stdout, _ := confidenceRun(t, answer(http.StatusCreated), append(base, "-score", "100")...); code != 0 || calls != 1 {
		t.Errorf("score 100: exit %d, %d calls, stdout %q — want exit 0, one call", code, calls, stdout)
	}
	if code, _, stderr := confidenceRun(t, answer(http.StatusBadRequest), append(base, "-score", "70")...); code != 2 || !strings.Contains(stderr, "refused") {
		t.Errorf("refused: exit %d, stderr %q — want exit 2", code, stderr)
	}
	if code, _, stderr := confidenceRun(t, answer(http.StatusInternalServerError), append(base, "-score", "70")...); code != 0 || !strings.Contains(stderr, "not recorded") {
		t.Errorf("store down: exit %d, stderr %q — want a warning and exit 0", code, stderr)
	}
	if code, _, _ := confidenceRun(t, answer(http.StatusCreated), "record", "-C", repo, "-stage", "plan", "-score", "70"); code != 2 {
		t.Errorf("no -change: exit %d, want 2", code)
	}
	calls = 0
	if code, _, stderr := confidenceRun(t, answer(http.StatusCreated), "record", "-C", repo, "-change", "kan-1", "-stage", "plan",
		"-disposition", "later", "-tag", "t", "-score", "70"); code != 2 || calls != 0 || !strings.Contains(stderr, "at least one -gap") {
		t.Errorf("below 100, no -gap: exit %d, %d calls, stderr %q — want exit 2 and nothing sent", code, calls, stderr)
	}
}

// TestConfidenceTagsPrintsCountAndTag: one "<count> <tag>" line per tag in
// the daemon's order; a store that cannot answer is exit 1.
func TestConfidenceTagsPrintsCountAndTag(t *testing.T) {
	t.Parallel()
	code, stdout, stderr := confidenceRun(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/confidence-tags" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`[{"tag":"missing-fixture","count":3},{"tag":"ordering","count":1}]`))
	}, "tags")
	if code != 0 || stdout != "3 missing-fixture\n1 ordering\n" {
		t.Errorf("exit %d stdout %q stderr %q", code, stdout, stderr)
	}
	if code, _, _ := confidenceRun(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }, "tags"); code != 1 {
		t.Errorf("store down: exit %d, want 1", code)
	}
}

// TestConfidenceAfterIsGone: an implement estimate is one score filed by "record" once the tests are green;
// "after" is an unknown command, exit 2, and sends nothing.
func TestConfidenceAfterIsGone(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	sent := false
	code, _, stderr := confidenceRun(t, func(w http.ResponseWriter, _ *http.Request) {
		sent = true
		w.WriteHeader(http.StatusNoContent)
	}, "after", "-C", repo, "-change", "kan-1", "-task", "9+12", "-score", "95", "-gap", "g")
	if code != 2 || sent || !strings.Contains(stderr, "unknown confidence command") || strings.Contains(stderr, "confidence after") {
		t.Fatalf("exit %d, sent %v, stderr %s", code, sent, stderr)
	}
}

// TestConfidenceRecordUsesTheChangesProject: a worktree of another repository resolves another project key
// from -C; the estimate goes under the key the store holds the change under.
func TestConfidenceRecordUsesTheChangesProject(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	var posted string
	code, _, stderr := confidenceRun(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/changes/find") {
			_, _ = w.Write([]byte(`{"source":"store","complete":true,"records":[{"projectKey":"main-key","name":"kan-1","state":"STARTED"}]}`))
			return
		}
		posted = r.URL.Path
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":1}`))
	}, "record", "-C", repo, "-change", "kan-1", "-stage", "implement", "-task", "2", "-score", "100")
	if code != 0 || posted != "/api/v1/confidence/main-key/kan-1" {
		t.Fatalf("exit %d, posted %q, stderr %s", code, posted, stderr)
	}
}

// TestConfidenceUsageStatesWhatAGapNames: the usage an implementer reads before filing says a gap names a
// missing pipeline capability, never a particular thing, and that a red guard, a flagged row or a BLOCKED
// group files nothing.
func TestConfidenceUsageStatesWhatAGapNames(t *testing.T) {
	t.Parallel()
	for _, want := range []string{
		"gap names a missing\npipeline capability, never a particular thing",
		"a frame, a row, a plan line",
		"files nothing",
	} {
		if !strings.Contains(confidenceUsage, want) {
			t.Errorf("confidenceUsage lacks %q", want)
		}
	}
}
