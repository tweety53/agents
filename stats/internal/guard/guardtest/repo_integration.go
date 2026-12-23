//go:build integration

package guardtest

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// gitEnv is what every fixture-building git runs under: the user's global
// config masked, no `git maintenance run --auto` child, GIT_EDITOR=true so a
// host editor cannot interfere, the files ref backend, and a fixed identity.
var gitEnv = []string{"GIT_CONFIG_GLOBAL=/dev/null",
	"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=maintenance.auto", "GIT_CONFIG_VALUE_0=false",
	"GIT_EDITOR=true", "GIT_DEFAULT_REF_FORMAT=files",
	"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
	"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com"}

// RepoShape is one fixture repository: git init [-b Branch], plus one empty
// commit with message Commit when Commit is set.
type RepoShape struct {
	Branch, Commit string
}

// FxGit builds fixtures under gitEnv. The first failure is kept and every
// later call skipped, so a fixture reports its error once, at the end.
type FxGit struct{ Err error }

func (g *FxGit) Git(dir string, args ...string) string {
	if g.Err != nil {
		return ""
	}
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), gitEnv...)
	var errb bytes.Buffer
	cmd.Stderr = &errb
	out, err := cmd.Output()
	if err != nil {
		g.Err = fmt.Errorf("git %v: %v\n%s", args, err, errb.String())
	}
	return strings.TrimRight(string(out), "\n")
}

// FixtureRepoWithOrigin builds a bare repository at origin and a clone at dir
// with s.Commit on s.Branch pushed to it and tracking it, origin/HEAD naming
// s.Branch as a clone's does.
func FixtureRepoWithOrigin(t *testing.T, dir, origin string, s RepoShape) {
	t.Helper()
	var g FxGit
	g.Git("", "init", "-q", "--bare", "-b", s.Branch, origin)
	g.Git("", "init", "-q", "-b", s.Branch, dir)
	g.Git(dir, "commit", "-q", "--allow-empty", "-m", s.Commit)
	g.Git(dir, "remote", "add", "origin", origin)
	g.Git(dir, "push", "-q", "-u", "origin", s.Branch)
	g.Git(dir, "remote", "set-head", "origin", s.Branch)
	if g.Err != nil {
		t.Fatal(g.Err)
	}
}
