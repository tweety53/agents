package guardtest

import (
	"bytes"
	"io"
	"strings"
	"sync"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// FakeExec is a core.Env.Exec that answers by argument list: Answers is
// keyed by the name and args joined with single spaces. An unknown call
// exits 127 with "command not found". Calls records every call in order,
// its Stdin read into a fresh reader so a test can inspect it.
type FakeExec struct {
	Answers map[string]core.Result

	mu    sync.Mutex
	Calls []core.Call
}

// Run is the core.Env.Exec func.
func (f *FakeExec) Run(c core.Call) core.Result {
	if c.Stdin != nil {
		b, _ := io.ReadAll(c.Stdin)
		c.Stdin = bytes.NewReader(b)
	}
	key := strings.Join(append([]string{c.Name}, c.Args...), " ")
	f.mu.Lock()
	f.Calls = append(f.Calls, c)
	r, ok := f.Answers[key]
	f.mu.Unlock()
	if !ok {
		return core.Result{Stderr: []byte(key + ": command not found\n"), Code: 127}
	}
	if c.Combined {
		r.Stdout = append(append([]byte{}, r.Stdout...), r.Stderr...)
		r.Stderr = nil
	}
	return r
}
