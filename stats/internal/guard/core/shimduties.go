package core

import (
	"os"
	"os/exec"
)

// The duties every guard's scripts/<name>.sh shim carried beside its exec,
// now in the binary: the cannot-answer code by guard name and a sibling
// guard's command.

// CannotAnswer is guard name's "could not answer" exit code — the code
// `flow-guard` (cmd/flow/guard.go) exits for a failure of its own past the name: 2.
func CannotAnswer(name string) int {
	return 2
}

// SiblingExe, when set, is the executable sibling guards run as instead of
// this one: this package's tests point it at a flow-guard built from these
// sources, so a sibling runs as the production binary, never as the
// race-instrumented test binary.
var SiblingExe string

// selfExe is the executable a sibling guard runs as: SiblingExe, else this
// very executable.
func selfExe() (string, error) {
	if SiblingExe != "" {
		return SiblingExe, nil
	}
	return os.Executable()
}

// RunSibling is the command that runs sibling guard name with args: this
// very executable, the sibling's name its first argument — the same process
// isolation and exit codes the sibling's own scripts/<name>.sh exec gave.
// It runs in env.Dir; a caller sets the rest. An executable that cannot be
// resolved surfaces as the command's start error.
func RunSibling(env Env, name string, args ...string) *exec.Cmd {
	self, err := selfExe()
	cmd := exec.Command(self, append([]string{name}, args...)...)
	if err != nil {
		cmd.Err = err
	}
	cmd.Dir = env.Dir
	return cmd
}

// SiblingCmd is RunSibling, unless override — the sibling's
// FLOW_GUARD_<NAME> test override — names an executable to run instead.
func SiblingCmd(env Env, override, name string, args ...string) *exec.Cmd {
	if p := env.Getenv(override); p != "" {
		cmd := exec.Command(p, args...)
		cmd.Dir = env.Dir
		return cmd
	}
	return RunSibling(env, name, args...)
}
