package proc

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	EnableWatcher()
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "__proc-watch":
			WatchMain()
			return
		case "__proc-helper":
			os.Exit(helperMain(os.Args[2:]))
		case "__proc-sub":
			os.Exit(subMain(os.Args[2:]))
		}
	}
	os.Exit(m.Run())
}

func helperMain(args []string) int {
	if len(args) == 0 {
		return 2
	}
	switch args[0] {
	case "sleep":
		sec, _ := strconv.Atoi(args[1])
		time.Sleep(time.Duration(sec) * time.Second)
		return 0
	case "spawn-grandchild":
		spawnSleeping(args[1])
		return 0
	case "spawn-and-wait":
		spawnSleeping(args[1])
		time.Sleep(60 * time.Second)
		return 0
	case "signal-trap":
		return signalTrapHelper(args[1], args[2])
	case "echo":
		if len(args) > 1 {
			_, _ = os.Stdout.WriteString(args[1])
		}
		return 0
	}
	return 2
}

func subMain(args []string) int {
	if len(args) == 0 {
		return 2
	}
	switch args[0] {
	case "run":
		cmd := exec.Command(os.Args[0], "__proc-helper", "spawn-and-wait", args[1])
		if err := Run(cmd); err != nil {
			return 1
		}
		return 0
	case "interactive":
		cmd := exec.Command(os.Args[0], "__proc-helper", "signal-trap", args[1], args[2])
		if err := RunInteractive(cmd); err != nil {
			return 1
		}
		return 0
	}
	return 2
}

func signalTrapHelper(marker, ready string) int {
	ch := make(chan os.Signal, 1)
	notifyTermSignals(ch)
	_ = os.WriteFile(ready, []byte(strconv.Itoa(os.Getpid())), 0644)
	<-ch
	_ = os.WriteFile(marker, []byte("ok"), 0644)
	return 0
}

// spawnSleeping starts a raw (unsupervised) grandchild in the same process
// group / Job and records its pid; the helper itself does not wait for it.
func spawnSleeping(pidFile string) {
	c := exec.Command(os.Args[0], "__proc-helper", "sleep", "60")
	if err := c.Start(); err != nil {
		return
	}
	_ = os.WriteFile(pidFile, []byte(strconv.Itoa(c.Process.Pid)), 0644)
}

func readPidFile(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(path)
		if err == nil {
			s := strings.TrimSpace(string(raw))
			if s != "" {
				if pid, err := strconv.Atoi(s); err == nil && pid > 0 {
					return pid
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("pid file %s not written", path)
	return 0
}

func waitGone(t *testing.T, pid int, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !pidAlive(pid) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return !pidAlive(pid)
}

func TestRunKillsGrandchild(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "gc.pid")
	cmd := exec.Command(os.Args[0], "__proc-helper", "spawn-grandchild", pidFile)
	if err := Run(cmd); err != nil {
		t.Fatalf("Run: %v", err)
	}
	pid := readPidFile(t, pidFile)
	if !waitGone(t, pid, 3*time.Second) {
		t.Fatalf("grandchild %d still alive after Run returned", pid)
	}
}

func TestRunTimeoutKillsTree(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "gc.pid")
	cmd := exec.Command(os.Args[0], "__proc-helper", "spawn-and-wait", pidFile)
	timedOut, _ := RunTimeout(cmd, 800*time.Millisecond)
	if !timedOut {
		t.Fatalf("expected timeout")
	}
	pid := readPidFile(t, pidFile)
	if !waitGone(t, pid, 3*time.Second) {
		t.Fatalf("grandchild %d still alive after timeout", pid)
	}
}

func TestHardKillCleansTree(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "gc.pid")
	sub := exec.Command(os.Args[0], "__proc-sub", "run", pidFile)
	if err := sub.Start(); err != nil {
		t.Fatalf("start sub: %v", err)
	}
	pid := readPidFile(t, pidFile)
	// Give the sub-supervisor time to register the group with its watcher
	// (Unix) or finish job assignment (Windows).
	time.Sleep(150 * time.Millisecond)
	if err := sub.Process.Kill(); err != nil {
		t.Fatalf("kill sub: %v", err)
	}
	_ = sub.Wait()
	if !waitGone(t, pid, 5*time.Second) {
		t.Fatalf("grandchild %d survived hard-killed supervisor", pid)
	}
}

func TestOutputCapturesStdout(t *testing.T) {
	out, err := Output(exec.Command(os.Args[0], "__proc-helper", "echo", "hello"))
	if err != nil {
		t.Fatalf("Output: %v", err)
	}
	if strings.TrimSpace(string(out)) != "hello" {
		t.Fatalf("Output = %q, want hello", out)
	}
}
