package plans

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
)

// The security slot (kan-1125): a project declares `## security paths` in
// .flow/project.md — one line of comma-separated globs, matched exactly as
// `ui paths` are (GlobRegexp). The decider picks `security` for a change it judges
// security-related; a task file matching a declared glob is that evidence made
// mechanical: plan-check adds a pairless `security` slot when the decider left it
// out, so its dispatch takes the pair judge's.

// spMatchingFile returns the first task file that matches a declared
// `## security paths` glob, or "" when none does, or the section is absent.
func spMatchingFile(projectFile string, tasks []pdbTask) string {
	var globs []string
	for _, l := range strings.Split(core.ProjectSection(projectFile, "security paths"), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			for _, g := range strings.Split(l, ",") {
				if g = core.TrimGlobElement(g); g != "" {
					globs = append(globs, g)
				}
			}
			break
		}
	}
	for _, t := range tasks {
		for _, f := range t.files {
			p := core.BytesAsRunes(strings.TrimPrefix(filepath.ToSlash(f), "./"))
			for _, g := range globs {
				if core.GlobRegexp(g).MatchString(p) {
					return f
				}
			}
		}
	}
	return ""
}

// spAddSecurity appends a pairless `security` slot to d.Panel when a task file matches
// `## security paths` and no entry carries the slot already.
func spAddSecurity(d *core.PlanDecision, projectFile string, tasks []pdbTask) {
	for _, b := range d.Panel {
		if slices.Contains(b.Slots, "security") {
			return
		}
	}
	if f := spMatchingFile(projectFile, tasks); f != "" {
		d.Panel = append(d.Panel, core.DecisionEntry{Slots: []string{"security"}, Reason: "task file " + f + " matches `## security paths`"})
	}
}
