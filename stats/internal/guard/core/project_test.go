package core_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

func TestProjectStructuralRules(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, yaml string
		want       string // the sanitized error after the file's name; "" loads
	}{
		{"a command block", "lint:\n  commands: |\n    ! gofmt -l .\n", ""},
		{"a byte order mark", "\ufeffglossary: x\n", ""},
		{"a tab in a command block", "lint:\n  commands: |\n    a\tb\n", ""},
		{"comments alone", "# nothing yet\n", ""},
		{"an unquoted `!` command", "lint:\n  commands: ! gofmt -l .\n", "line 2: `commands`: a value starting with `!` is a YAML tag, which is not allowed"},
		{"a tagged string", "glossary: x\ncredentials: !!str x\n", "line 2: `credentials`: a value starting with `!` is a YAML tag, which is not allowed"},
		{"a plain command", "lint:\n  commands: make lint\n", "line 2: `commands` must be a `|` literal block"},
		{"a folded command", "graph_check:\n  select: >\n    a\n", "line 2: `select` must be a `|` literal block"},
		{"a second document", "glossary: x\n---\nglossary: y\n", "line 2: a second document is not allowed"},
		{"a duplicate key", "qa:\n  driver: a\n  driver: b\n", "line 3: duplicate key `driver`"},
		{"an unknown key", "qa:\n  drivers: a\n", "line 2: unknown key `drivers`"},
		{"an unknown key holding escape bytes", "\"\\e[2K\\nx\": a\n", "line 1: unknown key `\\x1b[2K x`"},
		{"a raw escape byte", "glossary: x\n# \x1b[2K\n", "line 2: control characters are not allowed"},
		{"invalid UTF-8", "glossary: \xff\n", "line 1: not valid UTF-8"},
		{"an anchor", "glossary: &a x\n", "line 1: `glossary`: an anchor is not allowed"},
		{"an alias, by its anchor", "glossary: x\nqa: {driver: &a x}\ncredentials: *a\n", "line 2: `driver`: an anchor is not allowed"},
		{"a merge key", "qa:\n  <<: {driver: x}\n", "line 2: unknown key `<<`"},
		{"a scalar for a section", "lint: make lint\n", "line 1: `lint` must be a mapping"},
		{"a scalar for a list", "panel_diff_exclude: a\n", "line 1: `panel_diff_exclude` must be a list"},
		{"an empty value", "qa:\n  driver:\n", "line 2: `driver` must be a string"},
		{"a boolean for a string", "glossary: true\n", "line 1: `glossary` must be a string"},
		{"a mapping for a list item", "panel_diff_exclude:\n  - a\n  - {b: c}\n", "line 3: an item of `panel_diff_exclude` must be a string"},
		{"a list at the top", "- a\n", "line 1: the file must be a mapping"},
		{"a syntax error", "glossary: x\nqa: a: b\n", "line 2: mapping values are not allowed in this context"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			guardtest.WriteFile(t, root+"/.flow/project.yaml", tc.yaml)
			_, err := core.LoadProject(core.Env{}, root)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, core.ErrProjectInvalid) {
				t.Fatalf("err = %v, want ErrProjectInvalid", err)
			}
			if got := core.Sanitize(err.Error()); got != core.Sanitize(root)+"/.flow/project.yaml: "+tc.want {
				t.Errorf("got  %s\nwant …%s", got, tc.want)
			}
		})
	}
}

func TestProjectValues(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	guardtest.WriteFile(t, root+"/.flow/project.yaml", `lint:
  commands: |
    # concurrent
    a | b
workspace_isolation:
  resources:
    - {kind: port, variable: P, default: 4173, workspace: 0070}
`)
	p, err := core.LoadProject(core.Env{}, root)
	if err != nil {
		t.Fatal(err)
	}
	if want := (core.Resource{Kind: "port", Variable: "P", Default: "4173", Workspace: "0070"}); p.WorkspaceIsolation.Resources[0] != want {
		t.Errorf("resource = %+v, want %+v", p.WorkspaceIsolation.Resources[0], want)
	}
	if p.Lint.Commands != "# concurrent\na | b\n" {
		t.Errorf("lint = %q", p.Lint.Commands)
	}
	if p.Test != nil {
		t.Errorf("an absent section is %+v, want nil", p.Test)
	}
	if n := p.Node("lint.commands"); n == nil || n.Value != string(p.Lint.Commands) {
		t.Errorf("Node(lint.commands) = %+v", n)
	}
	for _, key := range []string{"test", "lint.nope", "lint.commands.x"} {
		if n := p.Node(key); n != nil {
			t.Errorf("Node(%s) = %+v, want nil", key, n)
		}
	}
}

func TestProjectReadModes(t *testing.T) {
	t.Parallel()
	const (
		head     = "glossary: head\n"
		tree     = "glossary: tree\n"
		bad      = "nope: x\n"
		md       = "md"   // only project.md
		dir      = "dir"  // a directory in place of project.yaml
		link     = "link" // a dangling link in its place
		noRepo   = "norepo"
		differs  = "<root>/.flow/project.yaml differs from HEAD on glossary, using HEAD: commit or restore it"
		wtBad    = "the working tree's settings are invalid, using HEAD: <root>/.flow/project.yaml"
		outdated = "<root>/.flow/project.md is no longer read — merge the base branch to get .flow/project.yaml"
	)
	for _, tc := range []struct {
		name, head, tree string // "" is neither file
		fromHead         string // the glossary LoadProjectHead reads
		warning          string // its warning's start
		headErr          error
		treeErr          error // LoadProject's
	}{
		{name: "HEAD wins and warns", head: head, tree: tree, fromHead: "head", warning: differs},
		{name: "no difference on the section read", head: head, tree: head + "credentials: x\n", fromHead: "head"},
		{name: "HEAD without the file", tree: tree, fromHead: "tree"},
		{name: "HEAD with only project.md", head: md, tree: tree, fromHead: "tree"},
		{name: "HEAD valid, the working tree invalid", head: head, tree: bad, fromHead: "head", warning: wtBad, treeErr: core.ErrProjectInvalid},
		{name: "HEAD valid, the working tree missing", head: head, fromHead: "head", treeErr: core.ErrProjectNotConfigured},
		{name: "HEAD valid, a directory in the working tree", head: head, tree: dir, fromHead: "head", warning: wtBad, treeErr: core.ErrProjectInvalid},
		{name: "HEAD invalid, the working tree valid", head: bad, tree: tree, headErr: core.ErrProjectInvalid},
		{name: "HEAD holds a directory", head: dir, tree: tree, headErr: core.ErrProjectInvalid},
		{name: "HEAD holds a link", head: link, tree: tree, headErr: core.ErrProjectInvalid},
		{name: "not a repository", head: noRepo, tree: tree, fromHead: "tree"},
		{name: "outdated at HEAD and in the working tree", head: md, tree: md, headErr: core.ErrProjectOutdated, treeErr: core.ErrProjectOutdated},
		{name: "outdated at HEAD, neither in the working tree", head: md, headErr: core.ErrProjectOutdated, treeErr: core.ErrProjectNotConfigured},
		{name: "outdated outside a repository", head: noRepo, tree: md, headErr: core.ErrProjectOutdated, treeErr: core.ErrProjectOutdated},
		{name: "neither file", headErr: core.ErrProjectNotConfigured, treeErr: core.ErrProjectNotConfigured},
		{name: "a directory in place of the file", tree: dir, headErr: core.ErrProjectInvalid, treeErr: core.ErrProjectInvalid},
		{name: "a dangling link in place of the file", tree: link, headErr: core.ErrProjectInvalid, treeErr: core.ErrProjectInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			file := filepath.Join(root, ".flow", "project.yaml")
			switch tc.tree {
			case "":
			case md:
				guardtest.WriteFile(t, filepath.Join(root, ".flow", "project.md"), "## lint\n")
			case dir:
				guardtest.Mkdir(t, file)
			case link:
				guardtest.Mkdir(t, filepath.Dir(file))
				if err := os.Symlink("nowhere", file); err != nil {
					t.Fatal(err)
				}
			default:
				guardtest.WriteFile(t, file, tc.tree)
			}

			ls, blob := core.Result{}, tc.head
			switch tc.head {
			case "":
			case noRepo:
				ls.Code = 128
			case md:
				ls.Stdout = []byte("100644 blob m1\t.flow/project.md\n")
			case dir:
				blob = head // valid, so only the mode refuses it
				ls.Stdout = []byte("040000 tree y1\t.flow/project.yaml\n")
			case link:
				blob = head
				ls.Stdout = []byte("120000 blob y1\t.flow/project.yaml\n")
			default:
				ls.Stdout = []byte("100644 blob m1\t.flow/project.md\n100644 blob y1\t.flow/project.yaml\n")
			}
			fx := &guardtest.FakeExec{Answers: map[string]core.Result{
				"git -C " + root + " ls-tree HEAD .flow/project.yaml .flow/project.md": ls,
				"git -C " + root + " cat-file blob y1":                                 {Stdout: []byte(blob)},
			}}

			p, warning, err := core.LoadProjectHead(core.Env{Exec: fx.Run}, root, "glossary")
			checkProject(t, "LoadProjectHead", root, p, err, tc.fromHead, tc.headErr, outdated)
			if warning = strings.ReplaceAll(warning, root, "<root>"); !strings.HasPrefix(warning, tc.warning) || (tc.warning == "") != (warning == "") {
				t.Errorf("warning = %q, want %q", warning, tc.warning)
			}

			p, err = core.LoadProject(core.Env{}, root)
			want := ""
			if tc.treeErr == nil {
				want = strings.Fields(tc.tree)[1]
			}
			checkProject(t, "LoadProject", root, p, err, want, tc.treeErr, outdated)
		})
	}
}

func checkProject(t *testing.T, loader, root string, p *core.Project, err error, glossary string, wantErr error, outdated string) {
	t.Helper()
	if !errors.Is(err, wantErr) {
		t.Fatalf("%s: err = %v, want %v", loader, err, wantErr)
	}
	if wantErr == nil && p.Glossary != glossary {
		t.Errorf("%s read %q, want %q", loader, p.Glossary, glossary)
	}
	if wantErr == core.ErrProjectOutdated && strings.ReplaceAll(err.Error(), root, "<root>") != outdated {
		t.Errorf("%s: err = %v, want %s", loader, err, outdated)
	}
}

func TestProjectHeadUnreadableIsAnError(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	guardtest.WriteFile(t, root+"/.flow/project.yaml", "glossary: tree\n")
	fx := &guardtest.FakeExec{Answers: map[string]core.Result{
		"git -C " + root + " ls-tree HEAD .flow/project.yaml .flow/project.md": {Stdout: []byte("100644 blob y1\t.flow/project.yaml\n")},
		"git -C " + root + " cat-file blob y1":                                 {Code: 128, Stderr: []byte("fatal: bad object\n")},
	}}
	_, _, err := core.LoadProjectHead(core.Env{Exec: fx.Run}, root, "glossary")
	if !errors.Is(err, core.ErrProjectInvalid) || !strings.Contains(err.Error(), "fatal: bad object") {
		t.Errorf("err = %v, want ErrProjectInvalid carrying git's message", err)
	}
}
