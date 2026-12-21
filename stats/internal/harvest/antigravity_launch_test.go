package harvest_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tweety53/agents/stats/internal/harvest"
)

// agStampDeps records every session-key stamp, in order.
type agStampDeps struct {
	harvest.NoDeps
	stamps []string
}

func (d *agStampDeps) StampSessionDispatchAgent(_ context.Context, _, key, agentID string) (bool, error) {
	d.stamps = append(d.stamps, key+"="+agentID)
	return true, nil
}

const agParentID = "022ec15f-8934-4189-ab82-e699bd250eeb"

// agLaunchFixture is an Antigravity brain root driven by a Watcher on a
// test clock.
type agLaunchFixture struct {
	t     *testing.T
	root  string
	deps  *agStampDeps
	w     *harvest.Watcher
	clock time.Time
}

func newAgLaunchFixture(t *testing.T) *agLaunchFixture {
	f := &agLaunchFixture{t: t, root: t.TempDir(), deps: &agStampDeps{}, clock: time.Date(2026, 12, 20, 21, 21, 0, 0, time.UTC)}
	f.w = harvest.NewWatcher([]harvest.Source{harvest.NewAntigravitySource(f.root)}, newFakeHarvestSink(), harvest.NewAttributor(&fakeWindowSource{}), f.deps, nil)
	f.w.SetNowForTest(func() time.Time { return f.clock })
	return f
}

func (f *agLaunchFixture) path(convID string) string {
	return filepath.Join(f.root, convID, ".system_generated", "logs", "transcript.jsonl")
}

// write sets convID's transcript to body.
func (f *agLaunchFixture) write(convID, body string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.path(convID)), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(f.path(convID), []byte(body), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// child writes convID's transcript opening with prompt, as delegated.
func (f *agLaunchFixture) child(convID, prompt string) {
	f.write(convID, `{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE","created_at":"2026-12-20T21:20:59Z","content":"<SYSTEM_MESSAGE>\n[Message] sender=`+agParentID+` content=`+prompt+`"}`+"\n")
}

func (f *agLaunchFixture) run() {
	f.t.Helper()
	if _, err := f.w.RunOnce(context.Background()); err != nil {
		f.t.Fatalf("RunOnce: %v", err)
	}
}

func (f *agLaunchFixture) wantStamps(want ...string) {
	f.t.Helper()
	if !reflect.DeepEqual(f.deps.stamps, want) {
		f.t.Fatalf("stamps = %q, want %q", f.deps.stamps, want)
	}
}

// agInvokes is one model step calling invoke_subagent once per args JSON.
func agInvokes(args ...string) string {
	calls := make([]string, len(args))
	for i, a := range args {
		calls[i] = `{"name":"invoke_subagent","args":` + a + `}`
	}
	return `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","created_at":"2026-12-20T21:20:50Z","model":"gemini-4-neon-medium","tool_calls":[` + strings.Join(calls, ",") + `]}` + "\n"
}

func agKeyedInvoke(key string) string {
	return `{"Prompt":"\"Role: fixer\\nKey: ` + key + `\""}`
}

func agCreatedLine(convID string) string {
	return `{"step_index":2,"source":"MODEL","type":"GENERIC","created_at":"2026-12-20T21:20:56Z","content":"Created the following subagent:\n{\n  \"conversationId\": \"` + convID + `\"\n}"}` + "\n"
}

const (
	agChildA = "1a4a3dee-fecb-42a2-9f8a-874a8291e6a0"
	agChildB = "9ed45e36-6795-408f-b2ab-a41c4c8f015f"
)

// A "Created" line read in a later batch than its invoke, with the child
// transcripts written only after that read, still launches each child
// with its own key -- B created first, so a first-in-first-out pairing
// would swap them.
func TestAntigravityLaunchWaitsForChildTranscriptAcrossBatches(t *testing.T) {
	t.Parallel()
	f := newAgLaunchFixture(t)
	invokes := agInvokes(agKeyedInvoke("panel-fix-0-2"), agKeyedInvoke("panel-fix-0-3"))
	f.write(agParentID, invokes)
	f.run()
	f.write(agParentID, invokes+agCreatedLine(agChildB)+agCreatedLine(agChildA))
	f.run()
	f.wantStamps()
	f.clock = f.clock.Add(5 * time.Second)
	f.child(agChildA, `Role: fixer\nKey: panel-fix-0-2\nWorktree: /tmp/x`)
	f.child(agChildB, `Role: fixer\nKey: panel-fix-0-3\nWorktree: /tmp/x`)
	f.run()
	f.wantStamps("panel-fix-0-3="+agChildB, "panel-fix-0-2="+agChildA)
	f.run()
	f.wantStamps("panel-fix-0-3="+agChildB, "panel-fix-0-2="+agChildA)
}

// Parallel creates with one child transcript not yet written neither swap
// nor duplicate keys: the readable child launches, the other waits for
// its own transcript.
func TestAntigravityLaunchWithOneChildMissingKeepsKeys(t *testing.T) {
	t.Parallel()
	f := newAgLaunchFixture(t)
	f.child(agChildB, `Role: fixer\nKey: panel-fix-0-3`)
	f.write(agParentID, agInvokes(agKeyedInvoke("panel-fix-0-2"), agKeyedInvoke("panel-fix-0-3"))+agCreatedLine(agChildA)+agCreatedLine(agChildB))
	f.run()
	f.wantStamps("panel-fix-0-3=" + agChildB)
	f.child(agChildA, `Role: fixer\nKey: panel-fix-0-2`)
	f.run()
	f.wantStamps("panel-fix-0-3="+agChildB, "panel-fix-0-2="+agChildA)
}

// A child whose prompt names no Key line waits agLaunchWait, then takes
// the oldest invoke no prompt keyed -- never a prompt-keyed one, which
// belongs to the child that opens with it.
func TestAntigravityKeylessChildFallsBackAfterTheWait(t *testing.T) {
	t.Parallel()
	f := newAgLaunchFixture(t)
	f.child(agChildB, `Role: explorer\nInvestigate`)
	f.write(agParentID, agInvokes(agKeyedInvoke("panel-fix-0-2"), `{"Role":"\"explore-2 gymie items\"","Prompt":"\"Role: explorer\\nInvestigate\""}`)+
		agCreatedLine(agChildB))
	f.run()
	f.clock = f.clock.Add(harvest.AgLaunchWaitForTest - time.Second)
	f.run()
	f.wantStamps()
	f.clock = f.clock.Add(time.Second)
	f.run()
	f.wantStamps("explore-2=" + agChildB)
}

// A first line longer than the read cap still names its key.
func TestAntigravityLaunchKeyFromAnOversizedFirstLine(t *testing.T) {
	t.Parallel()
	f := newAgLaunchFixture(t)
	f.child(agChildA, `Role: fixer\nKey: panel-fix-0-2\n`+strings.Repeat("x", 300<<10))
	f.write(agParentID, agInvokes(agKeyedInvoke("panel-fix-0-2"))+agCreatedLine(agChildA))
	f.run()
	f.wantStamps("panel-fix-0-2=" + agChildA)
}
