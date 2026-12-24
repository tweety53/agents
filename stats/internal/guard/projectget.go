package guard

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// flow-guard project-get — print one value of a project's
// `.flow/project.yaml`, as HEAD has it (core.LoadProjectHead).
//
// Usage: flow-guard project-get <project-root> <key>
//
// <key> is dotted: `lint`, `visual_verification.verify`. A string prints raw,
// anything else as YAML.
//
// THREE EXIT CODES:
//
//	0  the value is on stdout.
//	1  the project has no settings file, or the file does not declare <key>.
//	2  usage, <project-root> is not a directory, or the settings file is
//	   invalid or outdated.
func init() {
	Registry["project-get"] = projectGet
}

func projectGet(args []string, env core.Env, stdout, stderr io.Writer) int {
	if len(args) != 2 {
		fmt.Fprintln(stderr, "usage: flow-guard project-get <project-root> <key>")
		core.Reason(env, "usage")
		return 2
	}
	root, key := args[0], args[1]
	if !core.IsDir(core.Abs(env, root)) {
		fmt.Fprintf(stderr, "project-get: %s is not a directory\n", root)
		core.Reason(env, "not-a-directory")
		return 2
	}
	p, warning, err := core.LoadProjectHead(env, root, key)
	if err != nil {
		fmt.Fprintf(stderr, "project-get: %s\n", core.Sanitize(err.Error()))
		if errors.Is(err, core.ErrProjectNotConfigured) {
			core.Reason(env, "does-not-exist")
			return 1
		}
		core.Reason(env, "project-settings-refused")
		return 2
	}
	if warning != "" {
		fmt.Fprintf(stderr, "project-get: WARNING: %s\n", core.Sanitize(warning))
	}
	n := p.Node(key)
	if n == nil {
		fmt.Fprintf(stderr, "project-get: %s/.flow/project.yaml does not declare %s\n", root, key)
		core.Reason(env, "key-missing")
		return 1
	}
	if n.Kind == yaml.ScalarNode {
		if n.Value != "" {
			fmt.Fprintln(stdout, strings.TrimSuffix(n.Value, "\n"))
		}
		return 0
	}
	out, err := yaml.Dump(n, yaml.WithLineWidth(-1))
	if err != nil {
		fmt.Fprintf(stderr, "project-get: cannot print %s: %s\n", key, core.Sanitize(err.Error()))
		core.Reason(env, "cannot-print")
		return 2
	}
	stdout.Write(out)
	return 0
}
