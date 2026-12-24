package main

// interactive.go — `flow interactive land` (kan-1081 self-review, F4: the
// session landed each request through a hand-chained fetch, rebase and push
// in a bash helper, nothing checking the commit it pushed).
//
// Usage: flow interactive land [-addr url] [-timeout dur] [-C worktree]
//          [-change name] -n request [-harness name] [-session-token token]
//
// -C is the request's worktree (default: cwd); -n is required, a positive
// integer; -change defaults to the change the worktree carries (inferChange),
// -harness and -session-token to what `flow stage begin` infers. The
// landing is land.Landing — the lock, sync, lint, push and retry sequence
// /flow's merge and push runs too — with these hooks; each refusal one
// stderr line and exit 1:
//   1. `git status --porcelain --untracked-files=all` non-empty — refused
//      before the landing lock is taken;
//   2. the base is flow-guard resolve-base-branch's answer; Sync is `git
//      fetch origin` + `git rebase origin/<base>` — a failing rebase is
//      refused and left in place for the operator to resolve;
//   3. Check: HEAD tracking a path under .flow/changes — refused, naming it;
//   4. a declared `lint` list whose flow-lint-green does not hold HEAD —
//      refused (no Lint hook): a rebase that moved HEAD needs the list run again;
//   5. BeforePush begins `flow stage begin -command /flow-interactive -stage
//      flow.land -request <n>` once; a push the moved base rejects re-syncs
//      and pushes once more; any failure after the begin ends the stage
//      `failed` with a one-line -reason, exit 1;
//   6. otherwise the stage ends `completed` and stdout carries
//      `commit: <HEAD>` and `base: <base>`, exit 0.
// Exit 2 is usage.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard"
	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/gitops"
	"github.com/tweety53/agents/stats/internal/guard/land"
)

const interactiveUsage = `usage: flow interactive land [-addr url] [-timeout dur] [-C worktree]
                              [-change name] -n request [-harness name] [-session-token token]
       flow interactive close [-addr url] [-timeout dur] [-C main-checkout] <name>
`

// runInteractive routes `flow interactive`.
func runInteractive(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, interactiveUsage)
		return 2
	}
	switch args[0] {
	case "land":
		return runInteractiveLand(ctx, deps, args[1:], getenv, stdout, stderr)
	case "close":
		return runInteractiveClose(ctx, deps, args[1:], getenv, stdout, stderr)
	default:
		fmt.Fprint(stderr, interactiveUsage)
		return 2
	}
}

func runInteractiveLand(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow interactive land", flag.ContinueOnError)
	fset.SetOutput(stderr)
	var addr string
	registerRecordsAddrFlag(fset, &addr, getenv)
	timeout := fset.Duration("timeout", defaultTimeout, "store request timeout")
	wt := fset.String("C", "", "the request's worktree (default: cwd)")
	change := fset.String("change", "", "the change name (default: the change the worktree carries)")
	n := fset.Int("n", 0, "the request's number in the session, a positive integer (required)")
	harness := fset.String("harness", "", "the harness running the session (default: as flow stage begin infers it)")
	token := fset.String("session-token", "", "the session's literal token (default: as flow stage begin infers it)")
	if err := fset.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprint(stderr, interactiveUsage)
		return 2
	}
	d, err := deps.workDir(*wt)
	if err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		return 2
	}
	*wt = d
	if *change == "" {
		*change = inferChange(deps, *wt)
	}
	if fset.NArg() != 0 || *change == "" || *n <= 0 {
		fmt.Fprintln(stderr, "flow: a positive -n is required, -change too outside a worktree carrying the change, and no argument")
		fmt.Fprint(stderr, interactiveUsage)
		return 2
	}

	refuse := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "flow: interactive land refused: "+format+"\n", a...)
		return 1
	}
	git := func(a ...string) (string, error) {
		out, err := deps.gitCombined(*wt, a...)
		s := strings.TrimSpace(out)
		if err != nil {
			return s, fmt.Errorf("git %s: %v: %s", strings.Join(a, " "), err, s)
		}
		return s, nil
	}

	st, err := git("status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return refuse("%v", err)
	}
	if st != "" {
		return refuse("%s is not clean — commit or remove: %s", *wt, strings.SplitN(st, "\n", 2)[0])
	}
	var out, errBuf strings.Builder
	if code := guard.Registry["resolve-base-branch"]([]string{*wt}, deps.guardEnv(getenv, *wt), &out, &errBuf); code != 0 {
		return refuse("resolve-base-branch exited %d on %s: %s", code, *wt, strings.TrimSpace(errBuf.String()))
	}
	baseBranch := strings.TrimSpace(out.String())

	conn := []string{"-addr", addr, "-timeout", timeout.String(), "-C", *wt, "-command", "/flow-interactive", "-stage", "flow.land", "-request", strconv.Itoa(*n)}
	begin := append([]string{}, conn...)
	if *harness != "" {
		begin = append(begin, "-harness", *harness)
	}
	if *token != "" {
		begin = append(begin, "-session-token", *token)
	}
	begin = append(begin, *change)
	end := func(outcome string, extra ...string) int {
		return runStageEnd(ctx, deps, append(append(append([]string{}, conn...), "-outcome", outcome), append(extra, *change)...), getenv, stderr)
	}
	errBegin := errors.New("flow stage begin flow.land failed")
	begun := false
	l := land.Landing{Wt: *wt, Base: baseBranch, Stderr: stderr, Exec: deps.Exec,
		Sync: func(bool) error {
			err := land.Rebase(deps.Exec, nil, *wt, baseBranch)
			if errors.Is(err, land.ErrConflict) {
				return fmt.Errorf("%v — resolve keeping both sides' intent, git add, git rebase --continue, run lint and test, land again", err)
			}
			return err
		},
		Check: func(head string) error {
			first, err := scratchTracked(deps, *wt, head)
			if err == nil && first != "" {
				err = fmt.Errorf("HEAD %s tracks %s — untrack .flow/changes/ (git rm -r --cached .flow/changes), commit, and land again", head, first)
			}
			return err
		},
		NeedLint: func() (bool, error) {
			declared, err := lintDeclared(deps, *wt, getenv, stderr)
			if err != nil {
				err = errors.New(core.Sanitize(err.Error()))
			}
			return declared, err
		},
		BeforePush: func(bool) error {
			if begun {
				return nil
			}
			if code := runStageBegin(ctx, deps, begin, getenv, stderr); code != 0 {
				return fmt.Errorf("%w: exit %d", errBegin, code)
			}
			begun = true
			return nil
		}}
	got, err := l.Run()
	if errors.Is(err, land.ErrStaleLint) {
		err = fmt.Errorf("%v — run flow-guard run-verify-list %s lint, then land again", err, *wt)
	}
	if err != nil {
		reason := strings.Join(strings.Fields(err.Error()), " ")
		if begun {
			end("failed", "-reason", reason)
		}
		return refuse("%s", reason)
	}
	if code := end("completed"); code != 0 {
		return refuse("flow stage end flow.land exited %d after the push", code)
	}
	head, base := got.Head, got.Base
	fmt.Fprintf(stdout, "commit: %s\nbase: %s\n", head, base)
	return 0
}

// runInteractiveClose saves the session's change files, stops worktree
// processes, removes the session worktree and local/remote branch, and marks
// the change FINISHED.
func runInteractiveClose(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow interactive close", flag.ContinueOnError)
	fset.SetOutput(stderr)
	var addr string
	registerRecordsAddrFlag(fset, &addr, getenv)
	timeout := fset.Duration("timeout", defaultTimeout, "store request timeout")
	mainDir := fset.String("C", "", "main checkout directory (default: cwd)")
	if err := fset.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprint(stderr, interactiveUsage)
		return 2
	}
	if fset.NArg() != 1 {
		fmt.Fprint(stderr, interactiveUsage)
		return 2
	}
	name := fset.Arg(0)
	d, err := deps.workDir(*mainDir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		return 2
	}
	*mainDir = d
	physical, err := filepath.EvalSymlinks(*mainDir)
	if err != nil {
		physical = *mainDir
	}
	wt := filepath.Join(core.SiblingRoot(physical), name)
	if fi, err := os.Stat(wt); err == nil && fi.IsDir() {
		if code := runChange(ctx, deps, []string{"save", "-addr", addr, "-timeout", timeout.String(), "-C", wt, name}, getenv, io.Discard, stderr); code != 0 {
			return code
		}
		gitops.StopProcesses(deps.guardEnv(getenv, *mainDir), []string{wt}, io.Discard)
		if out, err := deps.gitCombined(*mainDir, "worktree", "remove", wt); err != nil {
			fmt.Fprintf(stderr, "flow: interactive close: git worktree remove %s: %v: %s\n", wt, err, strings.TrimSpace(out))
			return 1
		}
	}
	_, _ = deps.gitCombined(*mainDir, "branch", "-D", name)
	_, _ = deps.gitCombined(*mainDir, "push", "origin", "--delete", name)

	var getBuf strings.Builder
	if code := runStateGet(ctx, deps, []string{"-addr", addr, "-timeout", timeout.String(), "-C", *mainDir, name}, getenv, &getBuf, stderr); code != 0 {
		return code
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(getBuf.String()), &rec); err != nil {
		fmt.Fprintf(stderr, "flow: interactive close: parse state: %v\n", err)
		return 1
	}
	rec["state"] = "FINISHED"
	rec["updatedBy"] = "/flow-interactive close"
	delete(rec, "synthetic")
	body, err := json.Marshal(rec)
	if err != nil {
		fmt.Fprintf(stderr, "flow: interactive close: marshal state: %v\n", err)
		return 1
	}
	if code := runStateSet(ctx, deps, []string{"-addr", addr, "-timeout", timeout.String(), "-C", *mainDir, name}, getenv, strings.NewReader(string(body)), stdout, stderr); code != 0 {
		return code
	}
	fmt.Fprintln(stdout, string(body))
	return 0
}
