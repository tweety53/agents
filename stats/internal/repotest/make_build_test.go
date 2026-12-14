package repotest

// TestMakeBuild pins stats/Makefile: the `build` target's recipe and the
// `restart` target's dependency on it.
//
// The build-target cases run `make -n build` in stats/ and assert on the
// PRINTED RECIPE. `-n` is the whole point: the defect they pin is a MISSING
// `-o` in the recipe text, and `-n` shows the recipe without running it --
// no real compile, no `npm ci`, no Vite run. The restart case asserts on the
// Makefile's source text.
//
// WHY THIS EXISTS. `make build` ran `go build ./...` alone, which compiles
// every package and discards the binaries; an operator who skipped the
// hand-written `go build -o bin/flowd ./cmd/flowd` after it ran whatever stale
// bin/flowd was on disk. Each case was first run against the old Makefile and
// failed there.

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestMakeBuild(t *testing.T) {
	t.Parallel()
	statsDir := filepath.Join(repoRoot(t), "stats")

	// The recipe, captured once: a `make -n` that itself fails is a hard stop.
	cmd := exec.Command("make", "-n", "build")
	cmd.Dir = statsDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("make -n build in %s: %v\n%s", statsDir, err, out)
	}
	recipe := string(out)
	src, err := os.ReadFile(filepath.Join(statsDir, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	makefile := string(src)

	recipeMatches := func(name, pattern string) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if !regexp.MustCompile("(?m)" + pattern).MatchString(recipe) {
				t.Errorf("no recipe line matched /%s/; recipe was:\n%s", pattern, recipe)
			}
		})
	}

	// Each `-o` path is anchored on a following space or end-of-line so
	// `bin/flow` cannot be satisfied by the `bin/flowd` line.
	recipeMatches("build target emits bin/flowd",
		`(^|[[:space:]])go build[[:space:]]+-o[[:space:]]+bin/flowd[[:space:]]+\./cmd/flowd([[:space:]]|$)`)
	recipeMatches("build target emits bin/flow",
		`(^|[[:space:]])go build[[:space:]]+-o[[:space:]]+bin/flow[[:space:]]+\./cmd/flow([[:space:]]|$)`)
	recipeMatches("build target emits bin/flow-guard",
		`(^|[[:space:]])go build[[:space:]]+-o[[:space:]]+bin/flow-guard[[:space:]]+\./cmd/flow-guard([[:space:]]|$)`)
	// The compile-all pass: without it every library with no binary of its
	// own would stop being compiled here.
	recipeMatches("build target still compiles every package",
		`(^|[[:space:]])go build[[:space:]]+\./\.\.\.([[:space:]]|$)`)

	// The `build` prerequisite is the only writer of $(LIVE_BIN); the recipe
	// must not have quietly regrown its own build to compensate.
	t.Run("restart depends on build to produce $(LIVE_BIN), and does not rebuild it", func(t *testing.T) {
		t.Parallel()
		var rule string
		var body []string
		inside := false
		for _, line := range strings.Split(makefile, "\n") {
			switch {
			case strings.HasPrefix(line, "restart:"):
				rule, inside = line, true
			case inside && line != "" && line[0] != '\t' && line[0] != '#':
				inside = false
			case inside:
				body = append(body, line)
			}
		}
		if rule == "" {
			t.Error("no `restart:` rule found in stats/Makefile")
		} else if !regexp.MustCompile(`^restart:([[:space:]]|.*[[:space:]])build([[:space:]]|$)`).MatchString(rule) {
			t.Error("`restart:` does not declare `build` as a prerequisite, so nothing refreshes $(LIVE_BIN)")
		}
		if strings.Contains(strings.Join(body, "\n"), "go build -o $(LIVE_BIN)") {
			t.Error("`restart:`'s recipe rebuilds $(LIVE_BIN), which its `build` prerequisite already wrote")
		}
		// The installed flow-guard is rebuilt with the CLI, through setup's own builder.
		if !regexp.MustCompile(`FLOW_SETUP_REPO_ROOT=\$\(abspath \.\.\) \$\(LIVE_CLI\) setup guard-binary`).MatchString(strings.Join(body, "\n")) {
			t.Error("`restart:`'s recipe does not reinstall flow-guard (`$(LIVE_CLI) setup guard-binary`), so the guard on PATH goes stale")
		}
		// It runs last: a skipped slot exits 1, and a stop before the daemon restart would leave the
		// new CLI beside the old flowd -- the split KAN-284 warns about.
		recipe := strings.Join(body, "\n")
		if g, d := strings.Index(recipe, "setup guard-binary"), strings.Index(recipe, "setup start-daemon ./$(LIVE_BIN)"); g < d {
			t.Error("`restart:` installs flow-guard before it restarts flowd; a failed install would leave the CLI and daemon split")
		}
	})

	// KAN-987: web-dist builds the SPA only when internal/web/dist/index.html
	// is absent. `make -n` over a copy of the Makefile, so npm never runs.
	t.Run("web-dist builds the SPA only when it is absent", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "Makefile"), src, 0o600); err != nil {
			t.Fatal(err)
		}
		dist := filepath.Join(dir, "internal", "web", "dist")
		if err := os.MkdirAll(dist, 0o755); err != nil {
			t.Fatal(err)
		}
		index := filepath.Join(dist, "index.html")
		if err := os.WriteFile(index, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		dryRun := func() string {
			out, _ := exec.Command("make", "-s", "-n", "-C", dir, "web-dist").CombinedOutput()
			return string(out)
		}
		built := dryRun()
		if err := os.Remove(index); err != nil {
			t.Fatal(err)
		}
		missing := dryRun()
		if strings.Contains(built, "npm ci") {
			t.Errorf("with index.html present it runs:\n%s", built)
		} else if !strings.Contains(missing, "npm ci") {
			t.Errorf("with no index.html it runs no npm ci:\n%s", missing)
		}
	})
}

// TestMakeWebBuildRefusesSymlinkedNodeModules pins kan-1037's finding: a
// throwaway copy that symlinked the shared web/node_modules had `npm ci` empty
// the shared directory through the link. web-build and web-test must refuse
// before npm runs. A stub npm on PATH records any invocation.
func TestMakeWebBuildRefusesSymlinkedNodeModules(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile(filepath.Join(repoRoot(t), "stats", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"web-build", "web-test"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			dir, shared, bin := t.TempDir(), t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "Makefile"), src, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(dir, "web"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(shared, filepath.Join(dir, "web", "node_modules")); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(shared, "marker")
			if err := os.WriteFile(marker, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			called := filepath.Join(bin, "called")
			stub := "#!/bin/sh\ntouch " + called + "\nexit 0\n"
			if err := os.WriteFile(filepath.Join(bin, "npm"), []byte(stub), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("make", "-s", "-C", dir, target)
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
			var stderr strings.Builder
			cmd.Stderr = &stderr
			if err := cmd.Run(); err == nil {
				t.Error("make exited 0 over a symlinked web/node_modules")
			}
			if !strings.Contains(stderr.String(), "symlinked web/node_modules") {
				t.Errorf("stderr lacks the refusal:\n%s", stderr.String())
			}
			if _, err := os.Stat(called); err == nil {
				t.Error("npm was invoked")
			}
			if _, err := os.Stat(marker); err != nil {
				t.Errorf("marker gone: %v", err)
			}
		})
	}
}
