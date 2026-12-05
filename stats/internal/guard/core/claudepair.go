package core

import "regexp"

var claudePairShape = regexp.MustCompile(`^([^/]+)/(?:([A-Za-z-]+)@|([a-z-]*-))(low|medium|high|xhigh|max)$`)

// ClaudePair is a Claude Code allowed pair as the Agent call's fields: `<model>/<type>@<effort>`
// takes subagent_type <type> with `effort` passed, `<model>/<prefix>-<effort>` (flow-low) takes
// subagent_type `<prefix>-<effort>`, which fixes the effort itself (fixed). ok is false for any
// other shape, another harness's (`agy/*`) included.
func ClaudePair(pair string) (model, typ, effort string, fixed, ok bool) {
	m := claudePairShape.FindStringSubmatch(pair)
	if m == nil || m[1] == "agy" {
		return "", "", "", false, false
	}
	if m[2] != "" {
		return m[1], m[2], m[4], false, true
	}
	return m[1], m[3] + m[4], m[4], true, true
}
