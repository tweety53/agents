package records

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestParseKey(t *testing.T) {
	t.Parallel()
	type want struct {
		kind  string
		round int // -1: none
		task  string
		slot  string
		part  string
	}
	for _, tc := range []struct {
		role, key string
		want      want
	}{
		{"implementer", "task-12", want{kind: "task", round: -1, task: "12"}},
		{"fixer", "recommit-7-2", want{kind: "recommit", round: 2, task: "7"}},
		{"fixer", "test-fix-1", want{kind: "test-fix", round: 1}},
		{"fixer", "fix-3", want{kind: "fix", round: 3}},
		{"fixer", "minor-fix-2", want{kind: "minor-fix", round: 2}},
		{"fixer", "panel-fix-3", want{kind: "panel-fix", round: 3}},
		{"fixer", "panel-fix-3-2", want{kind: "panel-fix", round: 3, part: "2"}},
		{"panel-reviewer", "panel-0-primary", want{kind: "panel", slot: "primary"}},
		{"fixer", "panel-fix-0-2", want{kind: "panel-fix", part: "2"}},
		{"fixer", "minor-fix-0", want{kind: "minor-fix"}},
		{"panel-reviewer", "panel-1-primary", want{kind: "panel", round: 1, slot: "primary"}},
		{"panel-reviewer", "fix-review-2", want{kind: "fix-review", round: 2}},
		{"panel-rerun", "panel-2-test-proof", want{kind: "panel", round: 2, slot: "test-proof"}},
		{"visual-verifier", "visual-verify-1", want{kind: "visual-verify", round: 1}},
		{"visual-verifier", "visual-verify-2-1of3", want{kind: "visual-verify", round: 2, part: "1of3"}},
		{"explorer", "explore-4", want{kind: "explore", round: 4}},
		{"designer", "designer-1", want{kind: "designer", round: 1}},
		{"general", "triage-1", want{kind: "triage", round: 1}},
		{"qa-tester", "qa-1", want{kind: "qa", round: 1}},
		{"graph-checker", "graph-check-1", want{kind: "graph-check", round: 1}},
		{"operator-asked", "operator-9", want{kind: "operator", round: 9}},
		{"self-review-pass", "self-review-kan-1-any.name_x-pass", want{kind: "self-review", round: -1}},
	} {
		got, err := ParseKey(tc.role, tc.key)
		if err != nil {
			t.Errorf("ParseKey(%s, %s): %v", tc.role, tc.key, err)
			continue
		}
		round := -1
		if got.Round != nil {
			round = *got.Round
		}
		if (want{got.Kind, round, got.TaskID, got.Slot, got.Part}) != tc.want {
			t.Errorf("ParseKey(%s, %s) = %+v (round %d), want %+v", tc.role, tc.key, got, round, tc.want)
		}
	}

	for _, tc := range []struct{ role, key string }{
		{"implementer", "fix-1"},
		{"implementer", "task-1-implementer"},
		{"implementer", "task-1+2"},
		{"implementer", "task-0"},
		{"implementer", "task-9999999999"},
		{"implementer", ""},
		{"fixer", "panel-fix-3-be"},
		{"fixer", "recommit-7"},
		{"fixer", "fix-0"},
		{"panel-reviewer", "panel-00-primary"},
		{"panel-reviewer", "panel-1-principles"},
		{"panel-reviewer", "panel-1-primary+test-proof"},
		{"panel-rerun", "fix-review-1"},
		{"visual-verifier", "visual-verify"},
		{"visual-verifier", "visual-verify-1-a"},
		{"self-review-pass", "self-review-pass"},
		{"planner", "plan-1"},
	} {
		_, err := ParseKey(tc.role, tc.key)
		if err == nil {
			t.Errorf("ParseKey(%s, %q) passed, want a refusal", tc.role, tc.key)
			continue
		}
		for _, s := range KeyShapes[tc.role] {
			if !strings.Contains(err.Error(), s.Form) {
				t.Errorf("ParseKey(%s, %q) error %q does not list %s", tc.role, tc.key, err, s.Form)
			}
		}
	}
}

var (
	skillRole     = regexp.MustCompile("(?:^|`)Role: ([^`]+?)(?:`|$)")
	skillKey      = regexp.MustCompile("(?:^|`)Key: ([^`]+?)(?:`|$)")
	optionalPart  = regexp.MustCompile(`\[([^\]]*)\]`)
	placeholder   = regexp.MustCompile(`<[^>]+>`)
	genericInKeys = regexp.MustCompile(`^<[^>]+>$`)
)

// TestSkillKeysParse: every key a skill names, its placeholders filled in, is
// one of its role's, the last `Role:` before it on its line; and every shape of
// KeyShapes is named by some skill.
func TestSkillKeysParse(t *testing.T) {
	t.Parallel()
	skills := filepath.Join("..", "..", "..", "skills")
	named := map[string]bool{}
	err := filepath.WalkDir(skills, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(p) != ".md" {
			return err
		}
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(body), "\n") {
			for _, k := range skillKey.FindAllStringSubmatchIndex(line, -1) {
				form := line[k[2]:k[3]]
				if genericInKeys.MatchString(form) {
					continue // the Dispatch sections' `Key: <key>`
				}
				roles := skillRole.FindAllStringSubmatch(line[:k[0]+1], -1)
				if len(roles) == 0 {
					t.Errorf("%s:%d: `Key: %s` follows no `Role:` on its line", p, i+1, form)
					continue
				}
				role := roles[len(roles)-1][1]
				for _, key := range []string{optionalPart.ReplaceAllString(form, ""), optionalPart.ReplaceAllString(form, "$1")} {
					key = strings.ReplaceAll(key, "<slot>", CurrentPanelSlots[0])
					got, err := ParseKey(role, placeholder.ReplaceAllString(key, "1"))
					if err != nil {
						t.Errorf("%s:%d: %v", p, i+1, err)
						continue
					}
					named[role+" "+got.Kind] = true
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for role, shapes := range KeyShapes {
		for _, s := range shapes {
			if !named[role+" "+s.Kind] {
				t.Errorf("no skill names a %s key for role %s", s.Form, role)
			}
		}
	}
}
