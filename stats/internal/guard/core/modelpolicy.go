package core

import (
	"encoding/json"
	"fmt"
	"strings"
)

// The allowed pairs as mechanics: PolicyTable reads them, for pair-judge.

// PolicyRow is a role's base pairs, the ones pair-judge picks from, and its opt-in pairs, which
// only an operator's `Pair:` line selects.
type PolicyRow struct {
	Pairs []string
	OptIn []string
}

// policyWire is one role of `flow policy get`.
type policyWire struct {
	Base  []string `json:"base"`
	OptIn []string `json:"optin"`
}

// PolicyTable reads every role's pairs through `flow policy get` -- flowd's
// store, or the CLI's last-good cache when flowd is down (decision
// policy-cache) -- as one row per role, its base pairs. No answer at all is an error naming flowd and the cache.
func PolicyTable(env Env) (map[string][]PolicyRow, error) {
	out, errb, rc := Flow(env, false, "policy", "get")
	var wire map[string]policyWire
	if rc != 0 || json.Unmarshal(out, &wire) != nil {
		return nil, fmt.Errorf("no allowed pairs: `flow policy get` exit %d — flowd unreachable and no policy cache: %s", rc, strings.TrimSpace(string(errb)))
	}
	rows := map[string][]PolicyRow{}
	for role, w := range wire {
		rows[role] = []PolicyRow{{Pairs: w.Base, OptIn: w.OptIn}}
	}
	return rows, nil
}
