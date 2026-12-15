package integrate

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/client"
	"github.com/tweety53/agents/stats/internal/fallback"
	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard older-file — file the project's older defects (`flow record
// older` rows, every change's, not yet filed) into Jira at landing, through
// the records flowd's POST /api/v1/jira/older: "Older issues <PROJECT> #<n>"
// Tasks of at most ten lines, <PROJECT> the prefix of <name>'s Jira issue.
//
// Usage: flow-guard older-file <name>
//
// The project is the one of the checkout it runs in. Prints one line:
//
//	older: filed <N> in <KEY>[, <KEY>...]
//	older: none to file
//	⚠ Jira: skipped — <reason>
//
// A skip (no Jira block on flowd, no Jira issue on the change, a Jira or
// flowd failure) leaves the rows unfiled for the next landing and exits 0:
// it never stops a landing. Exit 2 is usage or a name that is not a plain
// change name.
func init() { core.Registry["older-file"] = olderFile }

// olderFileTimeout outlasts flowd's own Jira retry budget.
const olderFileTimeout = 30 * time.Second

// olderFileTransport is the records client's transport; nil is
// http.DefaultTransport. Tests answer in process through it.
var olderFileTransport http.RoundTripper

func olderFile(args []string, env core.Env, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: flow-guard older-file <name>")
		core.Reason(env, "usage")
		return 2
	}
	name := args[0]
	if !core.PlainChangeName(name) {
		fmt.Fprintf(stderr, "older-file: %q is not a change name\n", name)
		core.Reason(env, "bad-change-name")
		return 2
	}
	core.RecordChange(env, name)
	skip := func(reason any) int {
		fmt.Fprintf(stdout, "⚠ Jira: skipped — %v\n", reason)
		return 0
	}
	project, err := olderProjectKey(env)
	if err != nil {
		return skip(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), olderFileTimeout)
	defer cancel()
	out, err := client.New(core.RecordsAddr(env), &http.Client{Timeout: olderFileTimeout, Transport: olderFileTransport}).FileOlder(ctx, project, name)
	if err != nil {
		return skip(err)
	}
	if out.Filed == 0 {
		fmt.Fprintln(stdout, "older: none to file")
		return 0
	}
	fmt.Fprintf(stdout, "older: filed %d in %s\n", out.Filed, strings.Join(out.Keys, ", "))
	return 0
}

// olderProjectKey is fallback.ProjectKey of env's directory, its git read
// through env.Exec: the key of the main checkout that owns it.
func olderProjectKey(env core.Env) (string, error) {
	key, _, err := fallback.ProjectKeyFrom(core.Abs(env, "."), func(abs string) (string, error) {
		r := core.Git(env, 0)("-C", abs, "rev-parse", "--git-common-dir")
		return string(r.Stdout), core.ResultErr(r)
	})
	return key, err
}
