//go:build integration

package integrate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// landFlow is the fixture's fake flow CLI: the change record in the file
// state, stage marks accepted, no findings. Any other verb fails the call.
func landFlow(state string) func(core.Env, []string, io.Reader, io.Writer, io.Writer) int {
	return func(_ core.Env, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
		var err error
		switch verb := strings.Join(args[:2], " "); verb {
		case "state get":
			var b []byte
			b, err = os.ReadFile(state)
			_, _ = stdout.Write(b)
		case "state set":
			var b []byte
			if b, err = io.ReadAll(stdin); err == nil {
				err = os.WriteFile(state, b, 0o644)
			}
		case "stage begin", "stage end":
		case "record findings":
			_, _ = io.WriteString(stdout, "[]\n")
		default:
			err = errors.New("unknown flow verb: " + verb)
		}
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		return 0
	}
}

// TestIntegrateChangeLandMergeAndPush is the integrate/land critical path on
// real git: prepare and commit a change spanning two repositories, then land
// it on the merge-and-push route into each bare origin.
func TestIntegrateChangeLandMergeAndPush(t *testing.T) {
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			vars[k] = v
		}
	}
	for k, v := range map[string]string{
		"HOME": work + "/home", "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "Test", "GIT_AUTHOR_EMAIL": "test@example.invalid",
		"GIT_COMMITTER_NAME": "Test", "GIT_COMMITTER_EMAIL": "test@example.invalid",
		"FLOW_GUARD_TELEMETRY": "off",
	} {
		vars[k] = v
	}
	var environ []string
	for k, v := range vars {
		environ = append(environ, k+"="+v)
	}
	g := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir, cmd.Env = dir, environ
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(p, s string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), mode); err != nil {
			t.Fatal(err)
		}
	}

	worktrees := map[string]string{}
	for _, r := range []string{"a", "b"} {
		main, origin, wt := work+"/"+r, work+"/"+r+"-origin.git", work+"/"+r+"-worktrees/demo"
		g(work, "init", "-q", "--bare", "-b", "main", origin)
		g(work, "init", "-q", "-b", "main", main)
		write(main+"/base.txt", "base\n", 0o644)
		write(main+"/.gitignore", ".flow/changes/\n", 0o644)
		if r == "a" {
			write(main+"/.flow/project.md", "# project\n\n## default landing route\n\nmerge and push\n", 0o644)
		}
		g(main, "add", "-A")
		g(main, "commit", "-qm", "base")
		g(main, "remote", "add", "origin", origin)
		g(main, "push", "-q", "-u", "origin", "main")
		g(main, "remote", "set-head", "origin", "main")
		g(main, "worktree", "add", "-q", "-b", "flow/demo", wt, "main")
		write(wt+"/work-"+r+".txt", "work in "+r+"\n", 0o644)
		g(wt, "add", "-A")
		g(wt, "commit", "-qm", "feat("+r+"): task 1", "-m", "Task-Id: 1")
		worktrees[wt] = g(main, "rev-parse", "main")
	}
	c := work + "/a-worktrees/demo/.flow/changes/demo"
	write(c+"/tasks.md", "# Tasks\n\n- [x] 1. Do the work\n", 0o644)
	rec, _ := json.Marshal(map[string]any{"state": "IN_PROGRESS", "branch": "flow/demo", "worktrees": worktrees,
		"jiraIssue": "KAN-1", "prUrl": nil, "updatedBy": "/flow"})
	write(work+"/state.json", string(rec)+"\n", 0o644)

	env := core.Env{
		Getenv:    func(k string) string { return vars[k] },
		LookupEnv: func(k string) (string, bool) { v, ok := vars[k]; return v, ok },
		Environ:   func() []string { return environ },
		Dir:       "/",
		Flow:      landFlow(work + "/state.json"),
		// project-get lives in the guard root package, outside this test
		// binary's Registry; every other guard runs for real.
		Nest: func(name string, fn core.Func, args []string, env core.Env, stdout, stderr io.Writer) int {
			if name != "project-get" {
				return fn(args, env, stdout, stderr)
			}
			body := strings.TrimSpace(core.ProjectSection(args[0]+"/.flow/project.md", args[1]))
			if body == "" {
				return 1
			}
			fmt.Fprintln(stdout, body)
			return 0
		},
	}
	run := func(args ...string) string {
		t.Helper()
		var out, errb bytes.Buffer
		args = append(args, "--harness", "test", "--session-token", "mf-test")
		if rc := core.Registry["integrate-change"](args, env, &out, &errb); rc != 0 {
			t.Fatalf("integrate-change %s: rc %d\nstdout:\n%s\nstderr:\n%s", args[0], rc, out.String(), errb.String())
		}
		return out.String()
	}
	run("prepare", work+"/a", "demo")
	write(c+"/narrative.md", "\n## integrate run\n\nnarrative\n", 0o644)
	run("commit", work+"/a", "demo", work+"/a-worktrees/demo=feat(a): do the work", work+"/b=feat(b): do the work")
	out := run("land", work+"/a", "demo")

	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if last := lines[len(lines)-1]; !strings.HasPrefix(last, "NEXT: run the self-review pass") {
		t.Errorf("land's last line %q, want the self-review NEXT", last)
	}
	var got map[string]any
	b, _ := os.ReadFile(work + "/state.json")
	if json.Unmarshal(b, &got) != nil || got["state"] != "IN_PROGRESS" {
		t.Errorf("state.json %s, want IN_PROGRESS", b)
	}
	for _, r := range []string{"a", "b"} {
		wt := work + "/" + r + "-worktrees/demo"
		if files := g(work, "--git-dir", work+"/"+r+"-origin.git", "ls-tree", "--name-only", "main"); !strings.Contains(files, "work-"+r+".txt") {
			t.Errorf("origin %s main holds %q, want the change's work-%s.txt", r, files, r)
		}
		if g(wt, "config", "branch.flow/demo.flowLandBase") == "" {
			t.Errorf("%s: no flowLandBase recorded", wt)
		}
	}
}
