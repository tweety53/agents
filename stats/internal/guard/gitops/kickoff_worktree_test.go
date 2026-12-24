package gitops

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

const kwName = "kan-1-demo"

const kwSetup = "worktree_setup:\n  commands: |\n    touch setup-ran\n\n    echo second >> setup-ran\n"

// kw is one kickoff case: the paths and the fake git and flow binaries on PATH.
type kw struct {
	project, wt, bin, git, flow string
}

func newKw(t *testing.T, withFlow bool) kw {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	k := kw{project: tmp + "/project", bin: tmp + "/bin"}
	k.wt = k.project + "-worktrees/" + kwName
	k.git, k.flow = k.bin+"/git", k.bin+"/flow"
	guardtest.Mkdir(t, k.project)
	guardtest.Mkdir(t, k.wt)
	// Present-and-executable only: LookPath resolves them, FakeExec answers.
	for _, p := range []string{k.git, k.flow} {
		if p == k.flow && !withFlow {
			continue
		}
		guardtest.WriteFile(t, p, "")
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return k
}

// g and f are the keys of a git and a flow call.
func (k kw) g(args ...string) string { return k.git + " " + strings.Join(args, " ") }
func (k kw) f(args ...string) string { return k.flow + " " + strings.Join(args, " ") }

// answers is a fresh-branch run that succeeds: no remote branch of the
// change, origin/HEAD is origin/main, flow and push answer.
func (k kw) answers(base string) map[string]core.Result {
	branch := "flow/" + kwName
	start := "origin/" + base
	if base == "" {
		start = "origin/main"
	}
	m := map[string]core.Result{
		k.g("-C", k.project, "fetch", "origin"):                                          ok(""),
		k.g("-C", k.project, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"):      ok("origin/main\n"),
		k.g("-C", k.project, "rev-parse", "-q", "--verify", "origin/"+branch):            code(1),
		k.g("-C", k.project, "worktree", "add", "--no-track", k.wt, "-b", branch, start): ok(""),
		k.g("-C", k.wt, "rev-parse", "HEAD"):                                             ok("mb123\n"),
		k.f("state", "add-worktree", "-C", k.project, kwName, k.wt, "mb123"):             ok(""),
		k.g("-C", k.wt, "check-ignore", "-q", "--no-index", ".flow/changes/"):            ok(""),
		k.g("-C", k.wt, "push", "-u", "origin", branch):                                  ok(""),
	}
	if base != "" {
		m[k.g("-C", k.project, "rev-parse", "-q", "--verify", "refs/remotes/origin/"+base)] = ok("sha\n")
		m[k.g("-C", k.wt, "config", "branch."+branch+".flowBase", base)] = ok("")
	}
	return m
}

func (k kw) env(f *fx) core.Env {
	env := f.env
	env.Getenv = func(name string) string {
		if name == "PATH" {
			return k.bin
		}
		return ""
	}
	return env
}

func TestKickoffWorktree(t *testing.T) {
	branch := "flow/" + kwName
	okOut := func(k kw) string { return "worktree: " + k.wt + "\nmerge-base: mb123\n" }

	for _, tc := range []struct {
		name    string
		args    func(k kw) []string // {project, name} when nil
		noFlow  bool
		noGit   bool
		over    func(k kw) map[string]core.Result
		setup   string // the worktree's .flow/project.yaml, "" for none
		wantRc  int
		wantOut func(k kw) string // okOut when nil and wantRc 0
		wantErr string
		reason  string
		called  func(k kw) []string // keys that must have run
		never   func(k kw) []string // keys that must not have run
	}{
		{name: "fresh branch: add from origin/HEAD's branch, push", wantOut: okOut,
			called: func(k kw) []string {
				return []string{k.g("-C", k.project, "worktree", "add", "--no-track", k.wt, "-b", branch, "origin/main"), k.g("-C", k.wt, "push", "-u", "origin", branch)}
			}},
		{name: "existing remote branch: tracks it", wantOut: okOut,
			over: func(k kw) map[string]core.Result {
				return map[string]core.Result{
					k.g("-C", k.project, "rev-parse", "-q", "--verify", "origin/"+branch): ok("tip\n"),
					k.g("-C", k.project, "worktree", "add", k.wt, branch):                 ok(""),
				}
			},
			called: func(k kw) []string { return []string{k.g("-C", k.project, "worktree", "add", k.wt, branch)} },
			never: func(k kw) []string {
				return []string{k.g("-C", k.project, "worktree", "add", "--no-track", k.wt, "-b", branch, "origin/main")}
			}},
		{name: "setup runs HEAD's lines in order, from the worktree", setup: "worktree_setup:\n  commands: |\n    touch uncommitted\n", wantOut: okOut,
			wantErr: "kickoff-worktree: WARNING: ",
			over: func(k kw) map[string]core.Result {
				return merge(headSettings(k.wt, kwSetup), map[string]core.Result{"bash -c touch setup-ran": ok(""), "bash -c echo second >> setup-ran": ok("")})
			},
			called: func(k kw) []string { return []string{"bash -c touch setup-ran", "bash -c echo second >> setup-ran"} },
			never:  func(k kw) []string { return []string{"bash -c touch uncommitted", "bash -c "} }},
		{name: "no settings file: setup is skipped", wantOut: okOut, wantErr: "no worktree_setup declared — skipped"},
		{name: "no worktree_setup declared is skipped", setup: "glossary: g.md\n", wantOut: okOut, wantErr: "no worktree_setup declared — skipped"},
		{name: "a failing setup command stops with exit 1", setup: "worktree_setup:\n  commands: |\n    touch first\n    sh -c 'exit 3'\n    touch never\n",
			over: func(k kw) map[string]core.Result {
				return map[string]core.Result{"bash -c touch first": ok(""), "bash -c sh -c 'exit 3'": {Stdout: []byte("boom\n"), Code: 3}}
			},
			wantRc: 1, wantErr: "worktree setup command failed (exit 3): sh -c 'exit 3'", reason: "worktree-setup-command-failed",
			never: func(k kw) []string {
				return []string{"bash -c touch never", k.g("-C", k.wt, "push", "-u", "origin", branch)}
			}},
		{name: "named base: add from origin/<base>, base recorded", wantOut: okOut,
			args: func(k kw) []string { return []string{k.project, kwName, "feature/offline-mode"} },
			over: func(k kw) map[string]core.Result {
				return merge(k.answers("feature/offline-mode"), nil)
			},
			called: func(k kw) []string {
				return []string{k.g("-C", k.project, "worktree", "add", "--no-track", k.wt, "-b", branch, "origin/feature/offline-mode"),
					k.g("-C", k.wt, "config", "branch."+branch+".flowBase", "feature/offline-mode")}
			}},
		{name: "named base missing on origin: exit 2, nothing created", wantRc: 2, reason: "base-missing-on-origin",
			args: func(k kw) []string { return []string{k.project, kwName, "feature/nope"} },
			over: func(k kw) map[string]core.Result {
				return map[string]core.Result{
					k.g("-C", k.project, "rev-parse", "-q", "--verify", "refs/remotes/origin/feature/nope"): code(1),
					k.g("-C", k.project, "remote"): ok("origin\n"),
				}
			},
			wantErr: "origin/feature/nope does not exist", never: func(k kw) []string {
				return []string{k.g("-C", k.project, "push", "origin", "refs/remotes/origin/main:refs/heads/feature/nope")}
			}},
		{name: "--create-base: missing base pushed from the default branch and recorded", wantOut: okOut, wantErr: "origin/feature/nope did not exist",
			args: func(k kw) []string { return []string{"--create-base", k.project, kwName, "feature/nope"} },
			over: func(k kw) map[string]core.Result {
				m := k.answers("feature/nope")
				m[k.g("-C", k.project, "rev-parse", "-q", "--verify", "refs/remotes/origin/feature/nope")] = code(1)
				m[k.g("-C", k.project, "remote")] = ok("origin\n")
				m[k.g("-C", k.project, "push", "origin", "refs/remotes/origin/main:refs/heads/feature/nope")] = ok("")
				m[k.g("-C", k.project, "fetch", "origin", "feature/nope")] = ok("")
				return m
			},
			called: func(k kw) []string {
				return []string{k.g("-C", k.project, "push", "origin", "refs/remotes/origin/main:refs/heads/feature/nope"), k.g("-C", k.wt, "config", "branch."+branch+".flowBase", "feature/nope")}
			}},
		{name: "--create-base push failing is exit 1", wantRc: 1, reason: "base-push-failed", wantErr: "denied",
			args: func(k kw) []string { return []string{"--create-base", k.project, kwName, "feature/nope"} },
			over: func(k kw) map[string]core.Result {
				return map[string]core.Result{
					k.g("-C", k.project, "rev-parse", "-q", "--verify", "refs/remotes/origin/feature/nope"): code(1),
					k.g("-C", k.project, "remote"): ok("origin\n"),
					k.g("-C", k.project, "push", "origin", "refs/remotes/origin/main:refs/heads/feature/nope"): failMsg(1, "denied\n"),
				}
			}},
		{name: "--create-base with an unresolvable default branch is exit 2", wantRc: 2, reason: "default-branch-unresolved", wantErr: "refs/remotes/origin/HEAD is unset",
			args: func(k kw) []string { return []string{"--create-base", k.project, kwName, "feature/nope"} },
			over: func(k kw) map[string]core.Result {
				return map[string]core.Result{
					k.g("-C", k.project, "rev-parse", "-q", "--verify", "refs/remotes/origin/feature/nope"): code(1),
					k.g("-C", k.project, "remote"):                                              ok("origin\n"),
					k.g("-C", k.project, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"): code(128),
				}
			}},
		{name: "a fresh branch with an unresolvable default branch is exit 2", wantRc: 2, reason: "default-branch-unresolved", wantErr: "cannot resolve the default branch",
			over: func(k kw) map[string]core.Result {
				return map[string]core.Result{k.g("-C", k.project, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"): code(128)}
			}},
		{name: "base carrying a remote prefix: exit 2 naming the bare branch", wantRc: 2, reason: "base-has-remote-prefix", wantErr: "pass the bare branch name feature/templates",
			args: func(k kw) []string { return []string{"--create-base", k.project, kwName, "origin/feature/templates"} },
			over: func(k kw) map[string]core.Result {
				return map[string]core.Result{
					k.g("-C", k.project, "rev-parse", "-q", "--verify", "refs/remotes/origin/origin/feature/templates"): code(1),
					k.g("-C", k.project, "remote"): ok("origin\nupstream\n"),
				}
			}},
		{name: "remote list failing is exit 1", wantRc: 1, reason: "remote-list-failed", wantErr: "no remotes",
			args: func(k kw) []string { return []string{k.project, kwName, "feature/x"} },
			over: func(k kw) map[string]core.Result {
				return map[string]core.Result{
					k.g("-C", k.project, "rev-parse", "-q", "--verify", "refs/remotes/origin/feature/x"): code(1),
					k.g("-C", k.project, "remote"): failMsg(1, "no remotes\n"),
				}
			}},
		{name: "base whose first segment names a remote but exists on origin: accepted", wantOut: okOut,
			args: func(k kw) []string { return []string{k.project, kwName, "feature/templates"} },
			over: func(k kw) map[string]core.Result { return k.answers("feature/templates") }},
		{name: "pushed branch not on the named base: exit 1, nothing added", wantRc: 1, reason: "branch-not-cut-from-base",
			wantErr: "does not descend from origin/feature/x",
			args:    func(k kw) []string { return []string{k.project, kwName, "feature/x"} },
			over: func(k kw) map[string]core.Result {
				m := k.answers("feature/x")
				m[k.g("-C", k.project, "rev-parse", "-q", "--verify", "origin/"+branch)] = ok("tip\n")
				m[k.g("-C", k.project, "merge-base", "--is-ancestor", "origin/feature/x", "origin/"+branch)] = code(1)
				return m
			},
			never: func(k kw) []string { return []string{k.g("-C", k.project, "worktree", "add", k.wt, branch)} }},
		{name: "-C names the state project", wantOut: okOut,
			args: func(k kw) []string { return []string{"-C", k.project + "/state", k.project, kwName} },
			over: func(k kw) map[string]core.Result {
				return map[string]core.Result{
					k.f("state", "add-worktree", "-C", k.project, kwName, k.wt, "mb123"):           code(1),
					k.f("state", "add-worktree", "-C", k.project+"/state", kwName, k.wt, "mb123"):  ok(""),
					k.g("-C", k.project+"/state", "config", "--get", "branch."+branch+".flowBase"): code(1),
				}
			}},
		{name: "invalid base name: exit 2", wantRc: 2, reason: "base-branch-name-is-invalid", wantErr: "the base branch name is invalid",
			args: func(k kw) []string { return []string{k.project, kwName, "-x"} }},
		{name: "flow absent from PATH: exit 2 before any add", noFlow: true, wantRc: 2, reason: "no-flow-binary-on-path",
			wantErr: "kickoff-worktree: no flow binary on PATH", never: func(k kw) []string { return []string{k.g("-C", k.project, "fetch", "origin")} }},
		{name: "git absent from PATH: exit 2", noGit: true, wantRc: 2, reason: "git-unresolved", wantErr: "no git binary found on PATH"},
		{name: "fetch failing is exit 1", wantRc: 1, reason: "fetch-failed", wantErr: "could not read from remote",
			over: func(k kw) map[string]core.Result {
				return map[string]core.Result{k.g("-C", k.project, "fetch", "origin"): failMsg(128, "could not read from remote\n")}
			}},
		{name: "worktree add failing is exit 1", wantRc: 1, reason: "worktree-add-failed", wantErr: "already exists",
			over: func(k kw) map[string]core.Result {
				return map[string]core.Result{k.g("-C", k.project, "worktree", "add", "--no-track", k.wt, "-b", branch, "origin/main"): failMsg(128, "already exists\n")}
			}},
		{name: "an unreadable new HEAD is exit 1", wantRc: 1, reason: "head-unresolved",
			over: func(k kw) map[string]core.Result {
				return map[string]core.Result{k.g("-C", k.wt, "rev-parse", "HEAD"): code(128)}
			}},
		{name: "no STARTED record: worktree and branch rolled back", wantRc: 1, reason: "state-add-worktree-failed", wantErr: "write STARTED before adding a worktree",
			over: func(k kw) map[string]core.Result {
				return map[string]core.Result{
					k.f("state", "add-worktree", "-C", k.project, kwName, k.wt, "mb123"): failMsg(1, "write STARTED before adding a worktree\n"),
					k.g("-C", k.project, "worktree", "remove", "--force", k.wt):          ok(""),
					k.g("-C", k.project, "branch", "-D", branch):                         ok(""),
				}
			},
			called: func(k kw) []string {
				return []string{k.g("-C", k.project, "worktree", "remove", "--force", k.wt), k.g("-C", k.project, "branch", "-D", branch)}
			},
			never: func(k kw) []string { return []string{k.g("-C", k.wt, "push", "-u", "origin", branch)} }},
		{name: "a failed record on a resumed branch keeps the branch", wantRc: 1, reason: "state-add-worktree-failed",
			over: func(k kw) map[string]core.Result {
				return map[string]core.Result{
					k.g("-C", k.project, "rev-parse", "-q", "--verify", "origin/"+branch): ok("tip\n"),
					k.g("-C", k.project, "worktree", "add", k.wt, branch):                 ok(""),
					k.f("state", "add-worktree", "-C", k.project, kwName, k.wt, "mb123"):  code(1),
				}
			},
			called: func(k kw) []string { return []string{k.g("-C", k.project, "worktree", "remove", "--force", k.wt)} },
			never:  func(k kw) []string { return []string{k.g("-C", k.project, "branch", "-D", branch)} }},
		{name: "a failed flowBase write rolls back", wantRc: 1, reason: "config-write-failed",
			args: func(k kw) []string { return []string{k.project, kwName, "feature/x"} },
			over: func(k kw) map[string]core.Result {
				m := k.answers("feature/x")
				m[k.g("-C", k.wt, "config", "branch."+branch+".flowBase", "feature/x")] = code(1)
				return m
			},
			called: func(k kw) []string { return []string{k.g("-C", k.project, "worktree", "remove", "--force", k.wt)} }},
		{name: "ignore-scratch failing stops the run", wantRc: 1, reason: "staged-index-not-empty,ignore-scratch-failed",
			over: func(k kw) map[string]core.Result {
				return map[string]core.Result{
					k.g("-C", k.wt, "check-ignore", "-q", "--no-index", ".flow/changes/"): code(1),
					k.g("-C", k.wt, "diff", "--cached", "--quiet"):                        code(1),
				}
			},
			never: func(k kw) []string { return []string{k.g("-C", k.wt, "push", "-u", "origin", branch)} }},
		{name: "push failing is exit 1", wantRc: 1, reason: "push-failed", wantErr: "rejected",
			over: func(k kw) map[string]core.Result {
				return map[string]core.Result{k.g("-C", k.wt, "push", "-u", "origin", branch): failMsg(1, "rejected\n")}
			}},
		{name: "usage: exit 2", wantRc: 2, reason: "usage", wantErr: "usage: flow-guard kickoff-worktree [-C <dir>] [--create-base] <project> <name> [<base>]\n",
			args: func(k kw) []string { return []string{k.project} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := newKw(t, !tc.noFlow)
			if tc.noGit {
				if err := os.Remove(k.git); err != nil {
					t.Fatal(err)
				}
			}
			if tc.setup != "" {
				guardtest.WriteFile(t, k.wt+"/.flow/project.yaml", tc.setup)
			}
			answers := k.answers("")
			if tc.over != nil {
				answers = merge(answers, tc.over(k))
			}
			f := newFx(k.project, answers, nil)
			args := []string{k.project, kwName}
			if tc.args != nil {
				args = tc.args(k)
			}
			var o, e strings.Builder
			rc := kickoffWorktree(args, k.env(f), &o, &e)
			wantOut := ""
			if tc.wantOut != nil {
				wantOut = tc.wantOut(k)
			}
			if rc != tc.wantRc || o.String() != wantOut || !strings.Contains(e.String(), tc.wantErr) {
				t.Fatalf("rc=%d stdout=%q stderr=%q; want rc %d stdout %q stderr containing %q", rc, o.String(), e.String(), tc.wantRc, wantOut, tc.wantErr)
			}
			if tc.called != nil {
				for _, key := range tc.called(k) {
					if !f.called(key) {
						t.Errorf("did not run %q", key)
					}
				}
			}
			if tc.never != nil {
				for _, key := range tc.never(k) {
					if f.called(key) {
						t.Errorf("ran %q", key)
					}
				}
			}
			for _, c := range f.fe.Calls {
				if c.Name == "bash" && c.Dir != k.wt {
					t.Errorf("setup %q ran in %q, want the worktree %q", c.Args, c.Dir, k.wt)
				}
			}
			f.wantReason(t, tc.reason)
		})
	}
}

// TestKickoffWorktreeBrokenSettings: settings that cannot be read stop the
// kickoff before any setup command and before the push.
func TestKickoffWorktreeBrokenSettings(t *testing.T) {
	for _, tc := range brokenSettings {
		t.Run(tc.name, func(t *testing.T) {
			k := newKw(t, true)
			guardtest.WriteFile(t, k.wt+"/.flow/"+tc.file, tc.body)
			f := newFx(k.project, k.answers(""), nil)
			var o, e strings.Builder
			if rc := kickoffWorktree([]string{k.project, kwName}, k.env(f), &o, &e); rc != 2 || o.String() != "" || !strings.Contains(e.String(), tc.want) {
				t.Fatalf("rc=%d stdout=%q stderr=%q; want 2 with %q", rc, o.String(), e.String(), tc.want)
			}
			if f.calledPrefix("bash ") || f.calledPrefix(k.g("-C", k.wt, "push")) {
				t.Error("went on past the refusal")
			}
			f.wantReason(t, "project-settings-refused")
		})
	}
}

// TestKickoffWorktreeProjectPaths: the worktree sits beside the project's
// physical path, so a project reached through a symlink gets it there.
func TestKickoffWorktreeProjectPaths(t *testing.T) {
	k := newKw(t, true)
	link := filepath.Dir(k.project) + "/link/via"
	guardtest.Mkdir(t, filepath.Dir(link))
	if err := os.Symlink(k.project, link); err != nil {
		t.Fatal(err)
	}
	// The record and git calls name the link; the worktree is the physical sibling.
	answers := map[string]core.Result{}
	for key, v := range k.answers("") {
		answers[strings.ReplaceAll(key, k.project+" ", link+" ")] = v
	}
	answers[k.g("-C", link, "worktree", "add", "--no-track", k.wt, "-b", "flow/"+kwName, "origin/main")] = ok("")
	answers[k.f("state", "add-worktree", "-C", link, kwName, k.wt, "mb123")] = ok("")
	f := newFx(link, answers, nil)
	var o, e strings.Builder
	if rc := kickoffWorktree([]string{link, kwName}, k.env(f), &o, &e); rc != 0 || !strings.HasPrefix(o.String(), "worktree: "+k.wt+"\n") {
		t.Fatalf("rc=%d stdout=%q stderr=%q", rc, o.String(), e.String())
	}
	if rc := kickoffWorktree([]string{k.project + "/missing", kwName}, k.env(f), &o, &e); rc != 2 || !strings.Contains(e.String(), "cannot resolve") {
		t.Fatalf("an unresolvable path: rc=%d stderr=%q", rc, e.String())
	}
	f.wantReason(t, "cannot-resolve")
}

// TestKickoffWorktreePeerBase: a repository joining a change (-C names the
// change's project) with no <base> is cut from the change's recorded base,
// never its own default branch.
func TestKickoffWorktreePeerBase(t *testing.T) {
	branch := "flow/" + kwName
	for _, tc := range []struct {
		name     string
		noC      bool     // the first worktree: no -C
		extra    []string // arguments after <project> <name>
		peerHas  bool     // origin/feature/x exists in the peer
		rec      core.Result
		resume   string // "ok" or "bad": origin/flow/<name> exists, descending from the base or not
		wantRc   int
		reason   string
		wantErr  string
		start    string // the ref the peer's branch is cut from
		noLookup bool
	}{
		{name: "recorded base wins over the peer's default branch", peerHas: true, rec: ok("feature/x\n"), start: "origin/feature/x"},
		{name: "explicit base wins and skips the lookup", extra: []string{"feature/y"}, peerHas: true, rec: ok("feature/x\n"), start: "origin/feature/y", noLookup: true},
		{name: "first worktree skips the lookup", noC: true, peerHas: true, rec: ok("feature/x\n"), start: "origin/main", noLookup: true},
		{name: "recorded base missing on the peer's origin is exit 2", rec: ok("feature/x\n"), wantRc: 2, reason: "base-missing-on-origin", wantErr: "recorded flowBase; an explicit <base> overrides it"},
		{name: "unset base: the default branch", peerHas: true, rec: code(1), start: "origin/main"},
		{name: "unreadable lookup is exit 2", peerHas: true, rec: code(128), wantRc: 2, reason: "recorded-base-unreadable"},
		{name: "resume cut from the recorded base passes", peerHas: true, rec: ok("feature/x\n"), resume: "ok"},
		{name: "resume from another base is exit 1", peerHas: true, rec: ok("feature/x\n"), resume: "bad", wantRc: 1, reason: "branch-not-cut-from-base"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := newKw(t, true)
			main := filepath.Dir(k.project) + "/main"
			guardtest.Mkdir(t, main)
			answers := k.answers("")
			recKey := k.g("-C", main, "config", "--get", "branch."+branch+".flowBase")
			answers[recKey] = tc.rec
			if !tc.noC {
				delete(answers, k.f("state", "add-worktree", "-C", k.project, kwName, k.wt, "mb123"))
				answers[k.f("state", "add-worktree", "-C", main, kwName, k.wt, "mb123")] = ok("")
			}
			answers[k.g("-C", k.project, "remote")] = ok("origin\n")
			for _, b := range []string{"feature/x", "feature/y"} {
				if tc.peerHas {
					answers[k.g("-C", k.project, "rev-parse", "-q", "--verify", "refs/remotes/origin/"+b)] = ok("sha\n")
				} else {
					answers[k.g("-C", k.project, "rev-parse", "-q", "--verify", "refs/remotes/origin/"+b)] = code(1)
				}
				answers[k.g("-C", k.project, "worktree", "add", "--no-track", k.wt, "-b", branch, "origin/"+b)] = ok("")
				answers[k.g("-C", k.wt, "config", "branch."+branch+".flowBase", b)] = ok("")
			}
			if tc.resume != "" {
				answers[k.g("-C", k.project, "rev-parse", "-q", "--verify", "origin/"+branch)] = ok("tip\n")
				answers[k.g("-C", k.project, "worktree", "add", k.wt, branch)] = ok("")
				answers[k.g("-C", k.project, "merge-base", "--is-ancestor", "origin/feature/x", "origin/"+branch)] = code(map[string]int{"ok": 0, "bad": 1}[tc.resume])
			}
			f := newFx(k.project, answers, nil)
			args := append([]string{k.project, kwName}, tc.extra...)
			if !tc.noC {
				args = append([]string{"-C", main}, args...)
			}
			var o, e strings.Builder
			rc := kickoffWorktree(args, k.env(f), &o, &e)
			if rc != tc.wantRc || !strings.Contains(e.String(), tc.wantErr) {
				t.Fatalf("rc=%d stderr=%q; want %d containing %q", rc, e.String(), tc.wantRc, tc.wantErr)
			}
			if tc.start != "" {
				if add := k.g("-C", k.project, "worktree", "add", "--no-track", k.wt, "-b", branch, tc.start); !f.called(add) {
					t.Errorf("did not run %q", add)
				}
			}
			if tc.noLookup && f.called(recKey) {
				t.Error("ran the recorded-base lookup")
			}
			if tc.wantRc != 0 && f.called(k.g("-C", k.project, "worktree", "add", "--no-track", k.wt, "-b", branch, "origin/main")) {
				t.Error("cut the peer from its default branch")
			}
			f.wantReason(t, tc.reason)
		})
	}
}
