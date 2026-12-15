package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/client"
	"github.com/tweety53/agents/stats/internal/fallback"
)

const policyUsage = `usage: flow policy get [-addr url] [-timeout dur]

Every role's allowed pairs live in flowd's store (kan-1103); the Agent roles
view edits them. get prints them as one JSON object,
{role: {base: [...], optin: [...]}}, and caches
every good answer at <state dir>/policy-cache.json; with flowd unreachable
it prints that cache, one warning on stderr.

Exit codes: 0 done; 1 the store could not be reached and no cache exists;
2 usage.
`

// storeConnFlags is `flow policy`'s store connection.
type storeConnFlags struct {
	addr    string
	timeout time.Duration
}

func registerStoreConnFlags(fset *flag.FlagSet, f *storeConnFlags, getenv func(string) string) {
	registerRecordsAddrFlag(fset, &f.addr, getenv)
	fset.DurationVar(&f.timeout, "timeout", defaultTimeout, "store request timeout")
}

// policyCachePath is where `flow policy get` keeps its last good answer.
func policyCachePath(getenv func(string) string) string {
	return filepath.Join(fallback.StateRoot(getenv), "policy-cache.json")
}

func runPolicy(ctx context.Context, deps cmdDeps, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, policyUsage)
		return 2
	}
	var f storeConnFlags
	fset := flag.NewFlagSet("flow policy "+args[0], flag.ContinueOnError)
	registerStoreConnFlags(fset, &f, getenv)
	if args[0] != "get" {
		fmt.Fprintf(stderr, "flow: unknown policy command %q\n", args[0])
		fmt.Fprint(stderr, policyUsage)
		return 2
	}
	fset.SetOutput(stderr)
	if err := fset.Parse(args[1:]); err != nil || fset.NArg() != 0 {
		fmt.Fprint(stderr, policyUsage)
		return 2
	}
	noteAddrUsage(fset, stderr, f.addr, getenv)
	return runPolicyGet(ctx, deps, f, stdout, stderr, getenv)
}

// runPolicyGet prints the store's pairs and caches them; with the store
// unreachable it prints the cache instead (decision policy-cache), and with
// neither it exits 1 naming both.
func runPolicyGet(ctx context.Context, deps cmdDeps, f storeConnFlags, stdout, stderr io.Writer, getenv func(string) string) int {
	cache := policyCachePath(getenv)
	p, err := withFlowdClient(ctx, deps, f, func(ctx context.Context, cl *client.Client) (json.RawMessage, error) {
		return cl.Policy(ctx)
	})
	if err == nil {
		if werr := writePolicyCache(cache, p); werr != nil {
			fmt.Fprintf(stderr, "flow: policy get: could not write the cache: %v\n", werr)
		}
		fmt.Fprintf(stdout, "%s\n", p)
		return 0
	}
	b, rerr := os.ReadFile(cache)
	if rerr != nil || !json.Valid(b) {
		return storeFailed(stderr, "policy get", fmt.Errorf("%w; no usable cache at %s", err, cache))
	}
	fmt.Fprintf(stderr, "flow: policy get: flowd unreachable (%v); answering from the cache at %s\n", err, cache)
	fmt.Fprintf(stdout, "%s\n", strings.TrimSpace(string(b)))
	return 0
}

// writePolicyCache replaces the cache atomically, so a reader never sees a
// half-written file.
func writePolicyCache(path string, p []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".policy-cache-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(p); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// withFlowdClient runs call against a client under f's address and
// timeout, recovering from any panic in the client path and reporting it as
// client.ErrUnavailable.
func withFlowdClient[T any](ctx context.Context, deps cmdDeps, f storeConnFlags, call func(context.Context, *client.Client) (T, error)) (out T, err error) {
	defer func() {
		if r := recover(); r != nil {
			var zero T
			out, err = zero, fmt.Errorf("%w: recovered panic: %v", client.ErrUnavailable, r)
		}
	}()
	reqCtx, cancel := context.WithTimeout(ctx, f.timeout)
	defer cancel()
	return call(reqCtx, deps.client(f.addr, f.timeout))
}
