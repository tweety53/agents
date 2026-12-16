package records_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/records"
)

// TestDispatchEndTokenReportMarshalsAllFourKeys pins the wire shape a
// caller-reported token report takes: all four keys ride the body even
// when a reported figure is zero -- an explicit zero is a real figure, the
// same rule render.go's tokenLine applies on the way out -- and an end
// carrying no report writes no `tokens` key at all.
func TestDispatchEndTokenReportMarshalsAllFourKeys(t *testing.T) {
	body, err := json.Marshal(records.DispatchEnd{
		SessionToken: "ff-kan525",
		Key:          "inline-implementer",
		Tokens:       &records.TokenReport{},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var sent map[string]any
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatalf("decode: %v", err)
	}
	tokens, ok := sent["tokens"].(map[string]any)
	if !ok {
		t.Fatalf("tokens = %v, want an object", sent["tokens"])
	}
	for _, k := range []string{"input", "output", "cache_read", "cache_creation"} {
		if v, ok := tokens[k]; !ok {
			t.Errorf("tokens key %q absent -- a reported zero is a reported figure, never an omitted one", k)
		} else if v != float64(0) {
			t.Errorf("tokens[%q] = %v, want 0", k, v)
		}
	}

	plain, err := json.Marshal(records.DispatchEnd{SessionToken: "ff-kan525", Key: "inline-implementer"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if bytes.Contains(plain, []byte(`"tokens"`)) {
		t.Errorf("a report-less end marshalled a tokens key: %s", plain)
	}
}

// TestRunHasRowsSeesEveryRowKind pins the row set: a run holding only
// passes is a run with rows — a panel-bearing record
// the self-review bundle must render rather than report skipped.
func TestRunHasRowsSeesEveryRowKind(t *testing.T) {
	if (records.Run{}).HasRows() {
		t.Error("an empty run has no rows")
	}
	for name, run := range map[string]records.Run{
		"dispatches": {Dispatches: []records.Dispatch{{Seq: 1}}},
		"findings":   {Findings: []records.Finding{{Ref: "F1"}}},
		"passes":     {Passes: []records.Pass{{Note: "roster: full"}}},
	} {
		if !run.HasRows() {
			t.Errorf("a %s-only run has rows; HasRows said otherwise", name)
		}
	}
}

// TestCostReasonPrecedence pins the one precedence the cost status, the
// render and the dashboard share: tokens outrank a stamp, a stamp outranks
// `not measured`, and the ledger's token line agrees on it.
func TestCostReasonPrecedence(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, bag, want, line string
	}{
		{"tokens outrank a stamp", `{"tokens":{"main":{"input":1}},"unattributed":{"reason":"session never bound"}}`, "", "input 1"},
		{"stamped reason", `{"unattributed":{"reason":"settle candidates overflowed"}}`, "settle candidates overflowed", "cost unattributed — settle candidates overflowed"},
		{"neither", `{}`, "not measured", "not measured"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := records.Dispatch{Seq: 1, Role: "implementer", Model: "opus", Metrics: json.RawMessage(tc.bag)}
			if got := records.CostReason(d); got != tc.want {
				t.Errorf("CostReason = %q, want %q", got, tc.want)
			}
			if out := records.RenderLedger(records.Run{Change: "demo", Dispatches: []records.Dispatch{d}}); !bytes.Contains([]byte(out), []byte("- Tokens: "+tc.line)) {
				t.Errorf("ledger token line lacks %q:\n%s", tc.line, out)
			}
		})
	}
}

func TestClassFoldsRolesTableRolesToTheCoarseClass(t *testing.T) {
	for role, want := range map[string]string{
		"visual-verifier": "visual-verifier", "panel-reviewer": "reviewer", "panel-rerun": "reviewer",
		"self-review-pass": "reviewer", "fixer": "panel-fix", "designer": "planner",
		"operator-asked": "implementer", "explorer": "explorer", "decider": "decider",
	} {
		if got := records.Class(role); got != want {
			t.Errorf("Class(%q) = %q, want %q", role, got, want)
		}
	}
}

func TestClassRolesListsEveryRoleOfTheClass(t *testing.T) {
	for class, want := range map[string]string{
		"reviewer":    "panel-rerun,panel-reviewer,reviewer,self-review-pass",
		"implementer": "implementer,operator-asked",
		"panel-fix":   "fixer,panel-fix",
		"fixer":       "",
		"explorer":    "explorer",
	} {
		if got := strings.Join(records.ClassRoles(class), ","); got != want {
			t.Errorf("ClassRoles(%q) = %q, want %q", class, got, want)
		}
	}
}

func TestCanonicalSlotNormalisesRawSlots(t *testing.T) {
	for raw, want := range map[string]string{
		"agents-Code Review 0123456789abcdef0": "code-review",
		"gymie-codereview":                     "code-review-low",
		"--Visual_Verification--":              "visual-verify",
		"primary+security":                     "primary+security",
		"":                                     "",
	} {
		if got := records.CanonicalSlot(raw); got != want {
			t.Errorf("CanonicalSlot(%q) = %q, want %q", raw, got, want)
		}
	}
}
