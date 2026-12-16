//go:build unix

package proc

import (
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

func notifyTermSignals(ch chan<- os.Signal) {
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
}

func TestRunInteractiveForwardsSignal(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker")
	ready := filepath.Join(dir, "ready")
	sub := exec.Command(os.Args[0], "__proc-sub", "interactive", marker, ready)
	if err := sub.Start(); err != nil {
		t.Fatalf("start sub: %v", err)
	}
	pid := readPidFile(t, ready)
	if err := sub.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal sub: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- sub.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("sub exited with %v", err)
		}
	case <-time.After(8 * time.Second):
		_ = sub.Process.Kill()
		t.Fatalf("sub did not exit after SIGTERM")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("child did not receive forwarded signal: %v", err)
	}
	if !waitGone(t, pid, 3*time.Second) {
		t.Fatalf("child %d still alive", pid)
	}
}
