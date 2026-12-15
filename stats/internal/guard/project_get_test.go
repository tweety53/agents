package guard

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

type pgRes struct {
	rc       int
	out, err string
}

// pgRun runs project-get with git answered by fake (nil: every git call
// exits 127, as outside a repository).
func pgRun(fake *guardtest.FakeExec, args ...string) pgRes {
	if fake == nil {
		fake = &guardtest.FakeExec{}
	}
	var out, errb bytes.Buffer
	rc := Registry["project-get"](args, core.Env{Getenv: os.Getenv, Exec: fake.Run}, &out, &errb)
	return pgRes{rc, out.String(), errb.String()}
}

const pgCfg = "# project\n\n## lint\n\n```bash\nmake lint\n```\n\n## default landing route\n\n`open PR`\n\n## empty\n\n## last\nline one\n### sub\nline two\n"

func pgRoot(t *testing.T, body string) string {
	t.Helper()
	root := t.TempDir()
	guardtest.WriteFile(t, root+"/.flow/project.md", body)
	return root
}

func TestProjectGetReadsAKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, cfg, key string
		rc             int
		out, err       string
	}{
		{"present", pgCfg, "lint", 0, "```bash\nmake lint\n```\n", ""},
		{"present with subheading", pgCfg, "last", 0, "line one\n### sub\nline two\n", ""},
		{"present empty body", pgCfg, "empty", 0, "", ""},
		{"key with spaces", pgCfg, "default landing route", 0, "`open PR`\n", ""},
		{"absent key", pgCfg, "nope", 1, "", "project-get: <root>/.flow/project.md declares no '## nope' section\n"},
		{"duplicate heading", pgCfg + "## lint\nagain\n", "lint", 2, "",
			"project-get: <root>/.flow/project.md declares 2 '## lint' sections — a second declaration is ambiguous, so neither was read\n"},
		{"BOM on the first heading", "\xef\xbb\xbf## lint\nmake lint\n", "lint", 0, "make lint\n", ""},
		{"CRLF headings do not match", "## lint\r\nmake lint\r\n", "lint", 1, "", "project-get: <root>/.flow/project.md declares no '## lint' section\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := pgRoot(t, tc.cfg)
			got := pgRun(nil, root, tc.key)
			got.err = strings.ReplaceAll(got.err, root, "<root>")
			if want := (pgRes{tc.rc, tc.out, tc.err}); got != want {
				t.Errorf("got:  %+v\nwant: %+v", got, want)
			}
		})
	}
}

func TestProjectGetRefusals(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, tc := range []struct {
		name string
		args []string
		rc   int
	}{
		{"no file", []string{dir, "lint"}, 1},
		{"root not a directory", []string{dir + "/missing", "lint"}, 2},
		{"usage: one argument", []string{dir}, 2},
		{"usage: three arguments", []string{dir, "a", "b"}, 2},
		{"usage: --enum with no literal", []string{dir, "a", "--enum"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := pgRun(nil, tc.args...); got.rc != tc.rc {
				t.Errorf("exit %d, want %d: %+v", got.rc, tc.rc, got)
			}
		})
	}
}

// pgGitAnswers is git as the project root sees it: prefix is what
// `rev-parse --show-prefix` prints, head the committed file ("" when HEAD
// lacks it).
func pgGitAnswers(root, prefix, head string) *guardtest.FakeExec {
	obj := "HEAD:" + prefix + ".flow/project.md"
	a := map[string]core.Result{"git -C " + root + " rev-parse --show-prefix": {Stdout: []byte(prefix + "\n")}}
	if head == "" {
		a["git -C "+root+" cat-file -e "+obj] = core.Result{Code: 128}
	} else {
		a["git -C "+root+" cat-file -e "+obj] = core.Result{}
		a["git -C "+root+" show "+obj] = core.Result{Stdout: []byte(head)}
	}
	return &guardtest.FakeExec{Answers: a}
}

func TestProjectGetReadsHEADOverTheWorkingTree(t *testing.T) {
	t.Parallel()
	const diverged = "project-get: WARNING: <root>/.flow/project.md diverges from HEAD on '## lint' — resolving from HEAD; commit or restore the working tree to silence this\n"
	for _, tc := range []struct {
		name, prefix, head, wt, key string
		rc                          int
		out, err                    string
	}{
		{"HEAD wins over a diverging working tree", "", pgCfg, "## lint\nedited\n", "lint", 0, "```bash\nmake lint\n```\n", diverged},
		{"a working tree diverging on another key is silent", "", pgCfg, pgCfg + "## other\nx\n", "lint", 0, "```bash\nmake lint\n```\n", ""},
		{"HEAD's duplicate heading refuses though the working tree is unambiguous", "", "## lint\n\nfirst\n\n## lint\n\nsecond\n", "## lint\n\nvalue-b\n", "lint", 2, "", ""},
		{"HEAD is read through the root's prefix", "proj/", pgCfg, pgCfg, "last", 0, "line one\n### sub\nline two\n", ""},
		{"HEAD lacks it, the working tree has it", "", "", pgCfg, "lint", 0, "```bash\nmake lint\n```\n", ""},
		{"HEAD carries it, the working tree deleted it", "", pgCfg, "", "lint", 0, "```bash\nmake lint\n```\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := pgRoot(t, tc.wt)
			if tc.wt == "" {
				if err := os.Remove(root + "/.flow/project.md"); err != nil {
					t.Fatal(err)
				}
			}
			got := pgRun(pgGitAnswers(root, tc.prefix, tc.head), root, tc.key)
			got.err = strings.ReplaceAll(got.err, root, "<root>")
			if tc.rc == 2 {
				if got.rc != 2 || got.out != "" {
					t.Errorf("got %+v, want exit 2 and no stdout", got)
				}
				return
			}
			if want := (pgRes{tc.rc, tc.out, tc.err}); got != want {
				t.Errorf("got:  %+v\nwant: %+v", got, want)
			}
		})
	}
}

func TestProjectGetRefusesWhenHEADCannotBeRead(t *testing.T) {
	t.Parallel()
	root := pgRoot(t, pgCfg)
	fake := pgGitAnswers(root, "", pgCfg)
	fake.Answers["git -C "+root+" show HEAD:.flow/project.md"] = core.Result{Code: 128, Stderr: []byte("fatal: bad object\n")}
	got := pgRun(fake, root, "lint")
	if got.rc != 2 || !strings.Contains(got.err, "cannot read HEAD:.flow/project.md") || !strings.Contains(got.err, "fatal: bad object") {
		t.Errorf("got %+v, want exit 2 naming the unreadable HEAD file", got)
	}
}

// A caller's GIT_DIR, GIT_WORK_TREE and GIT_INDEX_FILE (a hook, a rebase
// --exec) never hijack which repository's HEAD is read. Not parallel: t.Setenv.
func TestProjectGetIgnoresAmbientGitEnv(t *testing.T) {
	t.Setenv("GIT_DIR", "/hostile/.git")
	t.Setenv("GIT_WORK_TREE", "/hostile")
	t.Setenv("GIT_INDEX_FILE", "/hostile/.git/index")
	root := pgRoot(t, pgCfg)
	fake := pgGitAnswers(root, "", pgCfg)
	pgRun(fake, root, "lint")
	if len(fake.Calls) == 0 {
		t.Fatal("no git call recorded")
	}
	for _, c := range fake.Calls {
		for _, kv := range c.Env {
			if strings.HasPrefix(kv, "GIT_DIR=") || strings.HasPrefix(kv, "GIT_WORK_TREE=") || strings.HasPrefix(kv, "GIT_INDEX_FILE=") {
				t.Errorf("git %v ran with %s", c.Args, kv)
			}
		}
	}
}

func TestProjectGetEnum(t *testing.T) {
	t.Parallel()
	route := []string{"--enum", "pull request", "merge and push", "manual"}
	none := func(head string) string {
		return "project-get: '## default landing route' head '" + head + "' matches none of: 'pull request' 'merge and push' 'manual'\n"
	}
	for _, tc := range []struct {
		name, cfg string
		args      []string
		rc        int
		out, err  string
	}{
		{"a match prints the literal", "## default landing route\n\nmanual\ndocumentation below\n", route, 0, "manual\n", ""},
		{"a backticked head", "## default landing route\n`merge and push`\n", route, 0, "merge and push\n", ""},
		{"a padded head", "## default landing route\n   ` pull request `  \t\n", route, 0, "pull request\n", ""},
		{"prose after the literal on the head line", "## default landing route\nmerge and push — the standing choice\n\nprose below\n", route, 0, "merge and push\n", ""},
		{"punctuation after the literal ends the word", "## default landing route\nmanual, see kan-404\n", route, 0, "manual\n", ""},
		{"a word extending a literal matches nothing", "## default landing route\nmanually\n", route, 3, "", none("manually")},
		{"a suffix extending a literal matches nothing", "## default landing route\nmerge and pushed\n", route, 3, "", none("merge and pushed")},
		{"a literal that opens a longer one does not shadow it", "## default landing route\nmerge and push — prose\n", []string{"--enum", "merge", "merge and push", "manual"}, 0, "merge and push\n", ""},
		{"absent key", "## lint\nx\n", route, 1, "", "project-get: <root>/.flow/project.md declares no '## default landing route' section\n"},
		{"no match", "## default landing route\n`Pull Request`\n", route, 3, "", none("Pull Request")},
		{"empty body matches nothing", "## default landing route\n\n## next\n", route, 3, "", none("")},
		{"duplicate heading is still exit 2", "## default landing route\nmanual\n## default landing route\nmanual\n", route, 2, "",
			"project-get: <root>/.flow/project.md declares 2 '## default landing route' sections — a second declaration is ambiguous, so neither was read\n"},
		{"usage: a third argument that is not --enum", "## default landing route\nmanual\n", []string{"manual"}, 2, "",
			"usage: flow-guard project-get <project-root> <key>\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := pgRoot(t, tc.cfg)
			got := pgRun(nil, append([]string{root, "default landing route"}, tc.args...)...)
			got.err = strings.ReplaceAll(got.err, root, "<root>")
			if want := (pgRes{tc.rc, tc.out, tc.err}); got != want {
				t.Errorf("got:  %+v\nwant: %+v", got, want)
			}
		})
	}
}
