package visual

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tweety53/agents/stats/internal/guard/core"
	"github.com/tweety53/agents/stats/internal/guard/gitops"
)

// The command runner run-verify-list and run-visual share.

// reported is fn whose refusal (exit 2) also prints a report-shaped `— exit 2`
// line on stdout: its reason is on stderr, and a reader of stdout alone,
// counting `— exit [1-9]` lines, would otherwise read the empty report as one
// with no failures.
func reported(name string, fn core.Func) core.Func {
	return func(args []string, env core.Env, stdout, stderr io.Writer) int {
		// A closed reader (`| head`) must not kill the run before its last
		// command and stamp: writes return EPIPE instead. Notify, not Ignore: an
		// ignored SIGPIPE is inherited by every command.
		sigpipe := make(chan os.Signal, 1)
		signal.Notify(sigpipe, syscall.SIGPIPE)
		defer signal.Stop(sigpipe)
		rc := fn(args, env, stdout, stderr)
		if rc == 2 {
			fmt.Fprintf(stdout, "- `%s` — exit 2 (stderr says why)\n", name)
		}
		return rc
	}
}

// openRun is what guard name does before its first command: it refuses unless
// wt's own workspace is loaded (gitops.WorkspaceRefusal) and makes the run's
// temporary directory, which the caller removes. ok false is exit 2.
func openRun(env core.Env, name, wt string, stderr io.Writer) (tmp string, ok bool) {
	if why := gitops.WorkspaceRefusal(env, wt); why != "" {
		fmt.Fprintf(stderr, "%s: %s — no command ran\n", name, why)
		core.Reason(env, "workspace-not-loaded")
		return "", false
	}
	root := env.Getenv("TMPDIR")
	if root == "" {
		root = "/tmp"
	}
	tmp, err := os.MkdirTemp(root, name+".")
	if err != nil {
		fmt.Fprintf(stderr, "%s: cannot create a temporary directory: %v\n", name, err)
		core.Reason(env, "cannot-create-a-temporary-directory")
		return "", false
	}
	return tmp, true
}

// listRun runs one list's commands and prints their report blocks.
type listRun struct {
	list   string
	env    []string // every command's environment, PWD excepted
	tmp    string
	keep   string // git-path flow-verify-failed, "" when git cannot say
	stdout io.Writer
}

// newListRun is list's run in wt; it removes the failure logs an earlier run
// of list kept.
func newListRun(env core.Env, wt, list, tmp string, full bool, stdout io.Writer) listRun {
	verifyFull := "FLOW_VERIFY_FULL="
	if full {
		verifyFull += "1"
	}
	childEnv := core.ChildEnv(env)
	r := listRun{list: list, env: append(childEnv[:len(childEnv):len(childEnv)], verifyFull), tmp: tmp, stdout: stdout}
	keep, _ := core.GitOut(env, "-C", wt, "rev-parse", "--path-format=absolute", "--git-path", "flow-verify-failed")
	if r.keep = strings.TrimSpace(keep); r.keep != "" {
		os.MkdirAll(r.keep, 0o777)
		old, _ := filepath.Glob(filepath.Join(r.keep, list+"-*.log"))
		for _, f := range old {
			os.Remove(f)
		}
	}
	return r
}

// run runs cmds from dir, PWD its logical path, at most jobs at a time, their
// output under tag in r's temporary directory.
func (r listRun) run(tag, dir string, cmds []string, jobs int) []rgtJob {
	argvs := make([][]string, len(cmds))
	for i, c := range cmds {
		argvs[i] = []string{"bash", "-c", c}
	}
	tmp := filepath.Join(r.tmp, tag)
	os.MkdirAll(tmp, 0o777)
	return rgtRun(context.Background(), argvs, jobs, tmp, dir, append(r.env[:len(r.env):len(r.env)], "PWD="+dir))
}

// report prints one command's block; suffix ends its kept log's basename.
func (r listRun) report(shown string, job rgtJob, suffix string) {
	fmt.Fprintf(r.stdout, "- `%s` — exit %d\n", shown, job.rc)
	out, _ := os.ReadFile(job.out)
	var lines []string
	if len(out) > 0 {
		lines = strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	}
	if n := len(lines); n > 20 {
		fmt.Fprintf(r.stdout, "  (truncated — last 20 of %d lines)\n", n)
		lines = lines[n-20:]
	}
	for _, l := range lines {
		fmt.Fprintf(r.stdout, "  %s\n", l)
	}
	if rvlRace(out) {
		fmt.Fprintln(r.stdout, "  data race — never environmental")
	}
	if job.rc != 0 && r.keep != "" {
		log := filepath.Join(r.keep, r.list+"-"+suffix+".log")
		os.WriteFile(log, out, 0o666)
		fmt.Fprintf(r.stdout, "  full output: %s\n", log)
	}
}

// rgtJob is one command's run: its exit code and the file its merged
// stdout+stderr was captured into.
type rgtJob struct {
	rc  int
	out string
}

// rvlRace reports whether a command's output carries a data race.
func rvlRace(out []byte) bool {
	return bytes.Contains(out, []byte("WARNING: DATA RACE")) || bytes.Contains(out, []byte("race detected during execution of test"))
}

// rgtCmd is the list command rgtExec runs; the alias lets tests name the
// type without importing os/exec.
type rgtCmd = exec.Cmd

// rgtExec runs one list command to its exit code: the process boundary
// rgtRun's units replace, since a list command is a process group the guard
// stops on a signal, not a run-to-completion env.Exec call.
var rgtExec = func(cmd *rgtCmd) int { return core.ExitCode(cmd.Run()) }

// rgtRun runs each argv in dir, at most jobs at a time, starting them in list
// order, stdin /dev/null, each in its own process group; results are indexed
// by list position. stdout and stderr share one capture file, so a background
// process a command leaves holding its output never delays the run. When the
// guard is told to stop (SIGTERM, SIGINT, SIGHUP) it stops every group still
// running before it dies of that signal itself: a `kill` of the guard
// otherwise orphans its `verify` row's Playwright run.
func rgtRun(ctx context.Context, argvs [][]string, jobs int, tmpDir, dir string, childEnv []string) []rgtJob {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	got := make(chan os.Signal, 1)
	go func() {
		select {
		case s := <-stop:
			cancel()
			got <- s
		case <-ctx.Done():
			got <- nil
		}
	}()
	results := make([]rgtJob, len(argvs))
	sem := make(chan struct{}, jobs)
	var wg sync.WaitGroup
	for i, argv := range argvs {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			r := &results[i]
			r.out = filepath.Join(tmpDir, strconv.Itoa(i)+".out")
			f, err := os.Create(r.out)
			if err != nil {
				r.rc = 126
				return
			}
			defer f.Close()
			cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
			cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, childEnv, f, f
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
			cmd.WaitDelay = 10 * time.Second
			r.rc = rgtExec(cmd)
		}()
	}
	wg.Wait()
	cancel()
	signal.Stop(stop)
	s := <-got
	if s == nil {
		select {
		case s = <-stop: // arrived as the last command ended
		default:
		}
	}
	if s != nil {
		_ = syscall.Kill(os.Getpid(), s.(syscall.Signal)) // the default action, now Stop restored it
		time.Sleep(time.Minute)
	}
	return results
}
