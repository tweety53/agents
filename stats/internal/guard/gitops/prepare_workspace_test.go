package gitops

// The retired scripts/test-prepare-workspace.sh, ported case for case: each
// subtest is named after that harness's `ok:` label, followed by the refusal
// paths the harness never exercised. Every fixture is a directory under
// t.TempDir() checked out on `flow/<name>` — the branch every apply
// worktree is created on, and the one place prepare-workspace reads the
// change name from; the branch is FakeExec's answer to the guard's one git
// call.
//
// Case 2's change name is kan-15-parallel-flow-task-lanes, worked by hand: id
// kan-15-fb13, id_underscored kan_15_fb13, offset 2760 — so the expected
// values are not this guard's own arithmetic.

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

type pwResult struct {
	rc       int
	out, err string
}

// pwProject is a worktree holding cfg as its .flow/project.yaml ("" for none).
func pwProject(t *testing.T, cfg string) string {
	t.Helper()
	// Not t.TempDir(): a subtest label holding `=` would put one in the
	// path the guard relays.
	dir, err := os.MkdirTemp("", "prepare-workspace-test.")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if cfg != "" {
		guardtest.WriteFile(t, filepath.Join(dir, ".flow", "project.yaml"), cfg)
	}
	return dir
}

// pwRun runs prepare-workspace with args, its worktree (the last argument)
// checked out on branch ("" for a detached HEAD).
func pwRun(t *testing.T, branch string, args ...string) pwResult {
	t.Helper()
	answers := map[string]core.Result{}
	if len(args) > 0 {
		key := "git -C " + args[len(args)-1] + " symbolic-ref --quiet --short HEAD"
		answers[key] = code(1)
		if branch != "" {
			answers[key] = ok(branch + "\n")
		}
	}
	f := newFx(t.TempDir(), answers, nil)
	rc, out, errb := f.run(prepareWorkspace, args...)
	return pwResult{rc, out, errb}
}

// pwLoopRun runs prepare-workspace on a worktree checked out on the loop branch
// [branch], and answers rc 99 when its output differs from a flow/<branch>
// worktree's — the whole branch is the change name.
func pwLoopRun(t *testing.T, branch string) pwResult {
	t.Helper()
	reference := pwRun(t, "flow/"+branch, pwProject(t, pwPortSection("8080")))
	r := pwRun(t, branch, pwProject(t, pwPortSection("8080")))
	if r.out != reference.out {
		r.rc = 99
	}
	return r
}

func pwPortSection(def string) string {
	return "workspace_isolation:\n  resources:\n    - {kind: port, variable: API_PORT, default: " + def + ", workspace: +<offset>}\n"
}

const pwDeclared = `workspace_isolation:
  resources:
    - {kind: database, variable: DB_URL, default: "jdbc:postgresql://localhost:5432/appdb", workspace: "jdbc:postgresql://localhost:5432/appdb_<id_underscored>"}
    - {kind: url, variable: MEDIA_BASE_URL, default: "http://localhost:9000/appdb-media", workspace: "http://localhost:9000/<value:MEDIA_BUCKET>"}
    - {kind: bucket, variable: MEDIA_BUCKET, default: appdb-media, workspace: appdb-media-<id>}
    - {kind: port, variable: API_PORT, default: "8080", workspace: +<offset>}
    - {kind: url, variable: WEB_URL, default: "http://localhost:8080", workspace: "http://localhost:<value:API_PORT>/<id>/<id_underscored>"}
    - {kind: cache index, variable: CACHE_INDEX, default: 0, workspace: probed}
  create: |
    ./scripts/workspace create
  remove: |
    ./scripts/workspace remove
`

func TestPrepareWorkspace(t *testing.T) {
	t.Parallel()

	type check struct {
		label string
		ok    func(r pwResult) bool
	}
	cases := []struct {
		name   string // the harness's case, for the reader
		run    func(t *testing.T) pwResult
		checks []check
	}{
		{"1a", func(t *testing.T) pwResult {
			return pwRun(t, "flow/kan-1-no-isolation", pwProject(t, "test:\n  commands: |\n    scripts/test-setup.sh\n"))
		}, []check{
			{"1a: no isolation section exits 0", func(r pwResult) bool { return r.rc == 0 }},
			{"1a: no isolation section prints nothing", func(r pwResult) bool { return r.out == "" }},
		}},
		{"1b", func(t *testing.T) pwResult {
			return pwRun(t, "flow/kan-2-no-config", pwProject(t, ""))
		}, []check{
			{"1b: no .flow/project.yaml exits 0", func(r pwResult) bool { return r.rc == 0 }},
			{"1b: no .flow/project.yaml prints nothing", func(r pwResult) bool { return r.out == "" }},
		}},
		{"2", func(t *testing.T) pwResult {
			return pwRun(t, "flow/kan-15-parallel-flow-task-lanes", pwProject(t, pwDeclared))
		}, []check{
			{"2: a declared section exits 0", func(r pwResult) bool { return r.rc == 0 }},
			{"2: database row substitutes <id_underscored>", func(r pwResult) bool {
				return strings.Contains(r.out, "DB_URL=jdbc:postgresql://localhost:5432/appdb_kan_15_fb13")
			}},
			{"2: bucket row substitutes <id>", func(r pwResult) bool { return strings.Contains(r.out, "MEDIA_BUCKET=appdb-media-kan-15-fb13") }},
			{"2: port row adds the offset (8080 + 2760)", func(r pwResult) bool { return strings.Contains(r.out, "API_PORT=10840") }},
			{"2: url row resolves <value:MEDIA_BUCKET>, declared after it", func(r pwResult) bool {
				return strings.Contains(r.out, "MEDIA_BASE_URL=http://localhost:9000/appdb-media-kan-15-fb13")
			}},
			{"2: url row resolves <value:API_PORT>, <id> and <id_underscored>", func(r pwResult) bool {
				return strings.Contains(r.out, "WEB_URL=http://localhost:10840/kan-15-fb13/kan_15_fb13")
			}},
			// The whole stdout, pinned byte for byte: declaration order, one
			// line per exported row.
			{"2: the workspace id, then one KEY=value line per declared row", func(r pwResult) bool {
				return r.out == "WORKSPACE_ID=kan-15-fb13\n"+
					"DB_URL=jdbc:postgresql://localhost:5432/appdb_kan_15_fb13\n"+
					"MEDIA_BASE_URL=http://localhost:9000/appdb-media-kan-15-fb13\n"+
					"MEDIA_BUCKET=appdb-media-kan-15-fb13\nAPI_PORT=10840\n"+
					"WEB_URL=http://localhost:10840/kan-15-fb13/kan_15_fb13\n"
			}},
			{"2: the cache index row is not among the exported KEY=value lines", func(r pwResult) bool { return !strings.Contains(r.out, "CACHE_INDEX") }},
			{"2: the cache index row is reported by name on stderr", func(r pwResult) bool {
				return strings.Contains(r.err, "prepare-workspace: `CACHE_INDEX` (cache index) is not derived from the workspace id, so it is not exported — claim a free index by probing the project's own cache before anything reads `CACHE_INDEX`.\n")
			}},
		}},
		{"3", func(t *testing.T) pwResult {
			return pwRun(t, "flow/kan-3-malformed", pwProject(t, pwPortSection("notanumber")))
		}, []check{
			{"3: a malformed resource is a non-zero exit", func(r pwResult) bool { return r.rc == 1 }},
			{"3: the guard's own violation is relayed", func(r pwResult) bool {
				i := strings.Index(r.out, "API_PORT")
				return i >= 0 && strings.Contains(r.out[i:], "is not an integer")
			}},
			{"3: no KEY=value line reached stdout", func(r pwResult) bool { return !strings.Contains(r.out, "=") }},
		}},
		{"4a", func(t *testing.T) pwResult {
			return pwRun(t, "flow/kan-4-leading-zero-port", pwProject(t, pwPortSection("0070")))
		}, []check{
			{"4a: a leading-zero port default exits 0", func(r pwResult) bool { return r.rc == 0 }},
			// Offset 1030 for this change name, worked by hand.
			{"4a: 0070 is not read as octal (70 + 1030)", func(r pwResult) bool { return strings.Contains(r.out, "API_PORT=1100\n") }},
		}},
		{"4b", func(t *testing.T) pwResult {
			return pwRun(t, "flow/kan-5-invalid-octal-port", pwProject(t, pwPortSection("0080")))
		}, []check{
			{"4b: an invalid-octal port default does not crash", func(r pwResult) bool { return r.rc == 0 }},
		}},
		// The refusals the harness never reached, one case each.
		{"usage", func(t *testing.T) pwResult { return pwRun(t, "") }, []check{
			{"no worktree argument is exit 2 with the usage line", func(r pwResult) bool {
				return r.rc == 2 && r.err == "Usage: flow-guard prepare-workspace [--create] <worktree>\n" && r.out == ""
			}},
		}},
		{"notdir", func(t *testing.T) pwResult {
			return pwRun(t, "", filepath.Join(t.TempDir(), "absent"))
		}, []check{
			{"a worktree that is not a directory is exit 2", func(r pwResult) bool {
				return r.rc == 2 && strings.HasSuffix(r.err, "/absent is not a directory\n") && strings.HasPrefix(r.err, "prepare-workspace: ")
			}},
		}},
		{"emptyarg", func(t *testing.T) pwResult { return pwRun(t, "", "") }, []check{
			{"an empty worktree argument is not a directory, exit 2", func(r pwResult) bool {
				return r.rc == 2 && r.err == "prepare-workspace:  is not a directory\n" && r.out == ""
			}},
		}},
		// The retired fix loops' branches name no change any more.
		{"self-review", func(t *testing.T) pwResult {
			return pwRun(t, "self-review-kan-1-x", pwProject(t, pwPortSection("8080")))
		}, []check{
			{"a self-review-<name> branch is refused", func(r pwResult) bool {
				return r.rc == 2 && r.out == "" && strings.Contains(r.err, "(got 'self-review-kan-1-x')")
			}},
		}},
		// A parallel executor's worktree, branch <name>-r<n>, is its own workspace:
		// the whole branch is the id's name, so -r1 and -r2 never share one.
		{"executor-r1", func(t *testing.T) pwResult {
			return pwLoopRun(t, "kan-1-x-r1")
		}, []check{
			{"<name>-r1 branch derives the id from the branch", func(r pwResult) bool {
				return r.rc == 0 && r.out != pwLoopRun(t, "kan-1-x-r2").out
			}},
		}},
		{"other", func(t *testing.T) pwResult {
			// A loop prefix anywhere but the branch's start is no loop branch.
			return pwRun(t, "feature/self-review-kan-12", pwProject(t, pwPortSection("8080")))
		}, []check{
			{"other branch still refused", func(r pwResult) bool {
				return r.rc == 2 && r.out == "" && strings.Contains(r.err, "(got 'feature/self-review-kan-12')")
			}},
		}},
		{"detached", func(t *testing.T) pwResult {
			return pwRun(t, "", pwProject(t, pwPortSection("8080")))
		}, []check{
			{"a detached worktree is exit 2 naming detached HEAD", func(r pwResult) bool {
				return r.rc == 2 && r.out == "" && strings.Contains(r.err, "is not on a flow/<name>, <name>-r<n> or <name>-t<id> branch (got 'detached HEAD') — cannot derive a workspace id without the change name; check out the change's branch in that worktree and re-run\n")
			}},
		}},
	}
	// One subtest per label, so parity is a `--- PASS` count; each fixture
	// runs once, in whichever of its labels gets there first.
	for _, c := range cases {
		var once sync.Once
		var r pwResult
		for _, ch := range c.checks {
			t.Run(ch.label, func(t *testing.T) {
				t.Parallel()
				once.Do(func() { r = c.run(t) })
				if !ch.ok(r) {
					t.Errorf("rc=%d\nstdout:\n%s\nstderr:\n%s", r.rc, r.out, r.err)
				}
			})
		}
	}
}

// TestPwChangeNameExecutorBranches: a session branch <name> names no workspace,
// and each <name>-r<n> executor branch names its own, whole.
func TestPwChangeNameExecutorBranches(t *testing.T) {
	t.Parallel()
	for branch, want := range map[string]bool{"kan-1-x": false, "kan-1-x-r1": true, "kan-1-x-r2": true, "kan-1-x-r": false, "kan-1-x-rx": false, "kan-1-x-t3": true, "kan-1-x-t": false, "kan-1-x-tx": false} {
		name, ok := ChangeName(branch)
		if ok != want || (ok && name != branch) {
			t.Errorf("pwChangeName(%q) = %q, %v; want %v", branch, name, ok, want)
		}
	}
}

// Each isolation rule refuses on its own, naming the resource's or the
// command's line, and exports nothing.
func TestPrepareWorkspaceIsolationRules(t *testing.T) {
	t.Parallel()
	const head = "workspace_isolation:\n  resources:\n"
	cases := []struct {
		name, cfg string
		want      []string // the start of each violation after the path, in order
	}{
		{"unknown kind, its escape bytes sanitized", head + `    - {kind: "\e[31mqueue", variable: A, default: a, workspace: b}`, []string{"3: resource `A`: kind `\\x1b[31mqueue` is not"}},
		{"line break in a quoted kind", head + `    - {kind: "x\nFORGED", variable: A, default: 1, workspace: b}`, []string{"3: resource `A`: kind `x FORGED` is not"}},
		{"line break in a quoted variable and default", head + `    - {kind: port, variable: "A\nB", default: "1\nFORGED", workspace: +<offset>}`, []string{"3: resource `A B`: variable must match", "3: resource `A B`: default `1 FORGED` is not"}},
		{"second of a single kind", head + "    - {kind: database, variable: A, default: a, workspace: b}\n    - {kind: database, variable: B, default: a, workspace: b}", []string{"4: resource `B`: a second `database`"}},
		{"second bucket", head + "    - {kind: bucket, variable: A, default: a, workspace: b}\n    - {kind: bucket, variable: B, default: a, workspace: b}", []string{"4: resource `B`: a second `bucket`"}},
		{"second cache index", head + "    - {kind: cache index, variable: A, default: 1, workspace: probed}\n    - {kind: cache index, variable: B, default: 1, workspace: probed}", []string{"4: resource `B`: a second `cache index`"}},
		{"illegal variable", head + "    - {kind: url, variable: A-B, default: a, workspace: b}", []string{"3: resource `A-B`: variable must match"}},
		{"duplicate variable", head + "    - {kind: url, variable: A, default: a, workspace: b}\n    - {kind: port, variable: A, default: 1, workspace: +<offset>}", []string{"4: resource `A`: variable already declared at line 3"}},
		{"signed cache index default", head + "    - {kind: cache index, variable: A, default: -1, workspace: probed}", []string{"3: resource `A`: default `-1` is not an integer"}},
		{"port workspace", head + "    - {kind: port, variable: A, default: 1, workspace: 9090}", []string{"3: resource `A`: workspace is `9090`"}},
		{"cache index workspace", head + "    - {kind: cache index, variable: A, default: 1, workspace: 2}", []string{"3: resource `A`: workspace is `2`"}},
		{"empty workspace", head + "    - {kind: bucket, variable: A, default: a}", []string{"3: resource `A`: workspace is empty"}},
		{"line break in a workspace", head + `    - {kind: bucket, variable: A, default: a, workspace: "b\nEVIL"}`, []string{"3: resource `A`: workspace `b"}},
		{"unknown token", head + "    - {kind: url, variable: A, default: a, workspace: b<name>}", []string{"3: resource `A`: unknown token `<name>`"}},
		{"whitespace in a token", head + `    - {kind: url, variable: A, default: a, workspace: "b<value: B>"}`, []string{"3: resource `A`: `<value: B>` has whitespace"}},
		{"reference outside a url", head + "    - {kind: port, variable: P, default: 1, workspace: +<offset>}\n    - {kind: bucket, variable: A, default: a, workspace: \"b<value:P>\"}", []string{"4: resource `A`: `<value:P>` is allowed only"}},
		{"reference to nothing", head + `    - {kind: url, variable: A, default: a, workspace: "b<value:B>"}`, []string{"3: resource `A`: `<value:B>` must name"}},
		{"reference to a url", head + `    - {kind: url, variable: A, default: a, workspace: "b<value:A>"}`, []string{"3: resource `A`: `<value:A>` must name"}},
		{"reference to a cache index", head + "    - {kind: cache index, variable: C, default: 1, workspace: probed}\n    - {kind: url, variable: A, default: a, workspace: \"b<value:C>\"}", []string{"4: resource `A`: `<value:C>` must name"}},
		{"token in a command", "workspace_isolation:\n  remove: |\n    drop <offset>", []string{"2: command `remove`: unknown token `<offset>`"}},
		{"token in orphans", "workspace_isolation:\n  orphans: |\n    list <offset>", []string{"2: command `orphans`: unknown token `<offset>`"}},
		{"empty command", "workspace_isolation:\n  remove: |\n", []string{"2: command `remove` is empty"}},
		{"nothing declared", "workspace_isolation:\n  notes: x", []string{"2: `workspace_isolation` declares neither"}},
		{"every violation in one run", head + "    - {kind: port, variable: A, default: x, workspace: y}\n  create: |\n    a <b>", []string{"3: resource `A`: default", "3: resource `A`: workspace", "4: command `create`: unknown token"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := pwProject(t, c.cfg)
			r := pwRun(t, "flow/kan-1-x", dir)
			lines := strings.Split(strings.TrimSuffix(r.out, "\n"), "\n")
			if r.rc != 1 || !strings.Contains(r.out, "\nISOLATION-INVALID: ") || strings.Contains(r.out, "WORKSPACE_ID=") {
				t.Fatalf("rc=%d stdout=%q stderr=%q", r.rc, r.out, r.err)
			}
			found := 0
			for _, l := range lines {
				if l, ok := strings.CutPrefix(l, dir+"/.flow/project.yaml:"); ok {
					if found >= len(c.want) || !strings.HasPrefix(l, c.want[found]) {
						t.Errorf("violation %d is %q, want %q", found, l, c.want)
					}
					found++
				} else if !strings.HasPrefix(l, "ISOLATION-INVALID: ") {
					t.Errorf("a line that is neither a violation nor the verdict: %q", l)
				}
			}
			if found != len(c.want) {
				t.Errorf("%d violations, want %d:\n%s", found, len(c.want), r.out)
			}
		})
	}
}

// Settings that cannot be read never pass for a project without isolation.
func TestIsolationSettingsRefused(t *testing.T) {
	t.Parallel()
	for file, want := range map[string]string{
		"project.md":   "merge the base branch",
		"project.yaml": "line 1: unknown key",
	} {
		dir := pwProject(t, "")
		guardtest.WriteFile(t, filepath.Join(dir, ".flow", file), "bogus: x\n")
		if r := pwRun(t, "flow/kan-1-x", dir); r.rc != 2 || r.out != "" || !strings.Contains(r.err, want) {
			t.Errorf("%s: prepare-workspace rc=%d stdout=%q stderr=%q, want 2 with %q", file, r.rc, r.out, r.err, want)
		}
		if why := WorkspaceRefusal(newFx(t.TempDir(), nil, nil).env, dir); !strings.Contains(why, want) {
			t.Errorf("%s: WorkspaceRefusal = %q, want %q", file, why, want)
		}
	}
}
