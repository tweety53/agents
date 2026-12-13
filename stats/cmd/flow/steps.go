package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/client"
	"github.com/tweety53/agents/stats/internal/fallback"
)

const stepsUsage = `usage: flow steps [-C dir] [-addr url] [-timeout dur] [-json] [<name>]

Print the change's derived abstract step list from flowd. When <name> is
omitted, the project's sole open change is used.
`

func runSteps(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fset := flag.NewFlagSet("flow steps", flag.ContinueOnError)
	fset.SetOutput(stderr)
	var addr, dir string
	var timeout time.Duration
	var asJSON bool
	registerRecordsAddrFlag(fset, &addr, getenv)
	fset.DurationVar(&timeout, "timeout", defaultTimeout, "store request timeout")
	registerDirFlag(fset, &dir)
	fset.BoolVar(&asJSON, "json", false, "emit JSON instead of text lines")

	pos, err := parseInterspersed(fset, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "flow: %v\n", err)
		fmt.Fprint(stderr, stepsUsage)
		return 2
	}
	noteAddrUsage(fset, stderr, addr, getenv)
	if len(pos) > 1 {
		fmt.Fprintln(stderr, "flow: expected at most one argument, the change name")
		fmt.Fprint(stderr, stepsUsage)
		return 2
	}
	resolvedDir, err := resolveFlagDir(dir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: %v\n", err)
		return 1
	}
	projectKey, _, err := fallback.ProjectKey(resolvedDir)
	if err != nil {
		fmt.Fprintf(stderr, "flow: resolve project key: %v\n", err)
		return 1
	}

	c := client.New(addr, &http.Client{Timeout: timeout})

	name := ""
	if len(pos) == 1 {
		name = pos[0]
	} else {
		listCtx, listCancel := context.WithTimeout(ctx, timeout)
		open, err := c.ListOpenChanges(listCtx, projectKey)
		listCancel()
		if err != nil {
			return storeUnreachable(stderr, err)
		}
		switch len(open) {
		case 0:
			fmt.Fprintln(stderr, "flow: no open changes in project")
			return 1
		case 1:
			name = open[0].Name
		default:
			names := make([]string, len(open))
			for i, o := range open {
				names[i] = o.Name
			}
			fmt.Fprintf(stderr, "flow: multiple open changes (%s) — pass <name>\n", strings.Join(names, ", "))
			return 1
		}
	}

	getSteps := func(target string) (client.StepsResponse, error) {
		reqCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		return c.GetSteps(reqCtx, projectKey, target)
	}

	resp, err := getSteps(name)
	if err != nil {
		if errors.Is(err, client.ErrNotFound) {
			if resolved, ambiguous, candidates := resolvePrefixCandidate(ctx, addr, timeout, projectKey, name); resolved != "" {
				resp, err = getSteps(resolved)
			} else if ambiguous {
				names := make([]string, len(candidates))
				for i, cand := range candidates {
					names[i] = cand.Name
				}
				fmt.Fprintf(stderr, "flow: ambiguous change prefix %q (%s)\n", name, strings.Join(names, ", "))
				return 2
			}
		}
		if err != nil {
			if errors.Is(err, client.ErrNotFound) {
				fmt.Fprintf(stderr, "flow: no state recorded for %s\n", name)
				return 1
			}
			return storeUnreachable(stderr, err)
		}
	}

	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(resp); err != nil {
			fmt.Fprintf(stderr, "flow: encode steps: %v\n", err)
			return 1
		}
		return 0
	}

	for _, s := range resp.Steps {
		if s.Detail != "" {
			fmt.Fprintf(stdout, "[%s] %s (%s)\n", s.Status, s.Title, s.Detail)
		} else {
			fmt.Fprintf(stdout, "[%s] %s\n", s.Status, s.Title)
		}
	}
	return 0
}
