package guard

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/visual"
)

// fakeSlots is flowd's heavy-slot API as HeavySlot calls it, served through
// core.Env.HTTP: acquire grants once grantAfter refusals are spent, release
// and renewals are counted. renewed gets one value per renewal.
type fakeSlots struct {
	mu                         sync.Mutex
	grantAfter                 int // -1: never grant
	acquires, renews, released int
	held                       string
	hosts                      []string
	renewed                    chan struct{}
}

func (f *fakeSlots) RoundTrip(r *http.Request) (*http.Response, error) {
	var in struct {
		ID  string `json:"id"`
		PID int    `json:"pid"`
		TTL int    `json:"ttl_seconds"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hosts = append(f.hosts, r.URL.Host)
	reply := func(code int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: r}, nil
	}
	switch r.URL.Path {
	case "/api/v1/slots/acquire":
		if in.ID == "" || in.PID != os.Getpid() || in.TTL <= 0 {
			return reply(http.StatusBadRequest, "bad acquire")
		}
		if f.held == in.ID {
			f.renews++
			if f.renewed != nil {
				f.renewed <- struct{}{}
			}
		} else {
			f.acquires++
		}
		granted := f.held == in.ID || (f.grantAfter >= 0 && f.acquires > f.grantAfter)
		if granted {
			f.held = in.ID
		}
		if granted {
			return reply(http.StatusOK, `{"granted":true,"max":1,"holders":[]}`)
		}
		return reply(http.StatusOK, `{"granted":false,"max":1,"holders":[]}`)
	case "/api/v1/slots/release":
		if in.ID == f.held {
			f.held = ""
		}
		f.released++
		return reply(http.StatusNoContent, "")
	}
	return reply(http.StatusNotFound, "not found")
}

type unreachable struct{}

func (unreachable) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("connection refused")
}

func slotEnv(rt http.RoundTripper, wait string) core.Env {
	return core.Env{SlotGate: true, SlotPoll: time.Millisecond, SlotRenew: time.Millisecond, HTTP: rt,
		// No command runs: a sibling guard would re-exec this test binary.
		Exec: func(core.Call) core.Result { return core.Result{Code: 1} },
		Getenv: func(k string) string {
			switch k {
			case "FLOW_RECORDS_ADDR":
				return "http://flowd.test"
			case "FLOW_SLOT_WAIT":
				return wait
			}
			return ""
		}}
}

func TestHeavySlotIsOffWithoutTheGate(t *testing.T) {
	t.Parallel()
	var errb bytes.Buffer
	release, ok := core.HeavySlot(core.Env{Getenv: func(string) string { return "" }}, "x", "o", &errb)
	if !ok || errb.Len() != 0 {
		t.Fatalf("off: %v %q", ok, errb.String())
	}
	release()
}

func TestHeavySlotHoldsRenewsAndReleases(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSlots{renewed: make(chan struct{}, 8)}
		var errb bytes.Buffer
		release, ok := core.HeavySlot(slotEnv(f, "0"), "x", "o", &errb)
		if !ok || errb.Len() != 0 {
			t.Fatalf("free slot: %v %q", ok, errb.String())
		}
		<-f.renewed
		release()
		release() // idempotent
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.released != 1 || f.held != "" {
			t.Errorf("released %d held %q, want one release and nothing held", f.released, f.held)
		}
	})
}

func TestHeavySlotWaitsForAFreeSlot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var errb bytes.Buffer
		release, ok := core.HeavySlot(slotEnv(&fakeSlots{grantAfter: 2}, "60"), "x", "o", &errb)
		if !ok || !strings.Contains(errb.String(), "waiting up to 1m0s") {
			t.Fatalf("frees while waiting: %v %q", ok, errb.String())
		}
		release()
	})
}

func TestHeavySlotRefusesWhenNoneFrees(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var errb bytes.Buffer
		if _, ok := core.HeavySlot(slotEnv(&fakeSlots{grantAfter: -1}, "0"), "x", "o", &errb); ok || !strings.Contains(errb.String(), "no command ran") {
			t.Errorf("never frees: %v %q", ok, errb.String())
		}
	})
}

func TestHeavySlotRunsWithoutOneWhenFlowdIsUnreachable(t *testing.T) {
	t.Parallel()
	var errb bytes.Buffer
	release, ok := core.HeavySlot(slotEnv(unreachable{}, "0"), "x", "o", &errb)
	if !ok || !strings.Contains(errb.String(), "unreachable") {
		t.Fatalf("unreachable: %v %q", ok, errb.String())
	}
	release()
}

// The slot is machine-wide, so a worktree whose FLOW_ADDR names its own
// isolated flowd still asks the shared one FLOW_RECORDS_ADDR names.
func TestHeavySlotAsksTheSharedFlowd(t *testing.T) {
	t.Parallel()
	f := &fakeSlots{}
	env := slotEnv(f, "0")
	env.Getenv = func(k string) string {
		switch k {
		case "FLOW_ADDR":
			return "http://isolated.test"
		case "FLOW_RECORDS_ADDR":
			return "http://shared.test"
		case "FLOW_SLOT_WAIT":
			return "0"
		}
		return ""
	}
	release, ok := core.HeavySlot(env, "x", "o", io.Discard)
	if !ok {
		t.Fatal("not granted")
	}
	release()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.hosts {
		if h != "shared.test" {
			t.Errorf("asked %s, want only shared.test", h)
		}
	}
	if f.acquires == 0 || f.released != 1 {
		t.Errorf("acquires %d released %d, want the slot taken and released there", f.acquires, f.released)
	}
}

// A `test` or `visual` list runs nothing while no heavy slot frees; a `lint` list is never held.
func TestHeavyRunsWaitForASlot(t *testing.T) {
	t.Parallel()
	env := slotEnv(&fakeSlots{grantAfter: -1}, "0")
	wt := t.TempDir()
	for list, want := range map[string]bool{"test": true, "visual": true, "lint": false} {
		var o, e bytes.Buffer
		if rc := visual.RunVerifyList([]string{wt, list}, env, &o, &e); (rc == 5) != want {
			t.Errorf("%s list: exit %d, held=%v wanted\n%s", list, rc, want, e.String())
		}
	}
}

// The time HeavySlot spent waiting for a grant lands in the run's collector
// as wait; a slot granted at once records none.
func TestHeavySlotRecordsItsWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		env := slotEnv(&fakeSlots{grantAfter: 3}, "60")
		env.SlotPoll = 20 * time.Millisecond
		env.Reasons = &core.Reasons{}
		release, ok := core.HeavySlot(env, "x", "o", io.Discard)
		if !ok {
			t.Fatal("not granted")
		}
		release()
		if w := env.Reasons.Wait(); w != 60*time.Millisecond {
			t.Errorf("wait = %s, want the three 20 ms polls", w)
		}
	})
}
