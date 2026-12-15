package main

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
)

type fakeDaemonWorld struct {
	loaded   bool
	kickErr  error
	calls    [][]string
	spawned  []string
	spawnPID int
}

func (w *fakeDaemonWorld) starter() daemonStarter {
	return daemonStarter{
		launchctl: func(args ...string) error {
			w.calls = append(w.calls, args)
			switch args[0] {
			case "print":
				if w.loaded {
					return nil
				}
				return errors.New("exit status 113")
			case "kickstart":
				return w.kickErr
			}
			return errors.New("unexpected launchctl " + args[0])
		},
		spawn: func(bin, log string) (int, error) {
			w.spawned = append(w.spawned, bin, log)
			return w.spawnPID, nil
		},
		home: "/home/op",
	}
}

func TestStartDaemonUsesTheLoadedLaunchdAgent(t *testing.T) {
	w := &fakeDaemonWorld{loaded: true}
	var out bytes.Buffer
	if err := startDaemon(w.starter(), 501, "./bin/flowd", "/tmp/flow-live.log", &out); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"print", "gui/501/com.tweety53.flowd"}, {"kickstart", "gui/501/com.tweety53.flowd"}}
	if !slices.EqualFunc(w.calls, want, slices.Equal[[]string]) {
		t.Fatalf("launchctl calls = %v, want %v", w.calls, want)
	}
	if len(w.spawned) != 0 {
		t.Fatalf("spawned %v by hand although the agent is loaded: it would run without the agent's FLOWD_JIRA_* environment", w.spawned)
	}
	if !strings.Contains(out.String(), "/home/op/Library/Logs/flowd.log") {
		t.Fatalf("output does not name the agent's log: %q", out.String())
	}
}

func TestStartDaemonSpawnsDetachedWithoutAnAgent(t *testing.T) {
	w := &fakeDaemonWorld{spawnPID: 4242}
	var out bytes.Buffer
	if err := startDaemon(w.starter(), 501, "./bin/flowd", "/tmp/flow-live.log", &out); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.spawned, []string{"./bin/flowd", "/tmp/flow-live.log"}) {
		t.Fatalf("spawned %v", w.spawned)
	}
	if len(w.calls) != 1 || w.calls[0][0] != "print" {
		t.Fatalf("launchctl calls = %v, want only the print probe", w.calls)
	}
	if !strings.Contains(out.String(), "pid 4242") || !strings.Contains(out.String(), "not loaded") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestStartDaemonReportsAFailedKickstart(t *testing.T) {
	w := &fakeDaemonWorld{loaded: true, kickErr: errors.New("exit status 5")}
	err := startDaemon(w.starter(), 501, "./bin/flowd", "/tmp/flow-live.log", &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "kickstart gui/501/com.tweety53.flowd") {
		t.Fatalf("err = %v", err)
	}
	if len(w.spawned) != 0 {
		t.Fatalf("fell back to a hand start after a failed kickstart: %v", w.spawned)
	}
}

func TestRunSetupStartDaemonNeedsTwoArguments(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := runSetup(cmdDeps{}, []string{"start-daemon", "./bin/flowd"}, func(string) string { return "" }, &out, &errOut); code != 1 {
		t.Fatalf("code = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "Usage: flow setup start-daemon") {
		t.Fatalf("stderr = %q", errOut.String())
	}
}
