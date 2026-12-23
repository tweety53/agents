package tasksmd

import (
	"slices"
	"testing"
)

func TestParse(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		plan string
		want []Task
	}{
		"ticked in either case": {"# T\n\n- [ ] 1. One\n- [x] 2. Two\n- [X] 12. Twelve",
			[]Task{{"1", "One", false, 2}, {"2", "Two", true, 3}, {"12", "Twelve", true, 4}}},
		"CRLF":                    {"- [ ] 1. One\r\n- [x] 2. Two\r\n", []Task{{"1", "One", false, 0}, {"2", "Two", true, 1}}},
		"steps and other bullets": {"  - [ ] 1. step\n- [ ] no number\n- [ ] 1.no space\n- 1. plain\n", nil},
		"backtick and tilde fences": {"```md\n- [ ] 1. A\n```\n  ~~~\n- [ ] 2. B\n  ~~~\n- [ ] 3. C\n",
			[]Task{{"3", "C", false, 6}}},
		"a fence closes on its own kind and length only": {"````\n```\n- [ ] 1. A\n~~~\n```md\n````\n- [ ] 2. B\n",
			[]Task{{"2", "B", false, 6}}},
		"inline code and a four-space indent open no fence": {"```x``` is code\n    ```\n- [ ] 1. A\n",
			[]Task{{"1", "A", false, 2}}},
	} {
		if got := Parse([]byte(c.plan)); !slices.Equal(got, c.want) {
			t.Errorf("%s: Parse = %+v, want %+v", name, got, c.want)
		}
	}
}
