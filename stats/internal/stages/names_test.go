package stages_test

import (
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/stages"
)

// TestTableKeysAreUnique guards stages.Table's own internal consistency: a
// hand-authored duplicate key would merge two stages in every statistic,
// silently, so it must fail loudly here.
func TestTableKeysAreUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range stages.Table {
		if seen[s.Key] {
			t.Errorf("duplicate stage key %q in stages.Table", s.Key)
		}
		seen[s.Key] = true
	}
}

// stageKeyRE is the naming convention every documented stage key must
// follow: lowercase, dotted once (namespace.stage), hyphen-separated
// within each segment. A key that does not match this shape is not
// self-describing in a shell invocation or a dashboard's group-by, which
// is the entire reason keys exist rather than numeric ids (design.md,
// "Numeric ids. Stable and unreadable.").
var stageKeyRE = regexp.MustCompile(`^[a-z][a-z-]*\.[a-z][a-z0-9-]*$`)

// maxPlausibleKeyLen is the guidance's own bound ("under ~30 characters")
// plus a few characters of headroom for a legitimately long two-word
// stage segment -- not a bound anyone should need to approach in practice.
const maxPlausibleKeyLen = 32

// TestStageKeysFollowNamingConvention pins the key shape the guidance
// prescribes: lowercase, dotted, hyphen-separated, namespaced by the
// command that defines the stage, and short.
func TestStageKeysFollowNamingConvention(t *testing.T) {
	for _, s := range stages.Table {
		if !stageKeyRE.MatchString(s.Key) {
			t.Errorf("stage key %q does not match %s (lowercase, dotted, hyphen-separated)", s.Key, stageKeyRE)
		}
		if len(s.Key) > maxPlausibleKeyLen {
			t.Errorf("stage key %q is %d characters, want at most %d", s.Key, len(s.Key), maxPlausibleKeyLen)
		}
	}
}

// maxPlausibleStageNameLen bounds a documented stage's Name. It is picked
// from the longest legitimate name in stages.Table (62 characters, "Ask
// planning effort, models & panel roster (creating run only)") plus
// generous headroom for reasonable rewording -- not from any inherent
// limit on prose. This guards against the specific defect this task
// exists to fix: a stage "name" that is really a 400-character sentence
// describing an entire command's run, which is what let the pipeline's
// former composite command record one giant "stage" per invocation
// instead of several real ones
// (tasks.md, "Step 4: The test that would catch the next one"). A name
// anywhere near this bound is a description standing in for a stage list,
// not a stage name, whichever command it was written for.
const maxPlausibleStageNameLen = 90

// TestNoDocumentedStageNameIsImplausiblyLong is the guard tasks.md's step 4
// asks for: no documented stage's Name may be long enough to plausibly be
// a sentence describing a whole command rather than one discrete stage.
func TestNoDocumentedStageNameIsImplausiblyLong(t *testing.T) {
	for _, s := range stages.Table {
		if n := len(s.Name); n > maxPlausibleStageNameLen {
			t.Errorf("stage %q: name is %d characters (%q), want at most %d -- "+
				"a name this long is a command description standing in for a stage, not a stage name",
				s.Key, n, s.Name, maxPlausibleStageNameLen)
		}
	}
}

// TestRetiredStageKeyIsRejected pins that the pre-phase keys take no new
// mark: the seven phase marks replaced them.
func TestRetiredStageKeyIsRejected(t *testing.T) {
	for _, key := range []string{"flow.sdd-tdd", "flow.run-instructions", "flow.write-finished", "flow.document-fix", "flow.visual-verify", "flow.pipeline-fix"} {
		if err := stages.Validate(stages.Flow, key); err == nil {
			t.Errorf("Validate(/flow, %s): got nil, want a rejection", key)
		}
	}
}

// TestRetiredPushArchiveKeyIsRejected pins that flow.push-archive, renamed to
// flow.refresh-main-checkout when run 2 became the cleanup run, takes no new
// mark: a skill copy still citing the old key is refused rather than splitting
// the stage's history across two keys. Marks already stored under it are only
// read back as raw keys, which no validation touches.
func TestRetiredPushArchiveKeyIsRejected(t *testing.T) {
	for _, cmd := range []stages.Command{stages.Flow, stages.FlowInteractive} {
		if err := stages.Validate(cmd, "flow.push-archive"); err == nil {
			t.Errorf("Validate(%s, flow.push-archive): got nil, want a rejection", cmd)
		}
		if err := stages.Validate(cmd, "flow.cleanup"); err != nil {
			t.Errorf("Validate(%s, flow.cleanup): %v", cmd, err)
		}
	}
}

// TestUndocumentedStageKeyIsRejected pins Validate's rejection of a key
// absent from the documented table, and that the rejection names the
// documented alternatives -- exactly what the CLI needs to report a useful
// error instead of a bare "invalid".
func TestUndocumentedStageKeyIsRejected(t *testing.T) {
	err := stages.Validate(stages.Flow, "flow.a-key-nobody-documented")
	if err == nil {
		t.Fatal("Validate: got nil error for an undocumented stage key, want a rejection")
	}
	msg := err.Error()
	if !strings.Contains(msg, "flow.a-key-nobody-documented") {
		t.Errorf("error %q does not name the rejected key", msg)
	}
	for _, s := range stages.Table {
		if !stages.Valid(stages.Flow, s.Key) {
			continue
		}
		if !strings.Contains(msg, s.Key) {
			t.Errorf("error %q does not name documented alternative %q", msg, s.Key)
		}
	}

	var unknown *stages.ErrUnknownStage
	if !asErrUnknownStage(err, &unknown) {
		t.Fatalf("Validate's error is not an *ErrUnknownStage: %v (%T)", err, err)
	}
	if unknown.Command != stages.Flow || unknown.Stage != "flow.a-key-nobody-documented" {
		t.Errorf("ErrUnknownStage = %+v, want Command=%s Stage=%q", unknown, stages.Flow, "flow.a-key-nobody-documented")
	}
}

func asErrUnknownStage(err error, target **stages.ErrUnknownStage) bool {
	e, ok := err.(*stages.ErrUnknownStage)
	if !ok {
		return false
	}
	*target = e
	return true
}

// TestValidStageKeyIsAccepted breaks the opposite direction: a key taken
// verbatim from stages.Table must be accepted for every command it lists,
// or Validate would reject every legitimate mark and the CLI could never
// mark a stage at all.
func TestValidStageKeyIsAccepted(t *testing.T) {
	for _, s := range stages.Table {
		for _, cmd := range s.Commands {
			if err := stages.Validate(cmd, s.Key); err != nil {
				t.Errorf("Validate(%s, %q) = %v, want nil", cmd, s.Key, err)
			}
		}
	}
}

// TestStageKeyIsRejectedForTheWrongCommand pins that a key documented for
// one command is not silently valid for another -- Valid must key on
// (command, key) together, not merely check key against the table as a
// whole.
func TestStageKeyIsRejectedForTheWrongCommand(t *testing.T) {
	// "flow.plan" is documented for /flow -- never for the read-only
	// /flow-status, which marks no stages at all.
	if stages.Valid(stages.Command("/flow-status"), "flow.plan") {
		t.Error(`Valid("/flow-status", "flow.plan") = true, want false -- that key is not documented for /flow-status`)
	}
	if !stages.Valid(stages.Flow, "flow.plan") {
		t.Error(`Valid(Flow, "flow.plan") = false, want true`)
	}
}

// TestFlowStatusHasNoDocumentedStages pins that /flow-status -- which
// README.md documents as read-only, marking nothing -- validates no key at
// all.
func TestFlowStatusHasNoDocumentedStages(t *testing.T) {
	for _, s := range stages.Table {
		for _, c := range s.Commands {
			if c == "/flow-status" {
				t.Errorf("stage %q lists /flow-status in Commands, want none -- it is read-only and marks no stages", s.Key)
			}
		}
	}
	if err := stages.Validate("/flow-status", "flow.kickoff"); err == nil {
		t.Error("Validate(/flow-status, ...) = nil, want a rejection naming that the command has no documented stages")
	}
}

// TestNameLooksUpDocumentedKey pins Name's two outcomes: a documented key
// returns its README-declared name and true; an undocumented one returns
// the zero value and false, rather than panicking or returning a
// misleadingly-present empty name.
func TestNameLooksUpDocumentedKey(t *testing.T) {
	got, ok := stages.Name("flow.review")
	if !ok {
		t.Fatal(`Name("flow.review") ok = false, want true`)
	}
	if got != "Review" {
		t.Errorf(`Name("flow.review") = %q, want "Review"`, got)
	}

	if _, ok := stages.Name("flow.a-key-nobody-documented"); ok {
		t.Error("Name: ok = true for an undocumented key, want false")
	}
}

// interactiveSkillPath locates flow-interactive's SKILL.md relative to this
// package, at the same depth as readmePath above.
const interactiveSkillPath = "../../../skills/flow-interactive/SKILL.md"

var flowStageKeyRe = regexp.MustCompile(`\bflow\.[a-z-]+\b`)

// TestFlowInteractiveSkillKeysAreValid pins every `flow.*` stage key named in
// skills/flow-interactive/SKILL.md to stages.FlowInteractive's vocabulary.
func TestFlowInteractiveSkillKeysAreValid(t *testing.T) {
	data, err := os.ReadFile(interactiveSkillPath)
	if err != nil {
		t.Fatalf("read %s: %v", interactiveSkillPath, err)
	}
	seen := map[string]bool{}
	for _, key := range flowStageKeyRe.FindAllString(string(data), -1) {
		if seen[key] {
			continue
		}
		seen[key] = true
		if err := stages.Validate(stages.FlowInteractive, key); err != nil {
			t.Errorf("%s names %s: %v", interactiveSkillPath, key, err)
		}
	}
	if len(seen) == 0 {
		t.Fatalf("%s matched no flow.* stage keys", interactiveSkillPath)
	}
}

// TestFlowInteractiveStageKeys pins /flow-interactive to the six flow.*
// keys it uses, in Table order, and to nothing else.
func TestFlowInteractiveStageKeys(t *testing.T) {
	want := []string{
		"flow.plan", "flow.implement", "flow.verify", "flow.land", "flow.self-review", "flow.cleanup",
	}
	if got := stages.ForCommand(stages.FlowInteractive); !reflect.DeepEqual(got, want) {
		t.Errorf("ForCommand(/flow-interactive) = %v, want %v", got, want)
	}
	if stages.Valid(stages.FlowInteractive, "flow.review") {
		t.Error("flow.review must not be valid for /flow-interactive")
	}
}

// TestSyntheticChangeUpdatedByIsPinnedToTheStoredLiteral spells the literal out
// on purpose: the value is already stored in changes.updated_by, so renaming it
// without migrating those rows makes existing synthetic rows undetectable.
func TestSyntheticChangeUpdatedByIsPinnedToTheStoredLiteral(t *testing.T) {
	const storedLiteral = "flow stage begin (synthetic)"
	if stages.SyntheticChangeUpdatedBy != storedLiteral {
		t.Fatalf("SyntheticChangeUpdatedBy = %q, want %q; migrate changes.updated_by before moving it", stages.SyntheticChangeUpdatedBy, storedLiteral)
	}
}

// TestForCommandKeepsTableOrder pins that ForCommand lists a command's
// stages in Table order and leaves out the stages it never runs.
func TestForCommandKeepsTableOrder(t *testing.T) {
	keys := stages.ForCommand(stages.Flow)
	if len(keys) == 0 || keys[0] != "flow.plan" {
		t.Fatalf("stages.ForCommand(/flow) = %v, want flow.plan first", keys)
	}
	if i, j := slices.Index(keys, "flow.implement"), slices.Index(keys, "flow.review"); i < 0 || j < 0 || i > j {
		t.Errorf("stages.ForCommand(/flow) = %v, want flow.implement before flow.review", keys)
	}
	if stages.ForCommand("nope") == nil || len(stages.ForCommand("nope")) != 0 {
		t.Errorf("stages.ForCommand(unknown) = %v, want empty", stages.ForCommand("nope"))
	}
}
