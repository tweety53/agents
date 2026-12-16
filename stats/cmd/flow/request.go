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
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/client"
	"github.com/tweety53/agents/stats/internal/guard"
	"github.com/tweety53/agents/stats/internal/guard/land"
	"github.com/tweety53/agents/stats/internal/records"
	"github.com/tweety53/agents/stats/internal/stages"
)

// requestOutcomes is the closed set `request end -outcome` accepts.
var requestOutcomes = []string{"landed", "answered", "dropped"}

// runRecordRequest routes `flow record request` to its two halves.
func runRecordRequest(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, recordUsage)
		return 2
	}
	switch args[0] {
	case "begin":
		return runRecordRequestBegin(ctx, deps, args[1:], getenv, stdout, stderr)
	case "end":
		return runRecordRequestEnd(ctx, deps, args[1:], getenv, stdout, stderr)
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
func runRecordRequestBegin(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow record request begin", flag.ContinueOnError)
	fset.SetOutput(stderr)
	var f recordIdentityFlags
	registerRecordIdentityFlags(fset, &f, getenv)
	n := fset.Int("n", 0, "the request's number in the session, a positive integer (required)")
	title := fset.String("title", "", "the request in one line")
	reason := fset.String("brainstorm-reason", "", "why the request needs a brainstorm")
	if ok, code := parseRecordFlags(deps, fset, &f, args, getenv, stderr); !ok {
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

	projectKey, _, err := deps.projectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}
	now := time.Now().UTC()
	in := records.RequestBegin{N: *n, Title: *title, BrainstormReason: *reason, ReceivedAt: &now}
	_, callErr := callRecord(ctx, deps, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) (records.Request, error) {
		return cl.BeginRequest(ctx, projectKey, f.change, in)
	})
	if callErr == nil {
		fmt.Fprintf(stdout, "recorded: request %d\n", *n)
	}
	return classifyRecordWrite(callErr, "request-begin", stderr)
}

// runRecordRequestEnd implements `flow record request end`: a request's
// outcome. landed takes -commit and -base and runs gateLandedRequest
// before the write; answered and dropped take neither, and dropped
// alone takes -reason, which it requires.
func runRecordRequestEnd(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow record request end", flag.ContinueOnError)
	fset.SetOutput(stderr)
	var f recordIdentityFlags
	registerRecordIdentityFlags(fset, &f, getenv)
	n := fset.Int("n", 0, "the request's number in the session, a positive integer (required)")
	outcome := fset.String("outcome", "", "landed, answered or dropped (required)")
	commit := fset.String("commit", "", "landed only: the request's last landed commit, a full sha")
	base := fset.String("base", "", "landed only: origin/<base> right after the request's first landing rebase, a full sha")
	reason := fset.String("reason", "", "dropped only, required: why the request was dropped, for the operator to read")
	if ok, code := parseRecordFlags(deps, fset, &f, args, getenv, stderr); !ok {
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

	dirKey, _, err := deps.projectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}
	// A request may land in another repository of the operator's: -C then
	// names that repository's worktree, where the git and lint checks run,
	// while the request's stage runs and row live under the project flowd
	// knows the change under.
	found, findErr := callRecord(ctx, deps, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) ([]client.StateChange, error) {
		return cl.FindState(ctx, f.change)
	})
	projectKey := dirKey
	if findErr == nil && len(found) == 1 {
		projectKey = found[0].ProjectKey
	}
	if errors.Is(findErr, client.ErrUnavailable) {
		return storeUnreachable(stderr, findErr)
	}
	if *outcome == "landed" {
		if code := gateLandedRequest(ctx, deps, f, projectKey, projectKey != dirKey, *n, *commit, *base, stderr, getenv); code != 0 {
			return code
		}
	}
	now := time.Now().UTC()
	in := records.RequestEnd{N: *n, Outcome: *outcome, CommitSHA: *commit, BaseSHA: *base, Reason: *reason, EndedAt: &now}
	_, callErr := callRecord(ctx, deps, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) (records.Request, error) {
		return cl.EndRequest(ctx, projectKey, f.change, in)
	})
	if callErr == nil {
		fmt.Fprintf(stdout, "recorded: request %d %s\n", *n, *outcome)
	}
	return classifyRecordWrite(callErr, "request-end", stderr)
}

// requestWorktree is the linked worktree on branch <change>-r<n>, found from
// git worktree list in dir with no sdd marker needed ("" for none).
func requestWorktree(deps cmdDeps, dir, change string, n int) string {
	out, err := deps.git(dir, "worktree", "list", "--porcelain")
	if err != nil {
		return ""
	}
	want := fmt.Sprintf("branch refs/heads/%s-r%d", change, n)
	wt := ""
	for line := range strings.Lines(out) {
		line = strings.TrimRight(line, "\n")
		if next, ok := strings.CutPrefix(line, "worktree "); ok {
			wt = next
		} else if line == want {
			return wt
		}
	}
	return ""
}

// hasSDDMarker reports whether wt carries .flow/sdd/<change>/ or
// .superpowers/sdd/<change>/.
func hasSDDMarker(wt, change string) bool {
	for _, sdd := range []string{".flow/sdd", ".superpowers/sdd"} {
		if fi, err := os.Stat(filepath.Join(wt, sdd, change)); err == nil && fi.IsDir() {
			return true
		}
	}
	return false
}

// gateLandedRequest is design.md's Request-end guard, run in-process before
// the write, after the change's project lookup: the
// change's checkout (the linked worktree on branch <change>-r<n>, found with
// or without the sdd marker for a same-repo request, else the first linked
// worktree carrying .superpowers/sdd/<change>/, else the main checkout when
// it carries it), commit an ancestor of
// origin/<base> and base an ancestor of commit, the scratch directory
// gitignored in the session's marker-carrying checkout and tracked at commit by no path, commit the sha the
// checkout's flow-lint-green holds when it declares a `## lint` list (a
// green lint list stamped it — kan-1081 self-review, F1), the request's
// latest /flow-interactive flow.verify run ended completed, and -- when
// check-visual-trigger matches base..commit's files -- that same run
// carrying a metrics.screenshot that
// names a file modified between the run's begin and end; no duration is
// evidence. A request landed in another repository (crossRepo: -C's
// project is not the change's) whose checkout carries no
// .superpowers/sdd/<change>/ (a markerless -r<n> worktree there does not
// count) is checked in -C's checkout itself, without
// the .superpowers/ checks: the session's scratch lives in the session's
// repository, not that one. The checkout's panel reports must each be matched
// by as many findings in the store for their round and slot as they declare.
// 0 passes; 1
// refuses with one line naming the failed check.
func gateLandedRequest(ctx context.Context, deps cmdDeps, f recordIdentityFlags, projectKey string, crossRepo bool, n int, commit, base string, stderr io.Writer, getenv func(string) string) int {
	refuse := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "flow: record request end refused: "+format+"\n", a...)
		return 1
	}
	// session is the change's marker-carrying checkout; req is request n's
	// own worktree. Lint and stamp are read in req; the scratch ignore check
	// runs in the checkout that carries the scratch.
	session := ""
	if main, carrying, err := changeCheckouts(deps, f.dir, f.change); err == nil {
		for _, c := range carrying {
			if !hasSDDMarker(c, f.change) {
				continue
			}
			if c != main {
				if session == "" || session == main {
					session = c
				}
				continue
			}
			if session == "" {
				session = c
			}
		}
	}
	wt, scratchWT := session, session
	if req := requestWorktree(deps, f.dir, f.change, n); req != "" {
		if hasSDDMarker(req, f.change) {
			wt, scratchWT = req, req
		} else if !crossRepo {
			wt = req
		}
	}
	if scratchWT == "" && crossRepo {
		if top, err := deps.gitRoot(f.dir); err == nil {
			wt = top
		}
	}
	if wt == "" {
		return refuse("no checkout of %s carries .flow/sdd/%s/ — pass -C the session's worktree", f.dir, f.change)
	}

	env := deps.guardEnv(getenv, wt)
	var out, errBuf bytes.Buffer
	if code := guard.Registry["resolve-base-branch"]([]string{wt}, env, &out, &errBuf); code != 0 {
		return refuse("resolve-base-branch exited %d on %s: %s", code, wt, strings.TrimSpace(errBuf.String()))
	}
	branch := strings.TrimSpace(out.String())
	if _, err := deps.git(wt, "merge-base", "--is-ancestor", commit, "origin/"+branch); err != nil {
		return refuse("-commit %s is not on origin/%s — land it first", commit, branch)
	}
	if _, err := deps.git(wt, "merge-base", "--is-ancestor", base, commit); err != nil {
		return refuse("-base %s is not an ancestor of -commit %s", base, commit)
	}
	// The session's edit scripts live under .superpowers/sdd/<change>/ in
	// this checkout: a project that does not ignore the directory lands them
	// on its default branch with the first request (kan-1080 self-review, F3).
	if scratchWT != "" {
		checkDir := ".flow/sdd/"
		if fi, err := os.Stat(filepath.Join(scratchWT, ".flow/sdd", f.change)); err != nil || !fi.IsDir() {
			checkDir = ".superpowers/"
		}
		if _, err := deps.git(scratchWT, "check-ignore", "-q", "--no-index", checkDir); err != nil {
			return refuse("%s is not gitignored in %s — add it to the project's root .gitignore, untrack it, land that, and end again", checkDir, scratchWT)
		}
	}
	first, err := scratchTracked(deps, wt, commit)
	if err != nil {
		return refuse("%v", err)
	}
	if first != "" {
		return refuse("-commit %s tracks %s — untrack scratch files (git rm -r --cached .flow/sdd .flow/changes .superpowers), land that, and end again", commit, first)
	}
	if lintDeclared(deps, wt, getenv) {
		if green := land.LintGreen(deps.Exec, nil, wt); green != commit {
			return refuse("-commit %s is not the commit a green lint list stamped (flow-lint-green holds %q) — run flow-guard run-verify-list %s lint on it (step 4) and end again", commit, green, wt)
		}
	}
	run, err := callRecord(ctx, deps, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) (records.Run, error) {
		return cl.GetRunRecord(ctx, projectKey, f.change)
	})
	if errors.Is(err, client.ErrUnavailable) && !errors.Is(err, client.ErrDaemonAnswered) {
		return storeUnreachable(stderr, err)
	}
	if err != nil {
		return refuse("read the change's findings: %v", err)
	}
	findingsJSON, err := json.Marshal(run.Findings)
	if err != nil {
		return refuse("encode the change's findings: %v", err)
	}
	unrecorded, err := land.UnrecordedPanelFindings(wt, findingsJSON)
	if err != nil {
		return refuse("%v", err)
	}
	if len(unrecorded) > 0 {
		return refuse("%s", unrecorded[0])
	}
	files, err := deps.git(wt, "diff", "--name-only", base+".."+commit)
	if err != nil {
		return refuse("git diff --name-only %s..%s failed in %s: %v", base, commit, wt, err)
	}

	verify, err := latestRequestRun(ctx, deps, f, projectKey, n, "flow.verify")
	if errors.Is(err, client.ErrUnavailable) && !errors.Is(err, client.ErrDaemonAnswered) {
		return storeUnreachable(stderr, err)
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
	env.Stdin = strings.NewReader(files)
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
func scratchTracked(deps cmdDeps, wt, commit string) (string, error) {
	tracked, err := deps.git(wt, "ls-tree", "-r", "--name-only", commit, "--", ".flow/sdd", ".flow/changes", ".superpowers")
	if err != nil {
		return "", fmt.Errorf("git ls-tree %s -- .flow/sdd .flow/changes .superpowers failed in %s: %v", commit, wt, err)
	}
	first, _, _ := strings.Cut(strings.TrimSpace(tracked), "\n")
	return first, nil
}

// lintDeclared reports whether wt's .flow/project.md declares a `## lint`
// list: with none, no list could stamp flow-lint-green.
func lintDeclared(deps cmdDeps, wt string, getenv func(string) string) bool {
	return guard.Registry["project-get"]([]string{wt, "lint"}, deps.guardEnv(getenv, wt), io.Discard, io.Discard) == 0
}

// latestRequestRun reads the change's /flow-interactive runs of stage and
// returns request n's latest by start, nil when it has none.
func latestRequestRun(ctx context.Context, deps cmdDeps, f recordIdentityFlags, projectKey string, n int, stage string) (*client.StageRunRow, error) {
	runs, err := callRecord(ctx, deps, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) ([]client.StageRunRow, error) {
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
