package core

// CannotAnswer is guard name's "could not answer" exit code — the code
// `flow-guard` (cmd/flow/guard.go) exits for a failure of its own past the name: 2.
func CannotAnswer(name string) int {
	return 2
}
