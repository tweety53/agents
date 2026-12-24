package land

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/records"
)

var (
	panelReportName  = regexp.MustCompile(`^panel-report-(\d+)-(.+)\.md$`)
	panelReportCount = map[string]*regexp.Regexp{
		"Critical":  regexp.MustCompile(`(?m)^Critical: (\d+)\s*$`),
		"Important": regexp.MustCompile(`(?m)^Important: (\d+)\s*$`),
		"Minor":     regexp.MustCompile(`(?m)^Minor: (\d+)\s*$`),
	}
)

var (
	panelReportEnd  = regexp.MustCompile(`(?m)^report:`)
	panelReportTask = regexp.MustCompile(`^[0-9]+$`)
)

// PanelReport is what one reviewer's report file declares.
type PanelReport struct {
	Round    int
	Slot     string
	Findings []PanelFinding
}

// PanelFinding is one finding line of a panel report.
type PanelFinding struct {
	Location, Severity, Defect, Reproducer, TaskID string
}

// ReadPanelReport reads a panel-report-<round>-<slot>.md. Its findings are the
// lines after the counts, up to the `report:` line, whose second field is a
// severity:
//
//	<file:line> | <severity> | <defect> | <reproducer or none> | <task id or none>
//
// Only the reproducer may contain a `|`. A finding line of another shape, or a
// number of lines that differs from a severity's count, is an error.
func ReadPanelReport(path string) (PanelReport, error) {
	m := panelReportName.FindStringSubmatch(filepath.Base(path))
	if m == nil {
		return PanelReport{}, fmt.Errorf("%s is not named panel-report-<round>-<slot>.md", path)
	}
	var out PanelReport
	var err error
	if out.Round, err = strconv.Atoi(m[1]); err != nil {
		return PanelReport{}, fmt.Errorf("%s: round: %w", path, err)
	}
	for _, s := range records.CurrentPanelSlots {
		if namesSlot(m[2], s) {
			out.Slot = s
		}
	}
	if out.Slot == "" {
		return PanelReport{}, fmt.Errorf("%s names no panel slot (%s)", path, strings.Join(records.CurrentPanelSlots, ", "))
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return PanelReport{}, err
	}
	text := string(b)

	severities := []string{"Critical", "Important", "Minor"}
	declared := map[string]int{}
	start := 0
	for _, sev := range severities {
		c := panelReportCount[sev].FindStringSubmatchIndex(text)
		if c == nil {
			return PanelReport{}, fmt.Errorf("%s has no `%s: <n>` line", path, sev)
		}
		if declared[sev], err = strconv.Atoi(text[c[2]:c[3]]); err != nil {
			return PanelReport{}, fmt.Errorf("%s: %s count: %w", path, sev, err)
		}
		start = max(start, c[3])
	}
	block := text[start:]
	if end := panelReportEnd.FindStringIndex(block); end != nil {
		block = block[:end[0]]
	}

	listed := map[string]int{}
	for line := range strings.Lines(block) {
		line = strings.TrimSpace(line)
		left := strings.SplitN(line, "|", 4)
		if len(left) < 2 {
			continue
		}
		i := slices.IndexFunc(severities, func(s string) bool { return strings.EqualFold(s, strings.TrimSpace(left[1])) })
		if i < 0 {
			continue
		}
		cut := -1
		if len(left) == 4 {
			cut = strings.LastIndex(left[3], "|")
		}
		if cut < 0 {
			return PanelReport{}, fmt.Errorf("%s: a finding line needs five fields, location | severity | defect | reproducer | task: %s", path, line)
		}
		f := PanelFinding{
			Location:   strings.TrimSpace(left[0]),
			Severity:   severities[i],
			Defect:     strings.TrimSpace(left[2]),
			Reproducer: noneIsEmpty(left[3][:cut]),
			TaskID:     noneIsEmpty(left[3][cut+1:]),
		}
		if f.Location == "" || f.Defect == "" {
			return PanelReport{}, fmt.Errorf("%s: a finding line has an empty location or defect: %s", path, line)
		}
		if f.TaskID != "" && !panelReportTask.MatchString(f.TaskID) {
			return PanelReport{}, fmt.Errorf("%s: a finding line must end in a task id or none, not %q: %s", path, f.TaskID, line)
		}
		listed[f.Severity]++
		out.Findings = append(out.Findings, f)
	}
	for _, sev := range severities {
		if listed[sev] != declared[sev] {
			return PanelReport{}, fmt.Errorf("%s declares %s: %d but lists %d", path, sev, declared[sev], listed[sev])
		}
	}
	return out, nil
}

// noneIsEmpty trims a report field, reading `none` as absent.
func noneIsEmpty(s string) string {
	if s = strings.TrimSpace(s); strings.EqualFold(s, "none") {
		return ""
	}
	return s
}

// namesSlot reports whether a report file's slot part is slot itself, or slot
// with a "-" suffix (-retry, -<repo>).
func namesSlot(part, slot string) bool {
	return slot != "" && (part == slot || strings.HasPrefix(part, slot+"-"))
}

// UnrecordedPanelFindings returns one reason per panel report under
// worktree's .flow/changes/<name>/ that declares more findings (its Critical, Important
// and Minor counts) than findings, the JSON array `flow record findings`
// prints, holds for the report's round and slot, whatever their status. A report
// with no count line declares nothing and is skipped.
func UnrecordedPanelFindings(worktree, name string, findings []byte) ([]string, error) {
	var all []struct {
		Round int    `json:"round"`
		Slot  string `json:"slot"`
	}
	if err := json.Unmarshal(findings, &all); err != nil {
		return nil, fmt.Errorf("the findings are not one JSON array: %.80s", findings)
	}
	paths, err := filepath.Glob(filepath.Join(core.ChangeRoot(worktree, name), "panel-report-*.md"))
	if err != nil {
		return nil, err
	}
	var reasons []string
	for _, p := range paths {
		m := panelReportName.FindStringSubmatch(filepath.Base(p))
		if m == nil {
			continue
		}
		round, _ := strconv.Atoi(m[1])
		key := "panel-" + m[1] + "-" + m[2]
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(strings.TrimSpace(string(b)), "no verbatim report captured") {
			continue
		}
		reported := 0
		for _, re := range panelReportCount {
			if c := re.FindStringSubmatch(string(b)); c != nil {
				n, _ := strconv.Atoi(c[1])
				reported += n
			}
		}
		recorded := 0
		for _, f := range all {
			if f.Round == round && namesSlot(m[2], f.Slot) {
				recorded++
			}
		}
		if recorded < reported {
			reasons = append(reasons, fmt.Sprintf("%s reported %d finding(s) in %s, the store holds %d — record them with flow record finding -report", key, reported, p, recorded))
		}
	}
	return reasons, nil
}
