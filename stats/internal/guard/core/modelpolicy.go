package core

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tweety53/agents/stats/internal/modelpolicy"
)

// The allowed pairs as mechanics: PolicyTable reads them, for pair-judge.

// PolicyFile names the roles and their prose; the pairs are flowd's.
const PolicyFile = modelpolicy.File

// mpOperatorMarker is the line an opt-in dispatch of role carries.
func mpOperatorMarker(role string) string { return "Operator pair: " + role }

// PolicyRow is one admission rule of a role: Pairs admitted when Marker is
// "" or a whole prompt line, and -- Grant set -- the dispatch's change holds
// an operator grant for the role.
type PolicyRow struct {
	Pairs  []string
	Marker string
	Grant  bool
}

// policyWire is one role of `flow policy get`.
type policyWire struct {
	Base  []string `json:"base"`
	Optin []string `json:"optin"`
}

// PolicyTable reads every role's pairs through `flow policy get` -- flowd's
// store, or the CLI's last-good cache when flowd is down (decision
// policy-cache) -- as rows: the base row first (unmarked), then the opt-in row (marker `Operator pair: <role>`, needing a
// grant). No answer at all is an error naming flowd and the cache.
func PolicyTable(env Env) (map[string][]PolicyRow, error) {
	out, errb, rc := Flow(env, false, "policy", "get")
	var wire map[string]policyWire
	if rc != 0 || json.Unmarshal(out, &wire) != nil {
		return nil, fmt.Errorf("no allowed pairs: `flow policy get` exit %d — flowd unreachable and no policy cache: %s", rc, strings.TrimSpace(string(errb)))
	}
	rows := map[string][]PolicyRow{}
	for role, w := range wire {
		rs := []PolicyRow{{Pairs: w.Base}}
		if len(w.Optin) > 0 {
			rs = append(rs, PolicyRow{Pairs: w.Optin, Marker: mpOperatorMarker(role), Grant: true})
		}
		rows[role] = rs
	}
	return rows, nil
}
