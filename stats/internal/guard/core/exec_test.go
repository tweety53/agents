package core_test

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/guardtest"
)

func TestRunNilExecSelectsDefaultRunner(t *testing.T) {
	if core.Runner(core.Env{}) == nil {
		t.Fatal("nil Exec: no runner")
	}
	if reflect.ValueOf(core.Runner(core.Env{})).Pointer() != reflect.ValueOf(core.DefaultExec).Pointer() {
		t.Fatal("nil Exec does not select DefaultExec")
	}
}

func TestRoutedCallsReachExec(t *testing.T) {
	// LookPath stats env's PATH, so the resolved names exist, empty.
	bin := t.TempDir()
	for _, n := range []string{"flow", "sort"} {
		if err := os.WriteFile(filepath.Join(bin, n), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	flow, sort := filepath.Join(bin, "flow"), filepath.Join(bin, "sort")
	fx := &guardtest.FakeExec{Answers: map[string]core.Result{
		"git rev-parse HEAD": {Stdout: []byte("abc\n\n")},
		flow + " record x":   {Stdout: []byte("out"), Stderr: []byte("err"), Code: 3},
		sort + " -u":         {Stdout: []byte("a\nb\n")},
	}}
	env := core.Env{
		Dir:  "/wd",
		Exec: fx.Run,
		Getenv: func(k string) string {
			if k == "PATH" {
				return bin
			}
			return ""
		},
		LookupEnv: func(k string) (string, bool) {
			if k == "LC_ALL" {
				return "C", true
			}
			return "", false
		},
	}
	if out, ok := core.GitOut(env, "rev-parse", "HEAD"); !ok || out != "abc" {
		t.Fatalf("GitOut = %q %v", out, ok)
	}
	out, errb, rc := core.Flow(env, false, "record", "x")
	if string(out) != "out" || string(errb) != "err" || rc != 3 {
		t.Fatalf("Flow = %q %q %d", out, errb, rc)
	}
	out, _, _ = core.Flow(env, true, "record", "x")
	if string(out) != "outerr" {
		t.Fatalf("Flow combined = %q", out)
	}
	got, err := core.LocaleSort(env, []string{"b", "a", "a"}, true)
	if err != nil || strings.Join(got, ",") != "a,b" {
		t.Fatalf("LocaleSort = %v %v", got, err)
	}

	var names []string
	for _, c := range fx.Calls {
		names = append(names, c.Name)
		if c.Dir != "/wd" && c.Name != sort {
			t.Errorf("%s ran in %q", c.Name, c.Dir)
		}
	}
	if want := []string{"git", flow, flow, sort}; !reflect.DeepEqual(names, want) {
		t.Fatalf("calls = %v, want %v", names, want)
	}
	sortCall := fx.Calls[3]
	if !reflect.DeepEqual(sortCall.Env, []string{"LC_ALL=C"}) {
		t.Fatalf("sort env = %v", sortCall.Env)
	}
	in, _ := io.ReadAll(sortCall.Stdin)
	if string(in) != "b\na\na\n" {
		t.Fatalf("sort stdin = %q", in)
	}
}

func TestGetJSONUsesEnvHTTP(t *testing.T) {
	env := core.Env{Getenv: func(string) string { return "" }, HTTP: guardtest.Handler{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/x" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"a":1}`)
	})}}
	v, err := core.GetJSON(env, "/api/v1/x", 0)
	if m, _ := v.(map[string]any); err != nil || m["a"] == nil {
		t.Fatalf("GetJSON = %v, %v", v, err)
	}
	if _, err := core.GetJSON(env, "/api/v1/y", 0); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("GetJSON of a 404 = %v, want HTTP 404", err)
	}
}

func TestFakeExecUnknownCallExits127(t *testing.T) {
	fx := &guardtest.FakeExec{}
	if r := fx.Run(core.Call{Name: "nope"}); r.Code != 127 {
		t.Fatalf("code = %d", r.Code)
	}
}
