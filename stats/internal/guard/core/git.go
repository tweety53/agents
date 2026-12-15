// git.go is the one git-call builder every guard and flow command shares.

package core

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// GitCall is `git <args>` as a Call: git resolved over env's PATH (bare
// `git` when it has none), run in env.Dir, under ChildEnv(env) with extra
// appended.
func GitCall(env Env, extra []string, args ...string) Call {
	name := "git"
	if env.Getenv != nil {
		if p, ok := LookPath(env, "git"); ok {
			name = p
		}
	}
	return Call{Name: name, Args: args, Dir: env.Dir, Env: slices.Concat(ChildEnv(env), extra)}
}

// Git runs GitCall's calls through Runner(env), each bounded by timeout
// (zero: unbounded).
func Git(env Env, timeout time.Duration, extra ...string) func(args ...string) Result {
	run := Runner(env)
	return func(args ...string) Result {
		c := GitCall(env, extra, args...)
		c.Timeout = timeout
		return run(c)
	}
}

// Trimmed is `$(cmd)` of r: stdout with trailing newlines stripped, and
// whether it exited 0.
func Trimmed(r Result) (string, bool) {
	return strings.TrimRight(string(r.Stdout), "\n"), r.Code == 0
}

// ResultErr is r as the error exec's Run returns: its start error,
// `exit status <n>`, or nil.
func ResultErr(r Result) error {
	switch {
	case r.Err != nil:
		return r.Err
	case r.Code != 0:
		return fmt.Errorf("exit status %d", r.Code)
	}
	return nil
}
