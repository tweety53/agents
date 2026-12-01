package visual

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard draft-departures — draft the sidecar `# departure` lines for a
// measure manifest's flagged rows, one line per row, never a span wider than
// it (kan-1163 self-review, #2500).
//
// Usage: flow-guard draft-departures <manifest> <cause>...
//
// <manifest> is a `visual-verify-pass measure` manifest
// (.superpowers/sdd/visual-manifest-<key>.json). For each pair, every flagged
// over row (its top read from the pair's matrix_file row it indexes) and every
// flagged band and seam (its frame-side top, else its capture-side one) is
// grouped by (frame, top), and each group prints
//
//	# departure <frame id> <top>-<top> <property>[,<property>…] <cause>
//
// its properties the union of the keys its entries are flagged on
// (vvmFlaggedKeys at tolerance 0, so a band names every leaf that moved),
// sorted by frame, then top. <cause> is the remaining arguments joined by one
// space and must be one of measure's closed set (vvmCauses); under `font` only
// the rows flagged on `ink.width` alone are drafted. Rows measure already set aside and
// `unmeasurable` rows are not drafted. The fixer pastes the lines it means to
// declare into the `<spec>.mockups` sidecar; measure refuses a span covering
// an unflagged row (vvmSetAside), so a hand-widened span stops working.
//
// Exit 0 with the lines (none when nothing is flagged); 2 on a usage error —
// a cause outside the closed set included — an unreadable or unparsable manifest — stdout empty, the cause on stderr.
func init() {
	core.Registry["draft-departures"] = draftDepartures
}

func draftDepartures(args []string, env core.Env, stdout, stderr io.Writer) int {
	const prog = "draft-departures"
	if len(args) < 2 {
		fmt.Fprintf(stderr, "%s: usage: flow-guard draft-departures <manifest> <cause>...\n", prog)
		core.Reason(env, "usage")
		return 2
	}
	cause := strings.Join(strings.Fields(strings.Join(args[1:], " ")), " ")
	if why := vvmCauseRefusal(cause, []string{"ink.width"}); why != "" {
		fmt.Fprintf(stderr, "%s: %s\n", prog, why)
		core.Reason(env, "cause-outside-closed-set")
		return 2
	}
	b, err := os.ReadFile(core.Abs(env, args[0]))
	var m ManifestOut
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: cannot read manifest %s: %v\n", prog, args[0], err)
		core.Reason(env, "unreadable-manifest")
		return 2
	}
	type row struct {
		frame string
		top   float64
	}
	keys := map[row][]string{}
	add := func(frame string, e map[string]any) {
		if y, ok := vvmTop(e); ok {
			r := row{frame, y}
			for _, k := range vvmFlaggedKeys(e, 0) {
				if !slices.Contains(keys[r], k) {
					keys[r] = append(keys[r], k)
				}
			}
		}
	}
	for _, p := range m.Pairs {
		var matrix []map[string]any
		if len(p.Over) > 0 {
			mb, err := os.ReadFile(core.Abs(env, p.MatrixFile))
			var mx struct {
				Matrix []map[string]any `json:"matrix"`
			}
			if err == nil {
				err = json.Unmarshal(mb, &mx)
			}
			if err != nil {
				fmt.Fprintf(stderr, "%s: cannot read matrix %s of frame %s: %v\n", prog, p.MatrixFile, p.Frame, err)
				core.Reason(env, "unreadable-matrix")
				return 2
			}
			matrix = mx.Matrix
		}
		for _, o := range p.Over {
			e, _ := o.(map[string]any)
			if mr := vvmOverRow(matrix, e); mr != nil {
				// The over row's keys, at the top of the matrix row it indexes.
				merged := map[string]any{"keys": e["keys"], "status": e["status"]}
				for _, side := range []string{"a", "b"} {
					if box, ok := mr[side]; ok {
						merged[side] = box
					}
				}
				add(p.Frame, merged)
			}
		}
		for _, list := range [][]any{p.Bands, p.Seams} {
			for _, o := range list {
				if e, ok := o.(map[string]any); ok {
					add(p.Frame, e)
				}
			}
		}
	}
	rows := make([]row, 0, len(keys))
	for r := range keys {
		rows = append(rows, r)
	}
	slices.SortFunc(rows, func(a, b row) int { return cmp.Or(cmp.Compare(a.frame, b.frame), cmp.Compare(a.top, b.top)) })
	for _, r := range rows {
		if vvmCauseRefusal(cause, keys[r]) != "" {
			continue
		}
		y := strconv.FormatFloat(r.top, 'f', -1, 64)
		fmt.Fprintf(stdout, "# departure %s %s-%s %s %s\n", r.frame, y, y, strings.Join(keys[r], ","), cause)
	}
	return 0
}
