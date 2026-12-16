package land

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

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
		key := "panel-" + m[1] + "-" + m[2]
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(strings.TrimSpace(string(b)), "no verbatim report captured") {
			continue
		}
		reported, counted := 0, 0
		for _, re := range panelReportCount {
			if c := re.FindStringSubmatch(string(b)); c != nil {
				n, _ := strconv.Atoi(c[1])
				reported += n
				counted++
			}
		}
		if counted == 0 {
			reasons = append(reasons, fmt.Sprintf("%s carries no Critical, Important or Minor count line in %s — rewrite the report with its counts", key, p))
			continue
		}
		recorded := 0
		for _, f := range all {
			if f.Round == round && records.PanelKeyNamesSlot(key, f.Slot) {
				recorded++
			}
		}
		if recorded < reported {
			reasons = append(reasons, fmt.Sprintf("%s reported %d finding(s) in %s, the store holds %d — record them with flow record finding -from", key, reported, p, recorded))
		}
	}
	return reasons, nil
}
