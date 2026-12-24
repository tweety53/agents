package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/client"
	"github.com/tweety53/agents/stats/internal/config"
	"github.com/tweety53/agents/stats/internal/guard/core"
)

// cmdDeps is what a flow command reaches outside the process through, so a
// test can serve flowd in process and answer git without a repository. The
// zero value is the real thing: a default http.Client, os/exec, and the
// process's working directory and environment.
type cmdDeps struct {
	// HTTP is the base client every flowd call is made with; each call
	// copies it and sets its own Timeout.
	HTTP *http.Client
	// Exec runs every git command a flow command makes, its own and the
	// guards' and landing's it calls; nil is core.DefaultExec.
	Exec func(core.Call) core.Result
	// Dir is what a relative path resolves against; "" is the process's
	// working directory.
	Dir string
	// Project, when set, is the project key every command uses instead of
	// the one its directory gives.
	Project string
	// Getenv and Environ are the environment git runs under; nil is the
	// process's.
	Getenv  func(string) string
	Environ func() []string
}

// path is p resolved against d.Dir.
func (d cmdDeps) path(p string) string {
	if d.Dir == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(d.Dir, p)
}

// workDir is the directory a -C flag names, the working directory when it
// is unset.
func (d cmdDeps) workDir(flagDir string) (string, error) {
	if flagDir != "" || d.Dir != "" {
		return d.path(flagDir), nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("resolve working directory: %w", err)
	}
	return wd, nil
}

// flow is core.Env.Flow: one flow command run in process, in env's directory
// and environment.
func (d cmdDeps) flow(env core.Env, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	d.Dir, d.Getenv, d.Environ = env.Dir, env.Getenv, env.Environ
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	return run(context.Background(), d, args, env.Getenv, stdin, stdout, stderr)
}

// exec is d.Exec through core.Runner: core.DefaultExec when unset.
func (d cmdDeps) exec() func(core.Call) core.Result {
	return core.Runner(core.Env{Exec: d.Exec})
}

// guardEnv is a guard's Env running in dir with getenv, its commands
// through d.
func (d cmdDeps) guardEnv(getenv func(string) string, dir string) core.Env {
	return core.Env{Getenv: getenv, Dir: dir, Exec: d.exec(), Flow: d.flow}
}

// git is `git -C dir <args>`'s stdout, as exec.Cmd.Output gives it; the
// error is set when git did not start or exited non-zero.
func (d cmdDeps) git(dir string, args ...string) (string, error) {
	return d.runGit(dir, false, args)
}

// gitCombined is git with stderr folded into the output, as
// exec.Cmd.CombinedOutput gives it.
func (d cmdDeps) gitCombined(dir string, args ...string) (string, error) {
	return d.runGit(dir, true, args)
}

func (d cmdDeps) runGit(dir string, combined bool, args []string) (string, error) {
	getenv := d.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	c := core.GitCall(core.Env{Getenv: getenv, Environ: d.Environ, Dir: d.Dir}, nil, append([]string{"-C", dir}, args...)...)
	c.Combined = combined
	r := d.exec()(c)
	return string(r.Stdout), core.ResultErr(r)
}

// gitRoot is dir's git worktree root (`git rev-parse --show-toplevel`),
// trimmed; an error outside any worktree.
func (d cmdDeps) gitRoot(dir string) (string, error) {
	out, err := d.git(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// projectKey is config.ProjectKey with its git through d, the key d.Project
// when that is set.
func (d cmdDeps) projectKey(dir string) (key, mainCheckout string, err error) {
	key, mainCheckout, err = config.ProjectKeyFrom(dir, func(abs string) (string, error) {
		return d.git(abs, "rev-parse", "--git-common-dir")
	})
	if err == nil && d.Project != "" {
		key = d.Project
	}
	return key, mainCheckout, err
}

// client is a flowd client at addr whose requests time out after timeout.
func (d cmdDeps) client(addr string, timeout time.Duration) *client.Client {
	hc := http.Client{}
	if d.HTTP != nil {
		hc = *d.HTTP
	}
	hc.Timeout = timeout
	return client.New(addr, &hc)
}
