package visual

import (
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard check-visual-trigger — decide whether a diff touched a project's
// declared `visual_verification.ui_paths`.
//
// Usage: flow-guard check-visual-trigger [--repo <name>] <project root>
//        (changed paths on stdin, one per line)
//
// --repo <name> matches each changed path as `<name>/<path>`: a cross-repo change's other
// worktree's diff, against the canonical project's `ui_paths`, which name that repository's files by
// its main checkout's basename (`gymie-frontend/**`).
//
// Prints one MATCH line per (path, glob) pair that matched and one verdict line on stdout.
//
// THREE EXIT CODES, AND "NOT CONFIGURED" IS NEVER "NO MATCH" — the caller reports them apart:
//   0  at least one stdin path matched at least one `ui_paths` glob
//   1  `ui_paths` is declared and non-empty, but no stdin path (an empty stdin included) matched
//   2  cannot answer: the project root is not a directory, its settings (`.flow/project.yaml` in
//      the working tree) are missing, outdated or invalid, they declare no `visual_verification`,
//      or `ui_paths` is absent or empty.
// Every exit 2 ends its stderr with one cause token line:
//   VISUAL-TRIGGER-NOT-CONFIGURED: <root> — no visual verification section
//      `.flow/project.yaml` is missing, or declares no `visual_verification`
//   VISUAL-TRIGGER-CANNOT-ANSWER: <root> — <short cause>
//      every other exit 2 (a usage error prints `(no root)` as <root>)
//
// GLOB SEMANTICS:
//   - `**` matches any run of characters INCLUDING `/`; a bare `*` any run EXCEPT `/`.
//   - `?` matches exactly one byte except `/`; matching is byte-wise whatever the locale.
//   - a leading `./` is stripped from BOTH the declared glob and the candidate path.
//   - a leading `/` on a DECLARED glob is stripped: its paths are repository-root-relative.
//   - an ABSOLUTE candidate path is never stripped and so never matches a relative glob.
//   - a SPACE inside a glob is part of it.
//
// THE INPUT IS ATTACKER-INFLUENCED: `.flow/project.yaml` is editable in any pull request. Nothing
// read from it is executed or interpolated into a shell command, and every text quoted from it in
// an exit-2 message or a MATCH line is sanitized first, so it cannot forge a verdict.

// checkVisualTrigger is `flow-guard check-visual-trigger`. visualTrigger is the same question with
// the changed paths already read, for an in-process caller.
func init() {
	core.Registry["check-visual-trigger"] = checkVisualTrigger
}

const vtPrefix = "check-visual-trigger: "

// The two exit-2 cause tokens. NOT-CONFIGURED is the project declaring no section at all;
// CANNOT-ANSWER is every other refusal. Each exit 2 ends its stderr with one token line, so a
// caller branches on the token and never on the prose.
const (
	vtNotConfigured = "VISUAL-TRIGGER-NOT-CONFIGURED"
	vtCannotAnswer  = "VISUAL-TRIGGER-CANNOT-ANSWER"
	vtNoSection     = "no visual verification section"
)

// vtRefuse prints the cause token line and returns exit 2. root is printed
// as given, as the verdict lines print it.
// The reason it records is the token's own id: not-configured or
// cannot-answer.
func vtRefuse(env core.Env, stderr io.Writer, token, root, cause string) int {
	fmt.Fprintf(stderr, "%s: %s — %s\n", token, root, cause)
	core.Reason(env, strings.ToLower(strings.TrimPrefix(token, "VISUAL-TRIGGER-")))
	return 2
}

func checkVisualTrigger(args []string, env core.Env, stdout, stderr io.Writer) int {
	// `--repo <name>` matches each changed path as `<name>/<path>`: a
	// cross-repo change's other worktree's diff, matched against the
	// canonical project's `ui_paths`, which name that repository's files by
	// its name (`gymie-frontend/**`).
	repo := ""
	if len(args) == 3 && args[0] == "--repo" && args[1] != "" {
		repo, args = args[1]+"/", args[2:]
	}
	if len(args) != 1 {
		fmt.Fprintf(stderr, "%susage: flow-guard check-visual-trigger [--repo <name>] <project root> (changed paths on stdin)\n", vtPrefix)
		return vtRefuse(env, stderr, vtCannotAnswer, "(no root)", "usage")
	}
	// A final line with no newline is still read, a CR is kept and a NUL byte dropped. A nil
	// Env.Stdin is empty input. stdin is read only when visualTrigger asks for the paths, after
	// every refusal. A stdin that cannot be read is refused, never read as "no changed paths".
	changed := func() ([]string, error) {
		var in []byte
		if env.Stdin != nil {
			var err error
			if in, err = io.ReadAll(env.Stdin); err != nil {
				return nil, err
			}
		}
		paths := core.AwkRecords(strings.ReplaceAll(string(in), "\x00", ""))
		if repo != "" {
			for i, p := range paths {
				if p != "" && !strings.HasPrefix(p, "/") {
					paths[i] = repo + strings.TrimPrefix(p, "./")
				}
			}
		}
		return paths, nil
	}
	return visualTrigger(env, args[0], changed, stdout, stderr)
}

// visualTrigger is the guard's whole answer for one project root and the
// diff's changed paths. root is printed as given; a relative one is resolved
// against env.Dir.
// changed is called once, after every refusal about the root and its
// config, for the diff's paths; its read error is the last refusal.
func visualTrigger(env core.Env, root string, changed func() ([]string, error), stdout, stderr io.Writer) int {
	fsRoot := root
	if root != "" && !strings.HasPrefix(root, "/") {
		fsRoot = env.Dir + "/" + root
	}
	if root == "" || !core.IsDir(fsRoot) {
		fmt.Fprintf(stderr, "%s%s is not a directory — cannot tell whether it declares a visual verification section\n", vtPrefix, root)
		return vtRefuse(env, stderr, vtCannotAnswer, root, "not a directory")
	}
	// No settings file and no section are one answer, not configured: never
	// exit 1's "configured and unmatched".
	v, err := visualSettings(env, root)
	if err != nil {
		fmt.Fprintf(stderr, "%s%s\n", vtPrefix, core.Sanitize(err.Error()))
		return vtRefuse(env, stderr, vtCannotAnswer, root, "the project settings were refused")
	}
	if v == nil {
		fmt.Fprintf(stderr, "%s%s declares no `visual_verification` in .flow/project.yaml — not configured, so nothing was matched\n", vtPrefix, root)
		return vtRefuse(env, stderr, vtNotConfigured, root, vtNoSection)
	}
	var globs []string
	for _, g := range v.UIPaths {
		if strings.TrimSpace(g) != "" {
			globs = append(globs, g)
		}
	}
	if len(globs) == 0 {
		fmt.Fprintf(stderr, "%s`ui_paths` is absent or empty in %s/.flow/project.yaml — cannot resolve what to match against\n", vtPrefix, core.Sanitize(root))
		return vtRefuse(env, stderr, vtCannotAnswer, root, "`ui paths` is absent or empty")
	}
	res := make([]*regexp.Regexp, len(globs))
	for i, g := range globs {
		res[i] = core.GlobRegexp(g)
	}

	paths, err := changed()
	if err != nil {
		fmt.Fprintf(stderr, "%scannot read stdin: %v\n", vtPrefix, err)
		return vtRefuse(env, stderr, vtCannotAnswer, root, "stdin could not be read")
	}
	matched := false
	for _, path := range paths {
		if path == "" {
			continue
		}
		p := core.BytesAsRunes(strings.TrimPrefix(path, "./"))
		for i, re := range res {
			if re.MatchString(p) {
				fmt.Fprint(stdout, core.SanitizeDisplay("MATCH: "+path+" — matched `"+globs[i]+"`\n"))
				matched = true
			}
		}
	}
	if matched {
		fmt.Fprintf(stdout, "VISUAL-TRIGGER-MATCH: %s — at least one changed path matched `ui paths`\n", root)
		return 0
	}
	fmt.Fprintf(stdout, "VISUAL-TRIGGER-NO-MATCH: %s — no changed path matched `ui paths`\n", root)
	core.Reason(env, "visual-trigger-no-match")
	return 1
}
