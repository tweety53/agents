package records

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// DefaultStateRoot is the root of every project's state directory;
// FLOW_STATE_DIR overrides it (config.StateRoot).
const DefaultStateRoot = "/Users/tweety53/Agents/flow/state"

// GuardRunsPath is the append-only file flow-guard buffers each dispatched
// guard's run in, one GuardRun JSON line, for flowd to ingest into
// guard_runs -- under the state root getenv names: FLOW_STATE_DIR, else DefaultStateRoot.
func GuardRunsPath(getenv func(string) string) string {
	return filepath.Join(stateRoot(getenv), "guard-runs.jsonl")
}

func stateRoot(getenv func(string) string) string {
	if root := getenv("FLOW_STATE_DIR"); root != "" {
		return root
	}
	return DefaultStateRoot
}

// AppendJSONLine appends v to path as one JSON line: one O_APPEND write, so
// concurrent writers never interleave, and no flowd call -- flowd ingests
// the file on its own schedule (cmd/flowd/ingest.go). Every failure is
// swallowed: a measurement never changes the answer of what it measures.
func AppendJSONLine(path string, v any) {
	line, err := json.Marshal(v)
	if err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	_, _ = f.Write(append(line, '\n'))
	_ = f.Close()
}
