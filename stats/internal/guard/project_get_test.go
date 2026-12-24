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

// pgRun runs project-get with git answered by fake (an empty one exits 127 on
// every call, as outside a repository) and root shown as <root>.
func pgRun(fake *guardtest.FakeExec, root string, args ...string) pgRes {
	var out, errb bytes.Buffer
	rc := Registry["project-get"](args, core.Env{Getenv: os.Getenv, Exec: fake.Run}, &out, &errb)
	return pgRes{rc, out.String(), strings.ReplaceAll(errb.String(), root, "<root>")}
}

const pgCfg = `glossary: docs/glossary.md
credentials: ""
lint:
  commands: |
    # concurrent
    ! gofmt -l . | grep '\.go'

    make lint
  notes: Long enough that the emitter's default width of eighty characters would have wrapped this line in two.
qa: {driver: canvas, viewport: 390x844}
workspace_isolation:
  resources:
    - {kind: port, variable: PORT, default: 0070, workspace: "+<offset>"}
`

func TestProjectGet(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, file, body, key string
		want                  pgRes
	}{
		{"string", "project.yaml", pgCfg, "glossary", pgRes{0, "docs/glossary.md\n", ""}},
		{"empty string", "project.yaml", pgCfg, "credentials", pgRes{0, "", ""}},
		{"command block at a dotted key", "project.yaml", pgCfg, "lint.commands",
			pgRes{0, "# concurrent\n! gofmt -l . | grep '\\.go'\n\nmake lint\n", ""}},
		{"section", "project.yaml", pgCfg, "lint",
			pgRes{0, "commands: |\n  # concurrent\n  ! gofmt -l . | grep '\\.go'\n\n  make lint\nnotes: Long enough that the emitter's default width of eighty characters would have wrapped this line in two.\n", ""}},
		{"flow mapping", "project.yaml", pgCfg, "qa", pgRes{0, "{driver: canvas, viewport: 390x844}\n", ""}},
		{"list", "project.yaml", pgCfg, "workspace_isolation.resources",
			pgRes{0, "- {kind: port, variable: PORT, default: 0070, workspace: \"+<offset>\"}\n", ""}},
		{"absent section", "project.yaml", pgCfg, "test", pgRes{1, "", "project-get: <root>/.flow/project.yaml does not declare test\n"}},
		{"absent key of a section", "project.yaml", pgCfg, "qa.helpers", pgRes{1, "", "project-get: <root>/.flow/project.yaml does not declare qa.helpers\n"}},
		{"no settings file", "other", "", "lint", pgRes{1, "", "project-get: <root>/.flow/project.yaml does not exist\n"}},
		{"invalid", "project.yaml", "\"a\\eb\": 1\n", "lint", pgRes{2, "", "project-get: <root>/.flow/project.yaml: line 1: unknown key `a\\x1bb`\n"}},
		{"outdated", "project.md", "## lint\n", "lint",
			pgRes{2, "", "project-get: <root>/.flow/project.md is no longer read — merge the base branch to get .flow/project.yaml\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			guardtest.WriteFile(t, root+"/.flow/"+tc.file, tc.body)
			if got := pgRun(&guardtest.FakeExec{}, root, root, tc.key); got != tc.want {
				t.Errorf("got:  %+v\nwant: %+v", got, tc.want)
			}
		})
	}
}

func TestProjectGetUsage(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, args := range map[string][]string{
		"root not a directory": {dir + "/missing", "lint"},
		"one argument":         {dir},
		"three arguments":      {dir, "a", "b"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := pgRun(&guardtest.FakeExec{}, dir, args...); got.rc != 2 || got.out != "" {
				t.Errorf("got %+v, want exit 2 and no stdout", got)
			}
		})
	}
}

func TestProjectGetReadsHEADOverTheWorkingTree(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	guardtest.WriteFile(t, root+"/.flow/project.yaml", "glossary: edited.md\n")
	fake := &guardtest.FakeExec{Answers: map[string]core.Result{
		"git -C " + root + " ls-tree HEAD .flow/project.yaml .flow/project.md": {Stdout: []byte("100644 blob abc\t.flow/project.yaml\n")},
		"git -C " + root + " cat-file blob abc":                                {Stdout: []byte(pgCfg)},
	}}
	got := pgRun(fake, root, root, "glossary")
	if got.rc != 0 || got.out != "docs/glossary.md\n" || !strings.Contains(got.err, "WARNING: <root>/.flow/project.yaml differs from HEAD on glossary") {
		t.Errorf("got %+v, want HEAD's value and a warning", got)
	}
}

// A caller's GIT_DIR, GIT_WORK_TREE and GIT_INDEX_FILE (a hook, a rebase
// --exec) never choose which repository's HEAD is read. Not parallel: t.Setenv.
func TestProjectGetIgnoresAmbientGitEnv(t *testing.T) {
	t.Setenv("GIT_DIR", "/hostile/.git")
	t.Setenv("GIT_WORK_TREE", "/hostile")
	t.Setenv("GIT_INDEX_FILE", "/hostile/.git/index")
	root := t.TempDir()
	fake := &guardtest.FakeExec{}
	pgRun(fake, root, root, "lint")
	if len(fake.Calls) == 0 {
		t.Fatal("no git call recorded")
	}
	for _, c := range fake.Calls {
		if len(c.Env) == 0 {
			t.Errorf("git %v inherits the caller's environment", c.Args)
		}
		for _, kv := range c.Env {
			if strings.HasPrefix(kv, "GIT_DIR=") || strings.HasPrefix(kv, "GIT_WORK_TREE=") || strings.HasPrefix(kv, "GIT_INDEX_FILE=") {
				t.Errorf("git %v ran with %s", c.Args, kv)
			}
		}
	}
}
