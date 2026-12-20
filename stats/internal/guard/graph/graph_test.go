package graph

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

const section = "## graph check\n\n| Setting | Value |\n|---------|-------|\n| `paths` | `src/**/*.php`, `jobs/**` |\n| `graph` | `../gymie-playwright/rts/graph.json` |\n"

func project(t *testing.T, md string) string {
	t.Helper()
	root := t.TempDir()
	if md != "" {
		if err := os.MkdirAll(filepath.Join(root, ".flow"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".flow/project.md"), []byte(md), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func run(t *testing.T, name string, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := core.Registry[name](args, core.Env{Getenv: os.Getenv, Stdin: strings.NewReader(stdin)}, &out, &errb)
	return code, out.String(), errb.String()
}

func TestCheckGraphTrigger(t *testing.T) {
	for _, c := range []struct {
		name, md, stdin string
		code            int
		out             string
	}{
		{"match", "# p\n\n" + section + "\n## run\n", "README.md\nsrc/Api/User.php\n", 0, "GRAPH-TRIGGER-MATCH"},
		{"no match", section, "web/app.ts\n", 1, "GRAPH-TRIGGER-NO-MATCH"},
		{"empty diff", section, "", 1, "GRAPH-TRIGGER-NO-MATCH"},
		{"no section", "## run\n", "src/a.php\n", 2, ""},
		{"no project.md", "", "src/a.php\n", 2, ""},
		{"twice", section + section, "src/a.php\n", 2, ""},
		{"no paths", "## graph check\n\n| `graph` | `x` |\n", "src/a.php\n", 2, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, out, errb := run(t, "check-graph-trigger", c.stdin, project(t, c.md))
			if code != c.code || !strings.Contains(out, c.out) {
				t.Fatalf("code %d (want %d)\nstdout: %s\nstderr: %s", code, c.code, out, errb)
			}
			if code == 0 && !strings.Contains(out, "MATCH: src/Api/User.php — matched `src/**/*.php`") {
				t.Fatalf("missing MATCH line: %s", out)
			}
			if code == 2 && !strings.Contains(errb, "GRAPH-TRIGGER-") {
				t.Fatalf("missing cause token: %s", errb)
			}
		})
	}
}

func gitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}} {
		if r := core.Git(core.Env{Getenv: os.Getenv}, 0)(append([]string{"-C", dir}, args...)...); r.Code != 0 || r.Err != nil {
			t.Fatalf("git %v: %v %s", args, r.Err, r.Stderr)
		}
	}
	return dir
}

// marker is built from parts so this file never holds it whole.
var marker = "RTS-" + "TMP"

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCheckTmpLog(t *testing.T) {
	if marker != Marker {
		t.Fatalf("Marker = %q", Marker)
	}
	clean := gitRepo(t, map[string]string{"a.php": "<?php echo 1;\n", ".gitignore": "*.log\n"})
	write(t, filepath.Join(clean, "scratch.log"), marker+"\n")
	if code, out, errb := run(t, "check-tmp-log", "", clean); code != 0 {
		t.Fatalf("clean tree (ignored file holds marker): code %d\n%s%s", code, out, errb)
	}
	dirty := gitRepo(t, map[string]string{"a.php": "<?php\nerror_log('" + marker + " sql');\n"})
	code, out, errb := run(t, "check-tmp-log", "", dirty)
	if code != 1 || !strings.Contains(errb, "a.php:2:") {
		t.Fatalf("left marker: code %d\n%s%s", code, out, errb)
	}
	untracked := gitRepo(t, map[string]string{"a.php": "ok\n"})
	write(t, filepath.Join(untracked, "new.php"), marker+"\n")
	if code, out, errb := run(t, "check-tmp-log", "", untracked); code != 1 || !strings.Contains(errb, "new.php:1:") {
		t.Fatalf("untracked non-ignored file missed: code %d\n%s%s", code, out, errb)
	}
	sub := gitRepo(t, map[string]string{"a.php": marker + "\n"})
	write(t, filepath.Join(sub, "web/x.ts"), "ok\n")
	if code, out, errb := run(t, "check-tmp-log", "", filepath.Join(sub, "web")); code != 1 || !strings.Contains(errb, "a.php:1:") {
		t.Fatalf("subdir did not search from repo root: code %d\n%s%s", code, out, errb)
	}
	if code, _, _ := run(t, "check-tmp-log", "", t.TempDir()); code != 2 {
		t.Fatalf("non-repo: code %d, want 2", code)
	}
}

// TestAgentsRepoHoldsNoMarker: the guard passes on this repository itself.
func TestAgentsRepoHoldsNoMarker(t *testing.T) {
	if code, out, errb := run(t, "check-tmp-log", "", "../../../.."); code != 0 {
		t.Fatalf("agents repo trips its own guard: code %d\n%s%s", code, out, errb)
	}
}
