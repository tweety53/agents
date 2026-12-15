//go:build integration

// Package setuptest runs the real ./setup.sh once, into a throwaway HOME, and checks what only a
// real run can show: the bootstrap builds `flow setup`, the installer's `go build` produces the
// flow-guard and flow-guard-hook binaries, and every hook command the installer prints for the
// operator to register runs that binary directly. The installer's own behaviours (rules, delimiters,
// pruning, refusals) are in-process tests in stats/cmd/flow/setup_test.go.
package setuptest

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// hookNames is every Go hook setup.sh prints a registration snippet for.
var hookNames = []string{"dispatch-tracker", "block-unsafe-commands"}

// snippetCommand matches a printed snippet's `"command": "<json string>"`.
var snippetCommand = regexp.MustCompile(`"command": ("(?:[^"\\]|\\.)*")`)

func withHome(env []string, home string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if !strings.HasPrefix(kv, "HOME=") {
			out = append(out, kv)
		}
	}
	return append(out, "HOME="+home)
}

// goCaches pins the operator's Go build and module caches for the installer's children: under a
// sandbox HOME go's defaults are empty caches, a cold build of minutes.
func goCaches(t *testing.T) []string {
	t.Helper()
	out, err := exec.Command("go", "env", "GOCACHE", "GOMODCACHE").Output()
	if err != nil {
		t.Fatalf("go env: %v", err)
	}
	dirs := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(dirs) != 2 {
		t.Fatalf("go env GOCACHE GOMODCACHE: %q", out)
	}
	return []string{"GOCACHE=" + dirs[0], "GOMODCACHE=" + dirs[1]}
}

func TestSetupShGlobalBuildsAndRegistersRunnableHooks(t *testing.T) {
	repo, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	if real := os.Getenv("HOME"); real == "" || home == real {
		t.Fatalf("refusing to install into HOME=%q", home)
	}

	ctx := context.Background()
	if dl, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, dl.Add(-5*time.Second))
		defer cancel()
	}
	var log bytes.Buffer
	cmd := exec.CommandContext(ctx, filepath.Join(repo, "setup.sh"), "global")
	cmd.Dir = t.TempDir()
	cmd.Env = append(withHome(os.Environ(), home), goCaches(t)...)
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Run(); err != nil {
		t.Fatalf("setup.sh global: %v\n%s", err, log.String())
	}

	guard := filepath.Join(home, ".local/bin/flow-guard")
	if info, err := buildinfo.ReadFile(guard); err != nil || info.Path != "github.com/tweety53/agents/stats/cmd/flow-guard" {
		t.Fatalf("flow-guard is not a build of cmd/flow-guard: %v", err)
	}
	proj := t.TempDir()
	if err := os.MkdirAll(filepath.Join(proj, ".flow"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, ".flow/project.md"), []byte("# p\n\n## default landing route\n\nmerge and push\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(guard, "project-get", proj, "default landing route").Output(); err != nil || strings.TrimSpace(string(out)) != "merge and push" {
		t.Fatalf("flow-guard does not run a guard: %q %v", out, err)
	}

	bin := filepath.Join(home, ".claude/hooks/flow-guard-hook")
	for _, p := range []string{bin, filepath.Join(home, ".gemini/config/hooks/flow-guard-hook")} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm()&0o111 == 0 {
			t.Fatalf("%s is not an executable build", p)
		}
	}

	// Every hook snippet registers the built binary directly: no shim, no bootstrap.
	cmds := map[string]string{}
	for _, m := range snippetCommand.FindAllStringSubmatch(log.String(), -1) {
		var c string
		if err := json.Unmarshal([]byte(m[1]), &c); err != nil {
			t.Fatalf("snippet command %s: %v", m[1], err)
		}
		for _, h := range hookNames {
			if strings.Contains(c, h) {
				cmds[h] = c
			}
		}
	}
	state := t.TempDir()
	run := func(command string, stdin string) (string, int) {
		t.Helper()
		c := exec.Command("/bin/sh", "-c", command)
		c.Dir = state
		c.Stdin = strings.NewReader(stdin)
		c.Env = append(withHome(os.Environ(), home), "FLOW_STATE_DIR="+state,
			"FLOW_ADDR=http://127.0.0.1:1", "FLOW_RECORDS_ADDR=http://127.0.0.1:1", "FLOW_HOOK_INCIDENT_CMD=true")
		out, err := c.Output()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return string(out), ee.ExitCode()
		} else if err != nil {
			t.Fatalf("sh -c %s: %v", command, err)
		}
		return string(out), 0
	}
	for _, h := range hookNames {
		command, ok := cmds[h]
		if !ok {
			t.Fatalf("setup.sh prints no snippet for %s:\n%s", h, log.String())
		}
		if want := `"$HOME/.claude/hooks/flow-guard-hook" hook ` + h + " || true"; command != want {
			t.Fatalf("%s registers %q, want %q", h, command, want)
		}
		// Fails open: no decision on a garbage payload.
		if out, rc := run(command, "not json {"); rc != 0 || out != "" {
			t.Errorf("%s does not fail open on garbage input: rc %d, stdout %q", h, rc, out)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(state, "hook-runs.jsonl")); strings.Count(string(b), "\n") != len(hookNames) {
		t.Errorf("every direct run must record one hook-runs line, got %q", b)
	}

	// A registration whose binary is missing still exits 0.
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
	if _, rc := run(cmds["block-unsafe-commands"], "{}"); rc != 0 {
		t.Errorf("a registration whose binary is missing exited %d", rc)
	}
}
