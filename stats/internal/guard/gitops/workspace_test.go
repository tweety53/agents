package gitops

import (
	"errors"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// Every docker call goes to FakeExec, which stands in for flow-postgres: the
// psql existence check is its database checker.
const (
	wsCheck  = "docker exec flow-postgres psql -U flow -d flow -tAc select 1 from pg_database where datname = 'flow_x'"
	wsCreate = "docker exec flow-postgres createdb -U flow flow_x"
	wsDrop   = "docker exec flow-postgres dropdb -U flow --if-exists flow_x"
	wsForce  = "docker exec flow-postgres dropdb -U flow --if-exists --force flow_x_uitest"
)

// TestWorkspaceRefusals: every refusal exits 2 before any docker call.
func TestWorkspaceRefusals(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		label string
		args  []string
		want  string
	}{
		{"create refuses an empty id", []string{"create", ""}, "ERROR: a workspace id is required (refusing to operate on the shared flow database)"},
		{"create refuses a missing id", []string{"create"}, "ERROR: a workspace id is required"},
		{"remove refuses an empty id", []string{"remove", ""}, "ERROR: a workspace id is required"},
		{"remove refuses a missing id", []string{"remove"}, "ERROR: a workspace id is required"},
		{"no command prints usage", nil, "usage: flow-guard workspace {create|remove} <id> [--force]\n       --force is accepted only by remove"},
		{"an id outside [a-z0-9-] is refused", []string{"create", "Bad"}, "ERROR: workspace id 'Bad' is not [a-z0-9-]; refusing to build a database name from it"},
		{"an unknown flag is refused", []string{"remove", "x", "--nope"}, "ERROR: unrecognized argument '--nope'\nusage: flow-guard workspace"},
		{"--force on create is refused", []string{"create", "x", "--force"}, "ERROR: unrecognized argument '--force'"},
		{"remove --force refuses a database not ending in _uitest", []string{"remove", "x", "--force"}, "ERROR: --force refused: database 'flow_x' does not end in _uitest"},
		{"an unknown command prints usage", []string{"frob", "x"}, "usage: flow-guard workspace"},
	} {
		t.Run(c.label, func(t *testing.T) {
			t.Parallel()
			f := newFx("", nil, nil)
			rc, out, errb := f.run(workspace, c.args...)
			if rc != 2 || !strings.HasPrefix(errb, c.want) || out != "" || len(f.fe.Calls) != 0 {
				t.Fatalf("rc=%d stdout=%q stderr=%q calls=%d", rc, out, errb, len(f.fe.Calls))
			}
		})
	}
}

func TestWorkspace(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		label   string
		args    []string
		answers map[string]core.Result
		rc      int
		out     string
		err     string
		ran     string
	}{
		{"create makes a missing database", []string{"create", "x"},
			map[string]core.Result{wsCheck: ok(""), wsCreate: ok("")}, 0, "created flow_x\n", "", wsCreate},
		{"create is a no-op on an existing database", []string{"create", "x"},
			map[string]core.Result{wsCheck: ok("1\n")}, 0, "", "", ""},
		{"an unreachable container is its own non-zero exit", []string{"create", "x"},
			map[string]core.Result{wsCheck: failMsg(3, "docker: daemon down\n")}, 3, "",
			"docker: daemon down\nERROR: could not reach flow-postgres to check for flow_x\n", ""},
		{"a failed createdb", []string{"create", "x"},
			map[string]core.Result{wsCheck: ok(""), wsCreate: code(1)}, 1, "", "ERROR: createdb failed for flow_x\n", wsCreate},
		{"remove drops the database", []string{"remove", "x"},
			map[string]core.Result{wsDrop: ok("")}, 0, "", "", wsDrop},
		{"remove fails against a held connection", []string{"remove", "x"},
			map[string]core.Result{wsDrop: failMsg(1, "is being accessed by other users\n")}, 1, "",
			"is being accessed by other users\nERROR: dropdb failed for flow_x\n", wsDrop},
		{"a signal-killed docker is bash's 128+15", []string{"remove", "x"},
			map[string]core.Result{wsDrop: code(128 + 15)}, 128 + 15, "", "ERROR: dropdb failed for flow_x\n", wsDrop},
		{"remove --force drops a _uitest database", []string{"remove", "x-uitest", "--force"},
			map[string]core.Result{wsForce: ok("")}, 0, "", "", wsForce},
		{"a failed remove --force", []string{"remove", "x-uitest", "--force"},
			map[string]core.Result{wsForce: code(1)}, 1, "", "ERROR: dropdb --force failed for flow_x_uitest\n", wsForce},
		{"docker that cannot start is 127", []string{"remove", "x"},
			map[string]core.Result{wsDrop: {Code: 126, Err: errors.New("no docker")}}, 127, "", "ERROR: dropdb failed for flow_x\n", wsDrop},
	} {
		t.Run(c.label, func(t *testing.T) {
			t.Parallel()
			f := newFx("", c.answers, nil)
			rc, out, errb := f.run(workspace, c.args...)
			if rc != c.rc || out != c.out || errb != c.err {
				t.Fatalf("rc=%d stdout=%q stderr=%q", rc, out, errb)
			}
			if c.ran != "" && !f.called(c.ran) {
				t.Errorf("%q did not run", c.ran)
			}
		})
	}
}
