package main

// `flow setup start-daemon <bin> <log>` — the start half of `make restart`, run once the old flowd
// has left its port.
//
// When the operator has loaded the launchd agent (stats/launchd/com.tweety53.flowd.plist), flowd is
// started through it, so it runs with the agent's EnvironmentVariables — the FLOWD_JIRA_* block
// among them. A daemon started from the restarting shell inherits that shell's environment
// instead: it came up without Jira, answered every transition and older-issue filing with a 503,
// and the pipeline skipped them with one warning line until someone noticed. It also held the
// pidfile, so the agent's own start exited cleanly and launchd never retried it.
//
// With no agent loaded, <bin> is started detached in its own session, appending to <log>, as the
// recipe's `nohup` did.

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

const flowdLaunchdLabel = "com.tweety53.flowd"

// daemonStarter is the outside world start-daemon touches, swapped out by its tests.
type daemonStarter struct {
	launchctl func(args ...string) error
	spawn     func(bin, log string) (pid int, err error)
	home      string
}

func realDaemonStarter(home string) daemonStarter {
	return daemonStarter{
		launchctl: func(args ...string) error {
			cmd := exec.Command("launchctl", args...)
			cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
			return cmd.Run()
		},
		spawn: spawnDetached,
		home:  home,
	}
}

// startDaemon starts flowd through the launchd agent when it is loaded, else detached from bin.
func startDaemon(d daemonStarter, uid int, bin, log string, stdout io.Writer) error {
	target := "gui/" + strconv.Itoa(uid) + "/" + flowdLaunchdLabel
	if d.launchctl("print", target) == nil {
		if err := d.launchctl("kickstart", target); err != nil {
			return fmt.Errorf("launchctl kickstart %s: %w", target, err)
		}
		fmt.Fprintf(stdout, "restart: started flowd through launchd (%s), logging to %s\n",
			flowdLaunchdLabel, filepath.Join(d.home, "Library/Logs/flowd.log"))
		return nil
	}
	pid, err := d.spawn(bin, log)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "restart: started flowd (pid %d), logging to %s — launchd agent %s is not loaded, so it runs without the agent's environment\n",
		pid, log, flowdLaunchdLabel)
	return nil
}

// spawnDetached starts bin in a new session with its output appended to log, and lets it outlive
// the caller.
func spawnDetached(bin, log string) (int, error) {
	f, err := os.OpenFile(log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	cmd := exec.Command(bin)
	cmd.Stdout, cmd.Stderr = f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	return pid, cmd.Process.Release()
}

func runStartDaemon(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) != 2 {
		fmt.Fprintln(stderr, "ERROR: Usage: flow setup start-daemon <flowd binary> <log file>")
		return 1
	}
	if err := startDaemon(realDaemonStarter(getenv("HOME")), os.Getuid(), args[0], args[1], stdout); err != nil {
		fmt.Fprintf(stderr, "ERROR: start-daemon: %v\n", err)
		return 1
	}
	return 0
}
