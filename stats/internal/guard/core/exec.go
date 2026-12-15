// exec.go holds the process-running helpers several guards share.

package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// Call is one run-to-completion command: Name resolved as exec.Command
// does, Env nil to inherit the process environment (non-nil replaces it),
// Stdin nil for no input, Combined to fold stderr into stdout as `2>&1`,
// and Timeout, when non-zero, the run's deadline: a timed run gets its own
// process group, the whole group is SIGTERMed once the deadline passes and
// SIGKILLed after termGrace, or as soon as the leader is reaped (so no
// helper it spawned is orphaned), and its Result.Err is
// context.DeadlineExceeded. An untimed run waits for its pipes to close.
type Call struct {
	Name     string
	Args     []string
	Dir      string
	Env      []string
	Stdin    io.Reader
	Combined bool
	Timeout  time.Duration
}

// Result is a Call's outcome: its output, the exit code as ExitCode reports
// it, and Err, the start error when the command never ran (Code 126).
type Result struct {
	Stdout []byte
	Stderr []byte
	Code   int
	Err    error
}

// termGrace is how long a timed run's process group has between the
// SIGTERM and the SIGKILL, so git can drop its *.lock files.
const termGrace = 2 * time.Second

// Runner is env.Exec, or DefaultExec when it is nil.
func Runner(env Env) func(Call) Result {
	if env.Exec != nil {
		return env.Exec
	}
	return DefaultExec
}

// DefaultExec runs c with os/exec.
func DefaultExec(c Call) Result {
	ctx := context.Background()
	if c.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	var kill *time.Timer
	if c.Timeout > 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			pid := cmd.Process.Pid
			kill = time.AfterFunc(termGrace, func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
			return syscall.Kill(-pid, syscall.SIGTERM)
		}
		// A descendant that left the group and holds the pipes outlasts
		// the group SIGKILL by no more than a second.
		cmd.WaitDelay = termGrace + time.Second
	}
	cmd.Dir = c.Dir
	cmd.Env = c.Env
	cmd.Stdin = c.Stdin
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if c.Combined {
		cmd.Stderr = &out
	}
	err := cmd.Run()
	if kill != nil && kill.Stop() { // the leader is reaped: kill what ignored the SIGTERM now
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	r := Result{Stdout: out.Bytes(), Stderr: errb.Bytes(), Code: ExitCode(err)}
	if ctx.Err() != nil && cmd.ProcessState != nil { // a run that exited 0 on the SIGTERM has err ctx.Err(), not 126
		r.Code = WaitExitCode(cmd.ProcessState)
	}
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		r.Err = ctx.Err()
	case err != nil && !errors.As(err, &ee):
		r.Err = err
	}
	return r
}

// Stream runs c (its Combined and Timeout unused) with its output streamed to
// stdout and stderr as it is written, waiting for the pipes as exec.Command
// does: the real os/exec path when env.Exec is nil, else env.Exec, whose
// Result output is written once it returns. Its Result carries Code and Err.
func Stream(env Env, c Call, stdout, stderr io.Writer) Result {
	if env.Exec != nil {
		r := env.Exec(c)
		_, _ = stdout.Write(r.Stdout)
		_, _ = stderr.Write(r.Stderr)
		return Result{Code: r.Code, Err: r.Err}
	}
	cmd := exec.Command(c.Name, c.Args...)
	cmd.Dir, cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = c.Dir, c.Env, c.Stdin, stdout, stderr
	err := cmd.Run()
	r := Result{Code: ExitCode(err)}
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		r.Err = err
	}
	return r
}

// LookPath is `command -v <name>` over env's PATH, not the process's.
func LookPath(env Env, name string) (string, bool) {
	for _, dir := range filepath.SplitList(env.Getenv("PATH")) {
		if dir == "" {
			dir = "."
		}
		p := dir + "/" + name
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
			return p, true
		}
	}
	return "", false
}

// GitOut is Trimmed of Git(env, 0)(args...), "" when git failed.
func GitOut(env Env, args ...string) (string, bool) {
	out, ok := Trimmed(Git(env, 0)(args...))
	if !ok {
		return "", false
	}
	return out, true
}

// ResolveGit is panel_resolve_git: the git binary's path, found by a
// real search of env's PATH (`type -P git`), so every later call runs that
// binary by path. False, with a message on stderr, when PATH has no git.
func ResolveGit(env Env, prog string, stderr io.Writer) (string, bool) {
	p, ok := LookPath(env, "git")
	if !ok {
		fmt.Fprintf(stderr, "%s: no git binary found on PATH\n", prog)
	}
	return p, ok
}

// ExitCode is `$?` after a command: its exit status, 128+n when a signal
// killed it, and 126 — bash's "found but cannot execute" — when it never
// started.
func ExitCode(err error) int {
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ee):
		return WaitExitCode(ee.ProcessState)
	}
	return 126
}

// WaitExitCode is bash's `$?` after `wait`: the exit status, or 128+signal.
func WaitExitCode(ps *os.ProcessState) int {
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ps.ExitCode()
}
