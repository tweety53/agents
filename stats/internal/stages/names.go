// Package stages holds the documented stage vocabulary of the flow pipeline commands,
// authored here, plus the constants the daemon and CLI share to interpret stage marks.
// A stage's Key is what marks carry and the store groups by: declared, never derived
// from Name, and never changed. Name is prose for humans and may be reworded freely.
package stages

import (
	"fmt"
	"strings"
)

// Command is a flow pipeline command name, including the leading slash.
type Command string

const (
	Flow            Command = "/flow"
	FlowInteractive Command = "/flow-interactive"
)

// Stage is one documented pipeline stage: a stable key, a human-readable
// name, and every command that runs it.
//
// Commands is namespaced by the command that *defines* the stage.
type Stage struct {
	Key      string
	Name     string
	Commands []Command
}

// Table is the ordered, hand-authored list of stages. Row order is the order
// a run marks them in.
var Table = []Stage{
	{Key: "flow.plan", Name: "Plan — kickoff to the plan gate", Commands: []Command{Flow, FlowInteractive}},
	{Key: "flow.implement", Name: "Implement", Commands: []Command{Flow, FlowInteractive}},
	{Key: "flow.review", Name: "Review", Commands: []Command{Flow, FlowInteractive}},
	{Key: "flow.verify", Name: "Verify: lint and test", Commands: []Command{Flow, FlowInteractive}},
	{Key: "flow.land", Name: "Land", Commands: []Command{Flow, FlowInteractive}},
	{Key: "flow.self-review", Name: "Run the self-review pass (run 1)", Commands: []Command{Flow, FlowInteractive}},
	{Key: "flow.cleanup", Name: "Cleanup (run 2) ▸", Commands: []Command{Flow, FlowInteractive}},
}

// byKey indexes Table by Key, byCommand by each command running a stage, in Table
// order. Both panic on a duplicate key, which would silently merge two stages in
// every statistic.
var (
	byKey     map[string]Stage
	byCommand map[Command][]Stage
)

func init() {
	byKey = make(map[string]Stage, len(Table))
	byCommand = make(map[Command][]Stage)
	for _, s := range Table {
		if _, dup := byKey[s.Key]; dup {
			panic(fmt.Sprintf("stages: duplicate key %q in Table -- two stages sharing a key would merge two different things in every statistic", s.Key))
		}
		byKey[s.Key] = s
		for _, c := range s.Commands {
			byCommand[c] = append(byCommand[c], s)
		}
	}
}

// ForCommand returns command's stage keys in Table order -- the order a run
// of that command marks them -- or nil for an unknown command.
func ForCommand(command Command) []string {
	out := make([]string, 0, len(byCommand[command]))
	for _, s := range byCommand[command] {
		out = append(out, s.Key)
	}
	return out
}

// Valid reports whether key is a documented stage key of command.
func Valid(command Command, key string) bool {
	s, ok := byKey[key]
	if !ok {
		return false
	}
	for _, c := range s.Commands {
		if c == command {
			return true
		}
	}
	return false
}

// Name returns the documented human-readable name for key, and whether key
// is documented at all. This is the one place the interface should ever go
// from a stored key to prose -- a mark itself never carries a name, only a
// key.
func Name(key string) (string, bool) {
	s, ok := byKey[key]
	if !ok {
		return "", false
	}
	return s.Name, true
}

// ErrUnknownStage is returned by Validate when key is not a documented
// stage key of command -- either because command itself runs no documented
// stages or because key is not
// among them.
type ErrUnknownStage struct {
	Command Command
	Stage   string
}

func (e *ErrUnknownStage) Error() string {
	alternatives := byCommand[e.Command]
	if len(alternatives) == 0 {
		return fmt.Sprintf("flow: %q is not a stage key: %s marks no stages",
			e.Stage, e.Command)
	}
	keys := make([]string, len(alternatives))
	for i, s := range alternatives {
		keys[i] = s.Key
	}
	return fmt.Sprintf("flow: %q is not a documented stage key of %s -- documented stage keys are: %s",
		e.Stage, e.Command, strings.Join(keys, "; "))
}

// Validate returns nil when key is a documented stage key of command, and
// an *ErrUnknownStage naming the documented alternatives otherwise. This is
// the check that keeps a mark from ever recording an undocumented stage: a
// mark naming a key absent from Table is rejected
// here, before it ever reaches the store.
func Validate(command Command, key string) error {
	if Valid(command, key) {
		return nil
	}
	return &ErrUnknownStage{Command: command, Stage: key}
}
