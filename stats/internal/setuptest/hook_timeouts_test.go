package setuptest

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestDispatchHookWaitsStayUnderItsTimeout pins that every snippet `flow setup` prints for
// the dispatch hook registers an explicit timeout, and that each of the hook's
// own bounded waits stays well under it: a harness that times a hook out
// kills it, so the hook must give up first.
func TestDispatchHookWaitsStayUnderItsTimeout(t *testing.T) {
	setup, err := os.ReadFile("../../cmd/flow/setup_hooks.go")
	if err != nil {
		t.Fatal(err)
	}
	reg := regexp.MustCompile(`"timeout": ([0-9]+)`)
	wait := regexp.MustCompile(`hookBound\(env, ([0-9]+) ?\* ?time\.Second\)`)
	for hook, src := range map[string]string{"dispatch-tracker": "dispatchtracker.go"} {
		var regs []int
		for _, line := range strings.Split(string(setup), "\n") {
			if !strings.Contains(line, "flow-guard-hook\\\" hook "+hook+" ") {
				continue
			}
			m := reg.FindStringSubmatch(line)
			if m == nil {
				t.Errorf("flow setup registers %s with no timeout: %s", hook, strings.TrimSpace(line))
				continue
			}
			n, _ := strconv.Atoi(m[1])
			regs = append(regs, n)
		}
		if len(regs) == 0 {
			t.Fatalf("flow setup prints no snippet for %s", hook)
		}
		src, err := os.ReadFile("../guard/hook/" + src)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), "300 * time.Second") {
			t.Errorf("%s waits a literal 300s on a subprocess", hook)
		}
		waits := wait.FindAllStringSubmatch(string(src), -1)
		if len(waits) == 0 {
			t.Fatalf("%s bounds no wait with hookBound", hook)
		}
		for _, m := range waits {
			w, _ := strconv.Atoi(m[1])
			for _, r := range regs {
				if w > r*4/5 {
					t.Errorf("%s waits %ds against a registered %ds", hook, w, r)
				}
			}
		}
	}
}
