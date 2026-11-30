package main

// request.go — `flow record request begin|end` (KAN-1061): one
// /flow-interactive request's record, and the guard a landed end runs
// before anything is written (design.md's Request-end guard).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/client"
	"github.com/tweety53/agents/stats/internal/fallback"
	"github.com/tweety53/agents/stats/internal/guard"
	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/stages"
)

// requestOutcomes is the closed set `request end -outcome` accepts.
var requestOutcomes = []string{"landed", "answered", "dropped"}

// runRecordRequest routes `flow record request` to its two halves.
func runRecordRequest(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, recordUsage)
		return 2
	}
	switch args[0] {
	case "begin":
		return runRecordRequestBegin(ctx, args[1:], getenv, stdout, stderr)
	case "end":
		return runRecordRequestEnd(ctx, args[1:], getenv, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "flow: unknown record request command %q\n", args[0])
		fmt.Fprint(stderr, recordUsage)
		return 2
	}
}

// requireRequestN refuses an -n that is not a positive integer.
func requireRequestN(n int, stderr io.Writer) bool {
	if n <= 0 {
		fmt.Fprintf(stderr, "flow: -n must be a positive integer, got %d\n", n)
		fmt.Fprint(stderr, recordUsage)
		return false
	}
	return true
}

// runRecordRequestBegin implements `flow record request begin`: a
// request's receipt, or an amendment of its title or brainstorm reason.
func runRecordRequestBegin(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow record request begin", flag.ContinueOnError)
	fset.SetOutput(stderr)
	var f recordIdentityFlags
	registerRecordIdentityFlags(fset, &f, getenv)
	n := fset.Int("n", 0, "the request's number in the session, a positive integer (required)")
	title := fset.String("title", "", "the request in one line")
	reason := fset.String("brainstorm-reason", "", "why the request needs a brainstorm")
	if ok, code := parseRecordFlags(fset, &f, args, getenv, stderr); !ok {
		return code
	}
	if !requireRequestN(*n, stderr) {
		return 2
	}
	if *title == "" && *reason == "" {
		fmt.Fprintln(stderr, "flow: -title or -brainstorm-reason is required")
		fmt.Fprint(stderr, recordUsage)
		return 2
	}

	projectKey, _, err := fallback.ProjectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}
	now := time.Now().UTC()
	in := records.RequestBegin{N: *n, Title: *title, BrainstormReason: *reason, ReceivedAt: &now}
	_, callErr := callRecord(ctx, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) (records.Request, error) {
		return cl.BeginRequest(ctx, projectKey, f.change, in)
	})
	if callErr == nil {
		fmt.Fprintf(stdout, "recorded: request %d\n", *n)
	}
	return classifyRecordWrite(callErr, projectKey, f.change, "request-begin", in, stderr, getenv)
}

// runRecordRequestEnd implements `flow record request end`: a request's
// outcome. landed takes -commit and -base and runs gateLandedRequest
// before the write; answered and dropped take neither, and dropped
// alone takes -reason, which it requires.
func runRecordRequestEnd(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow record request end", flag.ContinueOnError)
	fset.SetOutput(stderr)
	var f recordIdentityFlags
	registerRecordIdentityFlags(fset, &f, getenv)
	n := fset.Int("n", 0, "the request's number in the session, a positive integer (required)")
	outcome := fset.String("outcome", "", "landed, answered or dropped (required)")
	commit := fset.String("commit", "", "landed only: the request's last landed commit, a full sha")
	base := fset.String("base", "", "landed only: origin/<base> right after the request's first landing rebase, a full sha")
	reason := fset.String("reason", "", "dropped only, required: why the request was dropped, for the operator to read")
	if ok, code := parseRecordFlags(fset, &f, args, getenv, stderr); !ok {
		return code
	}
	if !requireRequestN(*n, stderr) {
		return 2
	}
	if (*outcome == "dropped") != (*reason != "") {
		fmt.Fprintln(stderr, "flow: -outcome dropped requires -reason, and only dropped takes it")
		fmt.Fprint(stderr, recordUsage)
		return 2
	}
	if !slices.Contains(requestOutcomes, *outcome) {
		fmt.Fprintf(stderr, "flow: -outcome %q must be one of %s\n", *outcome, strings.Join(requestOutcomes, ", "))
		fmt.Fprint(stderr, recordUsage)
		return 2
	}
	if *outcome == "landed" {
		if !requireRecordFlags(stderr, [2]string{"-commit", *commit}, [2]string{"-base", *base}) {
			return 2
		}
	} else if *commit != "" || *base != "" {
		fmt.Fprintf(stderr, "flow: -outcome %s takes neither -commit nor -base\n", *outcome)
		fmt.Fprint(stderr, recordUsage)
		return 2
	}
	for _, sha := range [][2]string{{"-commit", *commit}, {"-base", *base}} {
		if err := validateCommitSHA(sha[0], sha[1]); err != nil {
			fmt.Fprintf(stderr, "flow: %v\n", err)
			return 2
		}
	}

	dirKey, _, err := fallback.ProjectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}
	// A request may land in another repository of the operator's: -C then
	// names that repository's worktree, where the git and lint checks run,
	// while the request's stage runs and row live under the project flowd
	// knows the change under. With flowd unreachable that project is
	// unknown, and a -C repository holding no <change> branch is not the
	// change's own: journalling under its key would lose the end on replay.
	found, findErr := callRecord(ctx, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) ([]client.StateChange, error) {
		return cl.FindState(ctx, f.change)
	})
	projectKey := dirKey
	if findErr == nil && len(found) == 1 {
		projectKey = found[0].ProjectKey
	}
	if errors.Is(findErr, client.ErrUnavailable) && exec.Command("git", "-C", f.dir, "rev-parse", "-q", "--verify", "refs/heads/"+f.change).Run() != nil {
		fmt.Fprintf(stderr, "flow: record request end refused: store unreachable and %s holds no %s branch — the change's project cannot be resolved; end it once flowd answers\n", f.dir, f.change)
		return 1
	}
	if *outcome == "landed" {
		if code := gateLandedRequest(ctx, f, projectKey, *n, *commit, *base, stderr, getenv); code != 0 {
			return code
		}
	}
	now := time.Now().UTC()
	in := records.RequestEnd{N: *n, Outcome: *outcome, CommitSHA: *commit, BaseSHA: *base, Reason: *reason, EndedAt: &now}
	_, callErr := callRecord(ctx, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) (records.Request, error) {
		return cl.EndRequest(ctx, projectKey, f.change, in)
	})
	if callErr == nil {
		fmt.Fprintf(stdout, "recorded: request %d %s\n", *n, *outcome)
	}
	return classifyRecordWrite(callErr, projectKey, f.change, "request-end", in, stderr, getenv)
}

// gateLandedRequest is design.md's Request-end guard, run in-process before
// the write, after the change's project lookup: the
// change's checkout (the carrying linked worktree on branch <change>-r<n>,
// else the first linked worktree carrying .superpowers/sdd/<change>/, else the
// main checkout when it carries it), commit an ancestor of
// origin/<base> and base an ancestor of commit, .superpowers/ gitignored in
// that checkout and tracked at commit by no path, commit the sha the
// checkout's flow-lint-green holds when it declares a `## lint` list (a
// green lint list stamped it — kan-1081 self-review, F1), the request's
// latest /flow-interactive flow.verify run ended completed, and -- when
// check-visual-trigger matches base..commit's files -- that same run
// carrying a metrics.screenshot that
// names a file modified between the run's begin and end; no duration is
// evidence. A store that cannot be reached
// skips the stage-run read, with one ⚠ line. 0 passes; 1
// refuses with one line naming the failed check.
func gateLandedRequest(ctx context.Context, f recordIdentityFlags, projectKey string, n int, commit, base string, stderr io.Writer, getenv func(string) string) int {
	refuse := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "flow: record request end refused: "+format+"\n", a...)
		return 1
	}
	wt := ""
	if main, carrying, err := changeCheckouts(f.dir, f.change); err == nil {
		for _, c := range carrying {
			if fi, err := os.Stat(filepath.Join(c, ".superpowers/sdd", f.change)); err != nil || !fi.IsDir() {
				continue
			}
			if c != main {
				// Request n's parallel executor worktree, on <change>-r<n>,
				// wins over the session worktree listed before it.
				head, _ := exec.Command("git", "-C", c, "symbolic-ref", "--short", "HEAD").Output()
				if strings.TrimSpace(string(head)) == fmt.Sprintf("%s-r%d", f.change, n) {
					wt = c
					break
				}
				if wt == "" || wt == main {
					wt = c
				}
				continue
			}
			if wt == "" {
				wt = c
			}
		}
	}
	if wt == "" {
		return refuse("no checkout of %s carries .superpowers/sdd/%s/ — pass -C the session's worktree", f.dir, f.change)
	}

	env := core.Env{Getenv: getenv, Dir: wt}
	var out, errBuf bytes.Buffer
	if code := guard.Registry["resolve-base-branch"]([]string{wt}, env, &out, &errBuf); code != 0 {
		return refuse("resolve-base-branch exited %d on %s: %s", code, wt, strings.TrimSpace(errBuf.String()))
	}
	branch := strings.TrimSpace(out.String())
	if exec.Command("git", "-C", wt, "merge-base", "--is-ancestor", commit, "origin/"+branch).Run() != nil {
		return refuse("-commit %s is not on origin/%s — land it first", commit, branch)
	}
	if exec.Command("git", "-C", wt, "merge-base", "--is-ancestor", base, commit).Run() != nil {
		return refuse("-base %s is not an ancestor of -commit %s", base, commit)
	}
	// The session's edit scripts live under .superpowers/sdd/<change>/ in
	// this checkout: a project that does not ignore the directory lands them
	// on its default branch with the first request (kan-1080 self-review, F3).
	if exec.Command("git", "-C", wt, "check-ignore", "-q", "--no-index", ".superpowers/").Run() != nil {
		return refuse(".superpowers/ is not gitignored in %s — add it to the project's root .gitignore, untrack it (git rm -r --cached .superpowers), land that, and end again", wt)
	}
	first, err := scratchTracked(wt, commit)
	if err != nil {
		return refuse("%v", err)
	}
	if first != "" {
		return refuse("-commit %s tracks %s — untrack .superpowers/ (git rm -r --cached .superpowers), land that, and end again", commit, first)
	}
	if lintDeclared(wt, getenv) {
		if green := lintGreenAt(wt); green != commit {
			return refuse("-commit %s is not the commit a green lint list stamped (flow-lint-green holds %q) — run flow-guard run-verify-list %s lint on it (step 4) and end again", commit, green, wt)
		}
	}
	files, err := exec.Command("git", "-C", wt, "diff", "--name-only", base+".."+commit).Output()
	if err != nil {
		return refuse("git diff --name-only %s..%s failed in %s: %v", base, commit, wt, err)
	}

	verify, err := latestRequestRun(ctx, f, projectKey, n, "flow.verify")
	if errors.Is(err, client.ErrUnavailable) && !errors.Is(err, client.ErrDaemonAnswered) {
		fmt.Fprintf(stderr, "⚠ flow: store unreachable — skipped request %d's verify read; the git checks passed\n", n)
		return 0
	}
	if err != nil {
		return refuse("read request %d's verify runs: %v", n, err)
	}
	switch {
	case verify == nil:
		return refuse("request %d has no verify (flow.verify run carrying -request %d)", n, n)
	case verify.Outcome == nil || *verify.Outcome != stages.OutcomeCompleted:
		return refuse("request %d's latest verify (flow.verify) is %s, not completed", n, runOutcome(verify))
	}

	out.Reset()
	errBuf.Reset()
	env.Stdin = bytes.NewReader(files)
	switch code := guard.Registry["check-visual-trigger"]([]string{wt}, env, &out, &errBuf); {
	case code == 1:
		return 0
	case code == 2 && strings.Contains(errBuf.String(), "VISUAL-TRIGGER-NOT-CONFIGURED"):
		return 0
	case code != 0:
		return refuse("check-visual-trigger cannot answer: %s", strings.TrimSpace(errBuf.String()))
	}

	ended := ""
	if verify.EndedAt != nil {
		ended = *verify.EndedAt
	}
	endAt, err := time.Parse(time.RFC3339Nano, ended)
	if err != nil {
		return refuse("request %d's latest verify (flow.verify) carries an unreadable endedAt %q", n, ended)
	}
	startAt, _ := time.Parse(time.RFC3339Nano, verify.StartedAt) // parsed by latestRequestRun
	var metrics struct {
		Screenshot string `json:"screenshot"`
	}
	if len(verify.Metrics) > 0 {
		_ = json.Unmarshal(verify.Metrics, &metrics) // an unreadable object reads as no screenshot
	}
	if metrics.Screenshot == "" {
		return refuse("request %d's latest verify (flow.verify) carries no -screenshot — end it with -screenshot <the screenshot read> (step 7)", n)
	}
	fi, err := os.Stat(metrics.Screenshot)
	if err != nil {
		return refuse("request %d's verify screenshot %s: %v", n, metrics.Screenshot, err)
	}
	if at := fi.ModTime(); at.Before(startAt) || at.After(endAt) {
		return refuse("request %d's verify screenshot %s was taken at %s, outside its run %s–%s", n, metrics.Screenshot, at.UTC().Format(time.RFC3339Nano), verify.StartedAt, ended)
	}
	return 0
}

// scratchTracked is the first path under .superpowers/ that commit tracks
// in wt, "" for none (kan-1080 self-review, F3).
func scratchTracked(wt, commit string) (string, error) {
	tracked, err := exec.Command("git", "-C", wt, "ls-tree", "-r", "--name-only", commit, "--", ".superpowers").Output()
	if err != nil {
		return "", fmt.Errorf("git ls-tree %s -- .superpowers failed in %s: %v", commit, wt, err)
	}
	first, _, _ := strings.Cut(strings.TrimSpace(string(tracked)), "\n")
	return first, nil
}

// lintGreenAt is the sha wt's `flow-lint-green` holds — the HEAD a green
// lint list stamped (run-verify-list's THE LINT STAMP) — "" when absent.
func lintGreenAt(wt string) string {
	p, err := exec.Command("git", "-C", wt, "rev-parse", "--path-format=absolute", "--git-path", "flow-lint-green").Output()
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(strings.TrimSpace(string(p)))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// lintDeclared reports whether wt's .flow/project.md declares a `## lint`
// list: with none, no list could stamp flow-lint-green.
func lintDeclared(wt string, getenv func(string) string) bool {
	return guard.Registry["project-get"]([]string{wt, "lint"}, core.Env{Getenv: getenv, Dir: wt}, io.Discard, io.Discard) == 0
}

// latestRequestRun reads the change's /flow-interactive runs of stage and
// returns request n's latest by start, nil when it has none.
func latestRequestRun(ctx context.Context, f recordIdentityFlags, projectKey string, n int, stage string) (*client.StageRunRow, error) {
	runs, err := callRecord(ctx, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) ([]client.StageRunRow, error) {
		return cl.ListStageRuns(ctx, projectKey, f.change, string(stages.FlowInteractive), stage)
	})
	if err != nil {
		return nil, err
	}
	var latest *client.StageRunRow
	var latestAt time.Time
	for i, r := range runs {
		if r.Request == nil || *r.Request != n {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, r.StartedAt)
		if err != nil {
			return nil, fmt.Errorf("a %s run carries an unreadable startedAt %q", stage, r.StartedAt)
		}
		if latest == nil || at.After(latestAt) {
			latest, latestAt = &runs[i], at
		}
	}
	return latest, nil
}

// runOutcome is a run's outcome, "open" while it has none.
func runOutcome(r *client.StageRunRow) string {
	if r.Outcome == nil {
		return "open"
	}
	return *r.Outcome
}
