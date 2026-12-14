package plans

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/modelpolicy"
)

// flow-guard pair-judge <role> <digest-file> — pick one dispatch's {model, effort} from its role's
// base pairs in flowd (`flow policy get`, core.PolicyTable), in row order, an unparseable pair
// dropped; marked and opt-in pairs are never judge candidates, but an operator `Pair:` line can
// select an opt-in pair (source operator).
//
// Prints one line, `<model> <effort> <judge|fallback|single|operator> <reason>`, and saves it, overwriting,
// beside the digest as `<digest less its extension>.pick`, the row's -pair-pick dispatch-tracker
// reads; a failed save is one stderr line and leaves the exit 0.
//
//   - single: one candidate, no model call;
//   - judge: the judge answered `PAIR: <one candidate, verbatim>` and `REASON: <one line>`;
//   - fallback: the first candidate, the reason naming why the judge's answer is unusable;
//   - operator: the digest carries exactly one column-0 `Pair: <model> <effort>` line naming one of
//     the role's opt-in pairs (never a base pair), no model call. Any other Pair line is ignored, the
//     normal pick runs and its reason says so.
//
// The judge is headless `claude -p` (pjClaudeArgv; FLOW_PAIR_JUDGE_CMD replaces the binary) on the
// pair-judge role's first base pair, with no tools, CLAUDE_CODE_DISABLE_AUTO_MEMORY=1 (the
// cwd project's auto-memory index loads despite --setting-sources ""), a 60 s deadline
// (Env.PairJudgeTimeout in tests), its system prompt pjPrompt filled with the role, its Does line
// from model-policy.md under FLOW_GUARD_REPO_ROOT and the candidates, and the digest on stdin: the
// prompt file, followed by the plan summary and tasks.md of the one change in the worktree holding it
// (planContext; none for a /flow-interactive session), cut at 200 KB. Every reason the command ran for ends with its spend, ` (judge <s>s[, $<cost>])`.
//
// FLOW_HEADLESS_API_KEY_FILE, else ~/.config/flow/headless-api-key when it exists, names a file whose
// key the judge child alone gets as ANTHROPIC_API_KEY ("off" disables it); it is never sent to an
// ANTHROPIC_BASE_URL other than api.anthropic.com, and an unreadable or empty file is a fallback.
//
// Exit 0 on the printed line, whatever the judge did. Exit 2, nothing printed: usage, the pair-judge
// role itself (role-not-judged), an unreadable digest, no policy, or a role with no base pair.
func init() {
	core.Registry["pair-judge"] = pairJudge
}

var (
	pjAgyPairShape = regexp.MustCompile(`^agy/(inherit|flash_lite|flash|pro)$`)
	pjSpace        = regexp.MustCompile(`\s+`)
	pjPick         = regexp.MustCompile(`(?m)^PAIR:\s*(\S+)\s*$`)
	pjPairLines    = regexp.MustCompile(`(?m)^Pair:(.*)$`)
	pjWhy          = regexp.MustCompile(`(?m)^REASON:[ \t]*(\S.*)$`)
)

const (
	pjDigestCap    = 204800
	pjTruncated    = "\n[digest truncated at 200 KB]\n"
	pjDefaultLimit = 60 * time.Second
)

// pjCap cuts a judge's stdin at pjDigestCap.
func pjCap(digest []byte) []byte {
	if len(digest) > pjDigestCap {
		return append(digest[:pjDigestCap:pjDigestCap], pjTruncated...)
	}
	return digest
}

// pjPrompt is the judge's system prompt: the role, its Does line, the
// candidates one per line, the signals and the answer format.
const pjPrompt = `You pick the model and effort pair a coding-agent dispatch runs on.

The dispatch's role is %s.%s

The candidates, one per line:
%s
The user message is a digest of the dispatch's work: its prompt, then the change's plan summary and tasks when it has them; judge only the part the prompt names. Weigh what the work is, not how big it looks. Verification-only, documentation, configuration, test-only work, routine single-task implementation, bounded UI/copy/style fixes and first-pass visual verification sit at the cheap end; concurrency, data-model, platform-interop, performance-sensitive work and escalated/multi-round fixes (a prompt carrying broke: or a redo/recommit) sit at the dear end. Counts of tasks, files and lines are hints, never the verdict: a mass rename touches many files and is trivial. The number in a panel-<round>-<slot>, fix-<k>, test-fix-<k> or minor-fix-<k> key or path is a session-wide counter, never how many fix rounds this work has had.

Pick the cheapest candidate that is near-certain to succeed on the first try.

Answer with exactly two lines and nothing else:
PAIR: <one candidate, verbatim>
REASON: <one line>
`

// pjCandidate is one parsed pair.
type pjCandidate struct{ pair, model, effort string }

func (c pjCandidate) line(source, reason string) string {
	return c.model + " " + c.effort + " " + source + " " + strings.TrimSpace(pjSpace.ReplaceAllString(reason, " "))
}

func pjParse(pair string) (pjCandidate, bool) {
	model, _, effort, _, ok := core.ClaudePair(pair)
	if !ok {
		return pjCandidate{}, false
	}
	return pjCandidate{pair, model, effort}, true
}

func pjParseAgy(pair string) (pjCandidate, bool) {
	m := pjAgyPairShape.FindStringSubmatch(pair)
	if m == nil {
		return pjCandidate{}, false
	}
	return pjCandidate{pair, m[1], "default"}, true
}

// pjResolveHarness extracts an optional `--harness <name>` flag (or FLOW_HARNESS env)
// returning ("antigravity" or "claude", remaining positional args, ok).
func pjResolveHarness(args []string, env core.Env) (string, []string, bool) {
	harness := strings.ToLower(strings.TrimSpace(env.Getenv("FLOW_HARNESS")))
	var rest []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--harness" {
			if i+1 >= len(args) {
				return "", nil, false
			}
			harness = strings.ToLower(strings.TrimSpace(args[i+1]))
			i++
			continue
		}
		if v, ok := strings.CutPrefix(args[i], "--harness="); ok {
			harness = strings.ToLower(strings.TrimSpace(v))
			continue
		}
		rest = append(rest, args[i])
	}
	switch harness {
	case "", "claude", "claude-code":
		return "claude", rest, true
	case "antigravity", "agy":
		return "antigravity", rest, true
	default:
		return "", nil, false
	}
}

func pairJudge(args []string, env core.Env, stdout, stderr io.Writer) int {
	harness, pos, ok := pjResolveHarness(args, env)
	if !ok || len(pos) != 2 {
		fmt.Fprintln(stderr, "usage: flow-guard pair-judge [--harness claude|antigravity] <role> <digest-file>")
		core.Reason(env, "usage")
		return 2
	}
	role := pos[0]
	// A stale pick from an earlier run under the key must not outlive this one's refusal.
	if err := os.Remove(strings.TrimSuffix(pos[1], filepath.Ext(pos[1])) + ".pick"); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stderr, "pair-judge: %v\n", err)
	}
	if role == "pair-judge" { // the judge's own pair is never judged: it would pick itself
		fmt.Fprintln(stderr, "pair-judge: the pair-judge role is not judged")
		core.Reason(env, "role-not-judged")
		return 2
	}
	digest, err := os.ReadFile(pos[1])
	if err != nil {
		fmt.Fprintf(stderr, "pair-judge: %v\n", err)
		core.Reason(env, "digest-unreadable")
		return 2
	}
	pairLine := pjPairLines.FindAllSubmatch(digest, -1) // the operator's own text, before the plan is appended
	// The prompt file lives at <worktree>/.flow/sdd/pair-judge/<key>.md.
	wt := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(psAbs(env, pos[1])))))
	if plans, _ := filepath.Glob(filepath.Join(wt, ".flow", "changes", "*", "tasks.md")); len(plans) == 1 {
		digest = append(digest, planContext(filepath.Dir(plans[0]))...)
	}
	digest = pjCap(digest)
	rows, err := core.PolicyTable(env)
	if err != nil {
		fmt.Fprintf(stderr, "pair-judge: %v\n", err)
		core.Reason(env, "policy-unreadable")
		return 2
	}
	cands := pjCandidatesForHarness(rows, role, harness)
	if len(cands) == 0 {
		fmt.Fprintf(stderr, "pair-judge: %s has no %s base pair to pick from\n", role, harness)
		core.Reason(env, "candidates-empty")
		return 2
	}
	var line string
	op, note := pjOperatorPick(rows, role, harness, pairLine)
	switch {
	case op.model != "":
		line = op.line("operator", "operator opt-in via the digest's Pair line")
	case len(cands) == 1:
		line = cands[0].line("single", "the only candidate"+note)
	default:
		if pick, reason, cause := pjAsk(env, rows, role, cands, digest); cause != "" {
			line = cands[0].line("fallback", cause+note)
		} else {
			line = pick.line("judge", reason+note)
		}
	}
	line += "\n"
	pickFile := strings.TrimSuffix(pos[1], filepath.Ext(pos[1])) + ".pick"
	if err := os.WriteFile(pickFile, []byte(line), 0o644); err != nil {
		fmt.Fprintf(stderr, "pair-judge: could not save %s: %v\n", pickFile, err)
	}
	fmt.Fprint(stdout, line)
	return 0
}

// pjOperatorPick is the opt-in pair the digest's Pair lines select: exactly one line, two tokens,
// naming a pair in role's opt-in list. Otherwise no pair, and note says why a Pair line was ignored
// ("" when the digest has none).
func pjOperatorPick(rows map[string][]core.PolicyRow, role, harness string, lines [][][]byte) (pjCandidate, string) {
	if len(lines) == 0 {
		return pjCandidate{}, ""
	}
	const ignored = "; Pair line ignored: "
	if harness != "claude" {
		return pjCandidate{}, ignored + "opt-in pairs are Claude Code pairs"
	}
	if len(lines) > 1 {
		return pjCandidate{}, ignored + "more than one"
	}
	f := strings.Fields(string(lines[0][1]))
	if len(f) != 2 {
		return pjCandidate{}, ignored + "want `Pair: <model> <effort>`"
	}
	if rs := rows[role]; len(rs) > 0 {
		for _, p := range rs[0].OptIn {
			if c, ok := pjParse(p); ok && strings.EqualFold(c.model, f[0]) && strings.EqualFold(c.effort, f[1]) {
				return c, ""
			}
		}
	}
	return pjCandidate{}, ignored + f[0] + " " + f[1] + " is not an opt-in pair of " + role
}

// pjCandidates is role's Claude base row, parsed (used by headless Claude callers like pair-judge itself).
func pjCandidates(rows map[string][]core.PolicyRow, role string) []pjCandidate {
	return pjCandidatesForHarness(rows, role, "claude")
}

// pjDefaultAgyCandidates is the full Antigravity invoke_subagent Model enum,
// used when no role in the policy declares any agy/* base pair yet.
var pjDefaultAgyCandidates = []pjCandidate{
	{pair: "agy/flash_lite", model: "flash_lite", effort: "default"},
	{pair: "agy/flash", model: "flash", effort: "default"},
	{pair: "agy/pro", model: "pro", effort: "default"},
	{pair: "agy/inherit", model: "inherit", effort: "default"},
}

// pjCandidatesForHarness returns role's base pairs matching harness ("claude" or "antigravity").
// If role has none for harness, it falls back to all available base pairs for harness across the
// policy (and for antigravity, all four invoke_subagent tiers when none are configured anywhere).
func pjCandidatesForHarness(rows map[string][]core.PolicyRow, role, harness string) []pjCandidate {
	rs := rows[role]
	if len(rs) == 0 || len(rs[0].Pairs) == 0 {
		return nil
	}
	parse := pjParse
	if harness == "antigravity" {
		parse = pjParseAgy
	}
	var cands []pjCandidate
	for _, p := range rs[0].Pairs {
		if c, ok := parse(p); ok {
			cands = append(cands, c)
		}
	}
	if len(cands) > 0 {
		return cands
	}
	// Fallback: role has pairs for another harness only — pick from all available pairs for harness.
	seen := map[string]bool{}
	var roles []string
	for r := range rows {
		roles = append(roles, r)
	}
	slices.Sort(roles)
	for _, r := range roles {
		if rrs := rows[r]; len(rrs) > 0 {
			for _, p := range rrs[0].Pairs {
				if c, ok := parse(p); ok && !seen[c.pair] {
					seen[c.pair] = true
					cands = append(cands, c)
				}
			}
		}
	}
	if len(cands) == 0 && harness == "antigravity" {
		return slices.Clone(pjDefaultAgyCandidates)
	}
	return cands
}

// pjAsk runs the judge; a non-empty cause is why its answer cannot be used.
func pjAsk(env core.Env, rows map[string][]core.PolicyRow, role string, cands []pjCandidate, digest []byte) (pjCandidate, string, string) {
	result, spend, cause := pjRun(env, rows, "pair-judge", pjSystemPrompt(env, role, cands), digest, "", pjDefaultLimit)
	if cause != "" {
		return pjCandidate{}, "", cause
	}
	pm, wm := pjPick.FindStringSubmatch(result), pjWhy.FindStringSubmatch(result)
	if pm == nil || wm == nil {
		return pjCandidate{}, "", "judge answer has no PAIR or REASON line: " + strings.TrimSpace(result) + spend
	}
	i := slices.IndexFunc(cands, func(c pjCandidate) bool { return c.pair == pm[1] })
	if i < 0 {
		return pjCandidate{}, "", fmt.Sprintf("judge pick %s is outside the candidates", pm[1]) + spend
	}
	return cands[i], wm[1] + spend, ""
}

// pjClaudeArgv is the one place the headless Claude CLI flags are spelled: the
// argv every judge (pair-judge, plan-check) hands its runner, claude or
// FLOW_PAIR_JUDGE_CMD. TestClaudeFlagsInOneSeam keeps them here.
func pjClaudeArgv(model, effort, tools, system string) []string {
	return []string{"-p", "--model", model, "--effort", effort,
		"--tools", tools, "--setting-sources", "", "--strict-mcp-config", "--no-session-persistence",
		"--output-format", "json", "--system-prompt", system}
}

// pjRun runs the judge -- headless `claude -p` (or FLOW_PAIR_JUDGE_CMD) on
// judgeRole's first base pair, under the deadline, with system as its system
// prompt and digest on stdin -- for pair-judge (role pair-judge) and
// the other judges alike. tools is the --tools list ("" none) and limit the deadline, which
// Env.PairJudgeTimeout overrides when set. result is
// the answer JSON's `result` text; spend the ` (judge <s>s[, $<cost>])`
// suffix; cause, when non-empty, why there is no usable answer, already
// carrying spend whenever the command ran.
func pjRun(env core.Env, rows map[string][]core.PolicyRow, judgeRole, system string, digest []byte, tools string, limit time.Duration) (result, spend, cause string) {
	var judge pjCandidate
	if rs := rows[judgeRole]; len(rs) > 0 && len(rs[0].Pairs) > 0 {
		judge, _ = pjParse(rs[0].Pairs[0])
	}
	if judge.model == "" {
		return "", "", "no " + judgeRole + " pair"
	}
	bin := env.Getenv("FLOW_PAIR_JUDGE_CMD")
	if bin == "" {
		var ok bool
		if bin, ok = core.LookPath(env, "claude"); !ok {
			return "", "", "claude not on PATH"
		}
	}
	if env.PairJudgeTimeout != 0 {
		limit = env.PairJudgeTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, pjClaudeArgv(judge.model, judge.effort, tools, system)...)
	cmd.Dir = env.Dir
	cmd.Env = append(core.ChildEnv(env), "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1")
	f := env.Getenv("FLOW_HEADLESS_API_KEY_FILE")
	if !pjAnthropicBase(cmd.Env) {
		f = "off"
	}
	if f == "" && env.Getenv("HOME") != "" {
		if d := filepath.Join(env.Getenv("HOME"), ".config", "flow", "headless-api-key"); core.IsRegular(d) {
			f = d
		}
	}
	if f != "" && f != "off" {
		key, err := os.ReadFile(f)
		if k := strings.TrimSpace(string(key)); err != nil || k == "" {
			return "", "", "FLOW_HEADLESS_API_KEY_FILE " + f + " is unreadable or empty"
		} else {
			cmd.Env = append(cmd.Env, "ANTHROPIC_API_KEY="+k)
		}
	}
	cmd.Stdin = bytes.NewReader(digest)
	cmd.WaitDelay = time.Second // an orphaned child holding the pipes cannot outlast the deadline by more
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	start := time.Now()
	err := cmd.Run()
	var ans struct {
		Result string   `json:"result"`
		Cost   *float64 `json:"total_cost_usd"`
	}
	jerr := json.Unmarshal(out.Bytes(), &ans)
	elapsed := time.Since(start)
	h := core.Headless{Role: judgeRole, Model: judge.model, Effort: judge.effort, DurationMS: int(elapsed.Milliseconds())}
	if jerr == nil {
		h.CostUSD = ans.Cost
	}
	core.RecordHeadless(env, h)
	spend = fmt.Sprintf(" (judge %.1fs", elapsed.Seconds())
	if jerr == nil && ans.Cost != nil {
		spend += fmt.Sprintf(", $%.4f", *ans.Cost)
	}
	spend += ")"
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return "", spend, fmt.Sprintf("judge timed out after %v", limit) + spend
	case errors.As(err, &ee):
		return "", spend, fmt.Sprintf("judge %s exit %d: %s", filepath.Base(bin), ee.ExitCode(), strings.TrimSpace(errb.String())) + spend
	case err != nil:
		return "", spend, fmt.Sprintf("judge command %s not runnable: %v", bin, err) + spend
	case jerr != nil:
		return "", spend, "judge answer is not JSON: " + strings.TrimSpace(out.String()) + spend
	}
	return ans.Result, spend, ""
}

// pjSystemPrompt fills pjPrompt for role.
func pjSystemPrompt(env core.Env, role string, cands []pjCandidate) string {
	does := ""
	if d := pjDoes(env, role); d != "" {
		does = " It: " + d
	}
	var list strings.Builder
	for _, c := range cands {
		list.WriteString("- " + c.pair + "\n")
	}
	return fmt.Sprintf(pjPrompt, role, does, list.String())
}

// pjDoes is role's Does line from the roles table under FLOW_GUARD_REPO_ROOT;
// "" when the root is unset or the table or the role's row cannot be read.
func pjDoes(env core.Env, role string) string {
	root := env.Getenv("FLOW_GUARD_REPO_ROOT")
	if root == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(root, modelpolicy.File))
	if err != nil {
		return ""
	}
	entries, err := modelpolicy.Rows(b)
	if err != nil {
		return ""
	}
	if i := slices.IndexFunc(entries, func(e modelpolicy.Entry) bool { return e.Role == role }); i >= 0 {
		return entries[i].Does
	}
	return ""
}

// pjAnthropicBase reports whether the child environment's last
// ANTHROPIC_BASE_URL is unset, empty or Anthropic's own API host.
func pjAnthropicBase(environ []string) bool {
	base := ""
	for _, kv := range environ {
		if v, ok := strings.CutPrefix(kv, "ANTHROPIC_BASE_URL="); ok {
			base = v
		}
	}
	if base == "" {
		return true
	}
	u, err := url.Parse(base)
	return err == nil && u.Scheme == "https" && strings.EqualFold(u.Hostname(), "api.anthropic.com")
}
