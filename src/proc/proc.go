// Package proc launches external child processes with process-tree supervision.
//
// Every child started through this package is placed in its own process group
// (Unix) or Job Object (Windows) and is torn down together with its whole
// descendant tree when the child exits, times out, or when the parent `no`
// process dies. This is what keeps `no run`, `no test` and build tools
// (clang / opt / llc) from leaving reparented orphan processes behind.
package proc

import (
	"bytes"
	"errors"
	"os/exec"
	"time"
)

// watcherEnabled is set by binaries that actually implement the hidden
// "__proc-watch" entry point (cmd/no, cmd/lsp). Test binaries and embedders
// that do not opt in skip spawning the watcher instead of re-executing
// themselves with an unknown argument.
var watcherEnabled bool

// EnableWatcher marks the current executable as supporting the hidden
// "__proc-watch" helper mode. Call it once at startup, right after handling
// the hidden entry itself.
func EnableWatcher() { watcherEnabled = true }

// Options controls how a supervised child is run.
type Options struct {
	// Interactive enables terminal foreground handoff and signal forwarding
	// (used by `no run` so programs can read stdin and handle Ctrl-C).
	Interactive bool
	// Timeout > 0 kills the child tree if it does not finish in time.
	Timeout time.Duration
}

// Result is the outcome of a supervised run.
type Result struct {
	// Err is the child's wait error (e.g. *exec.ExitError), or a launch error.
	Err error
	// TimedOut reports that the timeout fired and the tree was killed.
	TimedOut bool
}

// Run executes cmd with process-tree supervision and returns its wait error.
func Run(cmd *exec.Cmd) error {
	return run(cmd, Options{}).Err
}

// RunInteractive executes cmd with process-tree supervision plus interactive
// terminal handoff (TTY foreground group, Ctrl-C delivery) where supported.
func RunInteractive(cmd *exec.Cmd) error {
	return run(cmd, Options{Interactive: true}).Err
}

// RunTimeout executes cmd with process-tree supervision and a timeout.
// It reports whether the timeout fired.
func RunTimeout(cmd *exec.Cmd, timeout time.Duration) (bool, error) {
	res := run(cmd, Options{Timeout: timeout})
	return res.TimedOut, res.Err
}

// Output is the supervised equivalent of (*exec.Cmd).Output: it captures
// stdout and attaches captured stderr to *exec.ExitError on failure.
func Output(cmd *exec.Cmd) ([]byte, error) {
	if cmd.Stdout != nil {
		return nil, errors.New("exec: Stdout already set")
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	captureStderr := false
	if cmd.Stderr == nil {
		cmd.Stderr = &stderr
		captureStderr = true
	}
	err := Run(cmd)
	if err != nil && captureStderr {
		if ee, ok := err.(*exec.ExitError); ok {
			ee.Stderr = stderr.Bytes()
		}
	}
	return stdout.Bytes(), err
}

// CombinedOutput is the supervised equivalent of (*exec.Cmd).CombinedOutput.
func CombinedOutput(cmd *exec.Cmd) ([]byte, error) {
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := Run(cmd)
	return buf.Bytes(), err
}
