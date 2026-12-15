package guardtest

import (
	"bytes"
	_ "embed"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// Main is the TestMain of every guard package: it keeps every test off flowd
// (no telemetry, and a dead records address so a stray read fails fast
// instead of reaching the dev store), then runs m.
func Main(m *testing.M) {
	os.Setenv("FLOW_GUARD_TELEMETRY", "off")
	os.Setenv("FLOW_RECORDS_ADDR", "http://127.0.0.1:1")
	os.Exit(m.Run())
}

func Ptr(s string) *string { return &s }

func Mkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

func WriteFile(t *testing.T, path, body string) {
	t.Helper()
	Mkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// ReadString is a file's content, "" when it cannot be read.
func ReadString(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

func Exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

const ProjectCommands = `
| Command | Runs |
|---------|------|
| ` + "`create`" + ` | ` + "`./scripts/workspace create`" + ` |
| ` + "`remove`" + ` | ` + "`./scripts/workspace remove`" + ` |
`

// TestPolicy is `flow policy get` as 0061_role_pairs.sql seeds it: the
// Allowed pairs table as it stood when the pairs moved into flowd
// (testdata/policy.json, which cmd/flow's and internal/api's tests read too).
// Embedded, not read off the working directory, so it needs no locating.
//
//go:embed testdata/policy.json
var testPolicyJSON string

var TestPolicy = strings.TrimSpace(testPolicyJSON)

// GuardResult is one in-process run: stdout, stderr, and the two merged in
// write order with trailing newlines stripped.
type GuardResult struct {
	Rc               int
	Out, Stdout, Err string
}

// lockedWriter serialises writes: a guard's child process has its stdout and
// stderr copied by two goroutines, and both land in one merged buffer.
type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// RunFunc runs the guard fn, looked up under name, in process: its exit and
// its merged, stdout and stderr output.
func RunFunc(name string, fn core.Func, args []string, env core.Env) GuardResult {
	if fn == nil {
		return GuardResult{Rc: -1, Out: name + " is not registered"}
	}
	var mu sync.Mutex
	var all, o, e bytes.Buffer
	rc := fn(args, env, lockedWriter{&mu, io.MultiWriter(&o, &all)}, lockedWriter{&mu, io.MultiWriter(&e, &all)})
	return GuardResult{rc, strings.TrimRight(all.String(), "\n"), o.String(), e.String()}
}
