//go:build !unix && !windows

package proc

import (
	"os/exec"
	"time"
)

// WatchMain is a no-op on platforms without a watcher helper (wasip1).
func WatchMain() {}

func run(cmd *exec.Cmd, opts Options) Result {
	if opts.Timeout > 0 {
		done := make(chan error, 1)
		go func() { done <- cmd.Run() }()
		timer := time.NewTimer(opts.Timeout)
		select {
		case err := <-done:
			timer.Stop()
			return Result{Err: err}
		case <-timer.C:
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			err := <-done
			return Result{Err: err, TimedOut: true}
		}
	}
	return Result{Err: cmd.Run()}
}
