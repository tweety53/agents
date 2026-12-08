package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/tweety53/agents/stats/internal/client"
	"github.com/tweety53/agents/stats/internal/fallback"
	"github.com/tweety53/agents/stats/internal/records"
)

// runRecordOlder implements `flow record older`: one late review's older
// defect -- an `older:` line, a defect the fix diff did not cause -- recorded
// against the change, for landing to file into Jira (`flow-guard
// older-file`). -list prints the project's rows across its changes instead.
func runRecordOlder(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow record older", flag.ContinueOnError)
	fset.SetOutput(stderr)
	var f recordIdentityFlags
	registerRecordIdentityFlags(fset, &f, getenv)
	text := fset.String("text", "", "the older: line, verbatim: <defect> — <file:line> (required unless -list)")
	list := fset.Bool("list", false, "print the project's older defects, every change's, as a JSON array")

	if err := fset.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "flow: %v\n", err)
		fmt.Fprint(stderr, recordUsage)
		return 2
	}
	noteAddrUsage(fset, stderr, f.addr, getenv)
	if *list {
		return runRecordOlderList(ctx, fset, f, *text, stdout, stderr)
	}
	if err := finishRecordIdentityFlags(fset, &f); err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		fmt.Fprint(stderr, recordUsage)
		return 2
	}
	if !requireRecordFlags(stderr, [2]string{"-text", *text}) {
		return 2
	}
	if code := requireChangeCheckout(ctx, f.addr, f.timeout, f.dir, f.change, stderr); code != 0 {
		return code
	}

	projectKey, _, err := fallback.ProjectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}
	out, callErr := callRecord(ctx, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) (records.Older, error) {
		return cl.RecordOlder(ctx, projectKey, f.change, records.Older{Text: *text})
	})
	if callErr == nil {
		fmt.Fprintf(stdout, "recorded: older %d\n", out.ID)
	}
	return classifyRecordWrite(callErr, "older", stderr)
}

// runRecordOlderList prints the project's older defects as a JSON array,
// "[]" for none; -text and -change are refused beside -list.
func runRecordOlderList(ctx context.Context, fset *flag.FlagSet, f recordIdentityFlags, text string, stdout, stderr io.Writer) int {
	if text != "" || f.change != "" {
		fmt.Fprintln(stderr, "flow: -list takes neither -text nor -change")
		fmt.Fprint(stderr, recordUsage)
		return 2
	}
	if err := finishRecordConnFlags(fset, &f); err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		fmt.Fprint(stderr, recordUsage)
		return 2
	}
	projectKey, _, err := fallback.ProjectKey(f.dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}
	out, callErr := callRecord(ctx, f.addr, f.timeout, func(ctx context.Context, cl *client.Client) ([]records.Older, error) {
		return cl.ListOlder(ctx, projectKey)
	})
	if callErr != nil {
		return storeFailed(stderr, "older", callErr)
	}
	if out == nil {
		out = []records.Older{}
	}
	body, err := json.Marshal(out)
	if err != nil {
		fmt.Fprintf(stderr, "flow: encode older: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, string(body))
	return 0
}
