package land

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
)

var (
	panelReportName  = regexp.MustCompile(`^panel-report-(\d+)-(.+)\.md$`)
	panelReportCount = regexp.MustCompile(`(?m)^(?:Critical|Important|Minor): (\d+)\s*$`)
)

// UnrecordedPanelFindings returns one reason per panel report under
// worktree's .flow/sdd/ that declares more findings (its Critical, Important
// and Minor counts) than findings, the JSON array `flow record findings`
// prints, holds for the report's round and slot, whatever their status.
func UnrecordedPanelFindings(worktree string, findings []byte) ([]string, error) {
	var all []struct {
		Round int    `json:"round"`
		Slot  string `json:"slot"`
	}
	if err := json.Unmarshal(findings, &all); err != nil {
		return nil, fmt.Errorf("the findings are not one JSON array: %.80s", findings)
	}
	paths, err := filepath.Glob(filepath.Join(worktree, ".flow", "sdd", "panel-report-*.md"))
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
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		reported := 0
		for _, c := range panelReportCount.FindAllStringSubmatch(string(b), -1) {
			n, _ := strconv.Atoi(c[1])
			reported += n
		}
		recorded := 0
		for _, f := range all {
			if f.Round == round && f.Slot == m[2] {
				recorded++
			}
		}
		if recorded < reported {
			reasons = append(reasons, fmt.Sprintf("panel-%d-%s reported %d finding(s) in %s, the store holds %d — record them with flow record finding -from", round, m[2], reported, p, recorded))
		}
	}
	return reasons, nil
}
