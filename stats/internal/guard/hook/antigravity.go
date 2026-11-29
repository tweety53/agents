package hook

import (
	"bytes"
	"encoding/json"
	"io"
)

// isAntigravityPayload reports whether a decoded hook stdin payload came from Antigravity
// (camelCase protojson carrying conversationId, toolCall, or hookEventName) rather than
// Claude Code (snake_case session_id, tool_name, hook_event_name).
func isAntigravityPayload(payload map[string]any) bool {
	if payload == nil {
		return false
	}
	_, hasConv := payload["conversationId"]
	_, hasTool := payload["toolCall"]
	_, hasEvent := payload["hookEventName"]
	return hasConv || hasTool || hasEvent
}

// normalizeAntigravityPayload translates an Antigravity hook payload into the Claude-Code-shaped
// map that every hook body reads, returning the normalized map and the original Antigravity event.
func normalizeAntigravityPayload(p map[string]any) (map[string]any, string) {
	event := strOf(p["hookEventName"])
	out := make(map[string]any, len(p)+6)
	for k, v := range p {
		out[k] = v
	}
	if s := strOf(p["conversationId"]); s != "" {
		out["session_id"] = s
	}
	if s := strOf(p["transcriptPath"]); s != "" {
		out["transcript_path"] = s
	}
	if s := strOf(p["cwd"]); s != "" {
		out["cwd"] = s
	} else if ws, ok := p["workspacePaths"].([]any); ok && len(ws) > 0 {
		if first := strOf(ws[0]); first != "" {
			out["cwd"] = first
		}
	}
	if s := strOf(p["lastUserInput"]); s != "" {
		out["prompt"] = s
	}
	switch event {
	case "PreInvocation":
		out["hook_event_name"] = "UserPromptSubmit"
	case "":
		// leave unset
	default:
		out["hook_event_name"] = event
	}

	if tc, ok := p["toolCall"].(map[string]any); ok {
		args, _ := tc["args"].(map[string]any)
		in := make(map[string]any, len(args)+4)
		for k, v := range args {
			in[k] = v
		}
		switch strOf(tc["name"]) {
		case "run_command":
			out["tool_name"] = "Bash"
			if cmd := strOf(args["CommandLine"]); cmd != "" {
				in["command"] = cmd
			}
		case "edit_file":
			out["tool_name"] = "Edit"
			if path := strOf(args["Path"]); path != "" {
				in["file_path"] = path
			}
		case "write_file":
			out["tool_name"] = "Write"
			if path := strOf(args["Path"]); path != "" {
				in["file_path"] = path
			}
		case "read_file":
			out["tool_name"] = "Read"
			if path := strOf(args["Path"]); path != "" {
				in["file_path"] = path
			}
		case "invoke_subagent":
			out["tool_name"] = "Agent"
			if prompt := strOf(args["Prompt"]); prompt != "" {
				in["prompt"] = prompt
			}
			if model := strOf(args["Model"]); model != "" {
				in["model"] = model
			}
			if role := strOf(args["Role"]); role != "" {
				in["description"] = role
			}
			if typ := strOf(args["TypeName"]); typ != "" {
				in["subagent_type"] = typ
			}
		default:
			if name := strOf(tc["name"]); name != "" {
				out["tool_name"] = name
			}
		}
		out["tool_input"] = in
	}
	return out, event
}

// writeAntigravityOutput translates a hook's Claude-Code JSON stdout into the JSON contract
// Antigravity expects for event.
func writeAntigravityOutput(event string, raw []byte, stdout io.Writer) {
	var decoded map[string]any
	if len(bytes.TrimSpace(raw)) > 0 {
		_ = json.Unmarshal(raw, &decoded)
	}
	hso, _ := decoded["hookSpecificOutput"].(map[string]any)

	var resp map[string]any
	switch event {
	case "PreToolUse":
		if strOf(hso["permissionDecision"]) == "deny" {
			resp = map[string]any{
				"decision": "deny",
				"reason":   strOf(hso["permissionDecisionReason"]),
			}
		} else {
			resp = map[string]any{"decision": "allow"}
		}
	case "PreInvocation":
		ctx := strOf(hso["additionalContext"])
		if ctx == "" {
			ctx = strOf(decoded["additionalContext"])
		}
		if ctx != "" {
			resp = map[string]any{
				"injectSteps": []any{
					map[string]any{
						"systemMessage": map[string]any{"systemMessage": ctx},
					},
				},
			}
		} else {
			resp = map[string]any{}
		}
	case "Stop":
		if strOf(decoded["decision"]) == "block" {
			resp = map[string]any{
				"decision": "continue",
				"reason":   strOf(decoded["reason"]),
			}
		} else {
			resp = map[string]any{}
		}
	default:
		resp = map[string]any{}
	}
	_, _ = io.WriteString(stdout, hookJSON(resp))
}
