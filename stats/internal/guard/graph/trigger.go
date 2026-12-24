// Package graph holds the guards of a project's `graph_check` settings:
// whether a diff touches the backend paths a hand-kept test-selection graph
// links, and whether a graph check left its temporary log lines behind.
package graph

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard check-graph-trigger — decide whether a diff touched a project's
// declared `graph_check` paths, so the verify stage dispatches the graph-checker.
//
// Usage: flow-guard check-graph-trigger <project root>
//
//	(changed paths on stdin, one per line)
//
// Exit codes, as check-visual-trigger's:
//
//	0  at least one changed path matched a `paths` glob (one MATCH line each)
//	1  the section resolved and `paths` is non-empty, but nothing matched
//	2  cannot answer: no project root, no `graph_check` section or no settings file
//	   (GRAPH-TRIGGER-NOT-CONFIGURED), settings the loader refuses, or `paths`
//	   absent or empty (GRAPH-TRIGGER-CANNOT-ANSWER).
func init() {
	core.Registry["check-graph-trigger"] = checkGraphTrigger
}

const (
	gtPrefix        = "check-graph-trigger: "
	gtNotConfigured = "GRAPH-TRIGGER-NOT-CONFIGURED"
	gtCannotAnswer  = "GRAPH-TRIGGER-CANNOT-ANSWER"
)

func gtRefuse(env core.Env, stderr io.Writer, token, root, cause string) int {
	fmt.Fprintf(stderr, "%s: %s — %s\n", token, root, cause)
	core.Reason(env, strings.ToLower(strings.TrimPrefix(token, "GRAPH-TRIGGER-")))
	return 2
}

func checkGraphTrigger(args []string, env core.Env, stdout, stderr io.Writer) int {
	if len(args) != 1 || args[0] == "" {
		fmt.Fprintf(stderr, "%susage: flow-guard check-graph-trigger <project root> (changed paths on stdin)\n", gtPrefix)
		return gtRefuse(env, stderr, gtCannotAnswer, "(no root)", "usage")
	}
	root, fsRoot := args[0], args[0]
	if !strings.HasPrefix(root, "/") {
		fsRoot = env.Dir + "/" + root
	}
	if !core.IsDir(fsRoot) {
		return gtRefuse(env, stderr, gtCannotAnswer, root, "not a directory")
	}
	p, err := core.LoadProject(env, root)
	switch {
	case errors.Is(err, core.ErrProjectNotConfigured):
		return gtRefuse(env, stderr, gtNotConfigured, root, "no .flow/project.yaml")
	case err != nil:
		fmt.Fprintf(stderr, "%s%s\n", gtPrefix, core.Sanitize(err.Error()))
		return gtRefuse(env, stderr, gtCannotAnswer, root, "the project settings were refused")
	case p.GraphCheck == nil:
		return gtRefuse(env, stderr, gtNotConfigured, root, "no graph_check section")
	}
	var globs []string
	for _, g := range p.GraphCheck.Paths {
		if g = strings.TrimSpace(g); g != "" {
			globs = append(globs, g)
		}
	}
	if len(globs) == 0 {
		return gtRefuse(env, stderr, gtCannotAnswer, root, "`paths` is absent or empty")
	}

	var in []byte
	if env.Stdin != nil {
		if in, err = io.ReadAll(env.Stdin); err != nil {
			return gtRefuse(env, stderr, gtCannotAnswer, root, "stdin could not be read")
		}
	}
	matched := false
	for _, path := range core.AwkRecords(string(in)) {
		if path == "" {
			continue
		}
		p := core.BytesAsRunes(strings.TrimPrefix(path, "./"))
		for _, g := range globs {
			if core.GlobRegexp(g).MatchString(p) {
				fmt.Fprint(stdout, core.SanitizeDisplay("MATCH: "+path+" — matched `"+g+"`\n"))
				matched = true
			}
		}
	}
	if matched {
		fmt.Fprintf(stdout, "GRAPH-TRIGGER-MATCH: %s — at least one changed path matched `paths`\n", root)
		return 0
	}
	fmt.Fprintf(stdout, "GRAPH-TRIGGER-NO-MATCH: %s — no changed path matched `paths`\n", root)
	core.Reason(env, "graph-trigger-no-match")
	return 1
}
