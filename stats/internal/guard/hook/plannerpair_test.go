package hook

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

func TestCheckPlannerPair(t *testing.T) {
	t.Parallel()
	const policyJSON = `{"planner":{"base":["opus/flow-planner@medium","opus/flow-planner@high"],"optin":["fable/flow-planner@high"]}}`
	bin := t.TempDir()
	flowBin := filepath.Join(bin, "flow")
	script := "#!/bin/sh\nif [ \"$1\" = \"policy\" ] && [ \"$2\" = \"get\" ]; then printf '%s' '" + policyJSON + "'; exit 0; fi\nexit 1\n"
	if err := os.WriteFile(flowBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	writeTranscript := func(t *testing.T, lines string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "transcript.jsonl")
		if err := os.WriteFile(p, []byte(lines), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	run := func(t *testing.T, payload map[string]any) string {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		var out, errb bytes.Buffer
		env := core.Env{
			Dir:   t.TempDir(),
			Stdin: bytes.NewReader(raw),
			Getenv: func(k string) string {
				if k == "PATH" {
					return bin + string(os.PathListSeparator) + os.Getenv("PATH")
				}
				return os.Getenv(k)
			},
		}
		if rc := core.Registry["hook"]([]string{"block-unsafe-commands"}, env, &out, &errb); rc != 0 {
			t.Fatalf("rc = %d, stderr = %q", rc, errb.String())
		}
		return out.String()
	}

	planCmd := "flow stage begin -command '/flow' -stage flow.plan demo"

	t.Run("matching base pair passes", func(t *testing.T) {
		tp := writeTranscript(t, `{"type":"assistant","effort":"medium","message":{"model":"claude-opus-4-6"}}`+"\n")
		out := run(t, map[string]any{
			"tool_name":       "Bash",
			"tool_input":      map[string]any{"command": planCmd},
			"transcript_path": tp,
		})
		if out != "" {
			t.Errorf("got denial %q, want allow", out)
		}
	})

	t.Run("matching opt-in pair passes", func(t *testing.T) {
		tp := writeTranscript(t, `{"type":"assistant","effort":"high","message":{"model":"claude-fable-1"}}`+"\n")
		out := run(t, map[string]any{
			"tool_name":       "Bash",
			"tool_input":      map[string]any{"command": planCmd},
			"transcript_path": tp,
		})
		if out != "" {
			t.Errorf("got denial %q, want allow", out)
		}
	})

	t.Run("mismatching model denies with warning", func(t *testing.T) {
		tp := writeTranscript(t, `{"type":"assistant","effort":"medium","message":{"model":"claude-sonnet-4-5"}}`+"\n")
		out := run(t, map[string]any{
			"tool_name":       "Bash",
			"tool_input":      map[string]any{"command": planCmd},
			"transcript_path": tp,
		})
		if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "Planner pair mismatch") || !strings.Contains(out, "opus/flow-planner@medium") {
			t.Errorf("got %q, want deny naming Planner pair mismatch and allowed pairs", out)
		}
	})

	t.Run("mismatching effort denies with warning", func(t *testing.T) {
		tp := writeTranscript(t, `{"type":"assistant","effort":"low","message":{"model":"claude-opus-4-6"}}`+"\n")
		out := run(t, map[string]any{
			"tool_name":       "Bash",
			"tool_input":      map[string]any{"command": planCmd},
			"transcript_path": tp,
		})
		if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "effort: low") {
			t.Errorf("got %q, want deny naming effort: low", out)
		}
	})

	t.Run("sidechain turns are ignored in favor of main thread", func(t *testing.T) {
		tp := writeTranscript(t,
			`{"type":"assistant","effort":"medium","message":{"model":"claude-opus-4-6"}}`+"\n"+
				`{"type":"assistant","isSidechain":true,"effort":"low","message":{"model":"claude-haiku-4-5"}}`+"\n",
		)
		out := run(t, map[string]any{
			"tool_name":       "Bash",
			"tool_input":      map[string]any{"command": planCmd},
			"transcript_path": tp,
		})
		if out != "" {
			t.Errorf("got denial %q, want allow", out)
		}
	})

	t.Run("subagent call skips main-session check", func(t *testing.T) {
		tp := writeTranscript(t, `{"type":"assistant","effort":"low","message":{"model":"claude-sonnet-4-5"}}`+"\n")
		out := run(t, map[string]any{
			"agent_id":        "a1234567890abcdef",
			"tool_name":       "Bash",
			"tool_input":      map[string]any{"command": planCmd},
			"transcript_path": tp,
		})
		if out != "" {
			t.Errorf("got denial %q, want allow for subagent", out)
		}
	})

	t.Run("non-plan stage is untouched", func(t *testing.T) {
		tp := writeTranscript(t, `{"type":"assistant","effort":"low","message":{"model":"claude-sonnet-4-5"}}`+"\n")
		out := run(t, map[string]any{
			"tool_name":       "Bash",
			"tool_input":      map[string]any{"command": "flow stage begin -command '/flow' -stage flow.implement demo"},
			"transcript_path": tp,
		})
		if out != "" {
			t.Errorf("got denial %q, want allow for non-plan stage", out)
		}
	})

	t.Run("flow-interactive's flow.plan is no planning", func(t *testing.T) {
		tp := writeTranscript(t, `{"type":"assistant","effort":"low","message":{"model":"claude-sonnet-4-5"}}`+"\n")
		check := func(cmd string) string {
			return run(t, map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": cmd}, "transcript_path": tp})
		}
		for _, cmd := range []string{
			"flow stage begin -command '/flow-interactive' -stage flow.plan -request 1 demo",
			"flow stage begin -stage flow.plan -command=/flow-interactive demo",
		} {
			if out := check(cmd); out != "" {
				t.Errorf("%s: got denial %q, want allow", cmd, out)
			}
		}
		// A /flow planning mark in the same call is still checked.
		cmd := "flow stage begin -command '/flow-interactive' -stage flow.plan a; " + planCmd
		if check(cmd) == "" {
			t.Errorf("%s: got allow, want denial", cmd)
		}
	})

	t.Run("antigravity payload denies mismatch in antigravity format", func(t *testing.T) {
		tp := writeTranscript(t, `{"model":"gemini-4-neon-medium"}`+"\n")
		out := run(t, map[string]any{
			"conversationId": "c1",
			"hookEventName":  "PreToolUse",
			"transcriptPath": tp,
			"toolCall": map[string]any{
				"name": "run_command",
				"args": map[string]any{"CommandLine": planCmd},
			},
		})
		if !strings.Contains(out, `"decision":"deny"`) || !strings.Contains(out, "gemini-4-neon (effort: medium)") {
			t.Errorf("got %q, want antigravity deny for gemini-4-neon (effort: medium)", out)
		}
	})
}
