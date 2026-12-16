//go:build unix

package proc

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// ---- watcher: a detached helper process that kills registered groups when
// the parent `no` process dies (including SIGKILL / crash, where no cleanup
// code can run). It re-execs the current binary with the hidden
// "__proc-watch" argument and reads control lines from fd 3:
//
//	A <pgid>   register a process group
//	D <pgid>   unregister it (already reaped and killed)
//
// EOF on the control pipe means the parent died; every still-registered
// group gets SIGKILLed.

type watcherSession struct {
	mu     sync.Mutex
	ctrl   *os.File
	active bool
}

var (
	watcherOnce sync.Once
	watcherSess watcherSession
)

func ensureWatcher() *watcherSession {
	watcherOnce.Do(startWatcher)
	return &watcherSess
}

func startWatcher() {
	if !watcherEnabled {
		return
	}
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return
	}
	ctrlR, ctrlW, err := os.Pipe()
	if err != nil {
		return
	}
	readyR, readyW, err := os.Pipe()
	if err != nil {
		ctrlR.Close()
		ctrlW.Close()
		return
	}
	cmd := exec.Command(exe, "__proc-watch")
	cmd.ExtraFiles = []*os.File{ctrlR, readyW}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// Stdin/Stdout/Stderr stay nil -> /dev/null, so the watcher never holds
	// the caller's pipes open (otherwise `out=$(no ...)` would block).
	if err := cmd.Start(); err != nil {
		ctrlR.Close()
		ctrlW.Close()
		readyR.Close()
		readyW.Close()
		return
	}
	ctrlR.Close()
	readyW.Close()
	// Reap the watcher when it eventually exits (normally after we exit).
	go func() { _ = cmd.Wait() }()

	// Wait for the watcher's ready byte; if the executable has no watcher
	// entry (e.g. a `go test` binary without TestMain hook) degrade cleanly.
	ready := make(chan bool, 1)
	go func() {
		buf := make([]byte, 1)
		n, rerr := readyR.Read(buf)
		ready <- rerr == nil && n == 1 && buf[0] == 'R'
	}()
	ok := false
	select {
	case ok = <-ready:
	case <-time.After(2 * time.Second):
		ok = false
	}
	readyR.Close()
	if !ok {
		ctrlW.Close()
		return
	}
	watcherSess.ctrl = ctrlW
	watcherSess.active = true
}

func (s *watcherSession) register(pgid int) {
	if pgid <= 1 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.active || s.ctrl == nil {
		return
	}
	if _, err := fmt.Fprintf(s.ctrl, "A %d\n", pgid); err != nil {
		s.active = false
		s.ctrl.Close()
		s.ctrl = nil
	}
}

func (s *watcherSession) unregister(pgid int) {
	if pgid <= 1 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.active || s.ctrl == nil {
		return
	}
	if _, err := fmt.Fprintf(s.ctrl, "D %d\n", pgid); err != nil {
		s.active = false
		s.ctrl.Close()
		s.ctrl = nil
	}
}

// WatchMain is the hidden watcher entry point. It must be called at the very
// top of main() when os.Args[1] == "__proc-watch".
func WatchMain() {
	signal.Ignore(syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	if ready := os.NewFile(4, "proc-watch-ready"); ready != nil {
		_, _ = ready.Write([]byte{'R'})
		_ = ready.Close()
	}
	ctrl := os.NewFile(3, "proc-watch-ctrl")
	if ctrl == nil {
		return
	}
	defer ctrl.Close()
	groups := make(map[int]struct{})
	r := bufio.NewReader(ctrl)
	for {
		line, err := r.ReadString('\n')
		if len(line) > 0 {
			handleWatchLine(strings.TrimSpace(line), groups)
		}
		if err != nil {
			break
		}
	}
	for pgid := range groups {
		killGroupAndWait(pgid)
	}
}

func handleWatchLine(line string, groups map[int]struct{}) {
	if len(line) < 3 {
		return
	}
	pgid, err := strconv.Atoi(strings.TrimSpace(line[2:]))
	if err != nil || pgid <= 1 {
		return
	}
	switch line[0] {
	case 'A':
		groups[pgid] = struct{}{}
	case 'D':
		delete(groups, pgid)
	}
}

// killGroupAndWait SIGKILLs the whole process group and polls until it is
// gone (or a short grace deadline expires, so a stuck D-state process cannot
// hang cleanup forever).
func killGroupAndWait(pgid int) {
	if pgid <= 1 {
		return
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		if err := syscall.Kill(-pgid, 0); err != nil {
			return
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func run(cmd *exec.Cmd, opts Options) Result {
	sp := cmd.SysProcAttr
	if sp == nil {
		sp = &syscall.SysProcAttr{}
		cmd.SysProcAttr = sp
	}
	ttyFd := -1
	handedOff := false
	if opts.Interactive {
		ttyFd = findTTY(cmd)
	}
	sp.Setpgid = true
	if ttyFd >= 0 {
		signal.Ignore(syscall.SIGTTOU)
		// Only hand the terminal to the child when we currently own the
		// foreground; otherwise TIOCSPGRP would fail in the child's exec path.
		if tcgetpgrp(ttyFd) == syscall.Getpgrp() {
			sp.Foreground = true
			sp.Ctty = ttyFd
			handedOff = true
		}
	}

	// Install the signal handler before Start so a signal arriving right
	// after the child begins running is still forwarded, not fatal to `no`.
	var sigCh chan os.Signal
	if opts.Interactive {
		sigCh = make(chan os.Signal, 4)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
		defer signal.Stop(sigCh)
	}

	if err := cmd.Start(); err != nil {
		return Result{Err: err}
	}
	pgid := cmd.Process.Pid
	sess := ensureWatcher()
	sess.register(pgid)

	var (
		waitErr  error
		timedOut bool
	)
	switch {
	case opts.Interactive:
		waitErr = waitInteractive(cmd, pgid, sigCh)
	case opts.Timeout > 0:
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		timer := time.NewTimer(opts.Timeout)
		select {
		case waitErr = <-done:
			timer.Stop()
		case <-timer.C:
			timedOut = true
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			waitErr = <-done
		}
	default:
		waitErr = cmd.Wait()
	}

	// Give the terminal back to `no` as soon as the direct child is gone.
	if handedOff {
		restoreForeground(ttyFd)
	}
	// Whatever happened, no descendant of this run may survive: `pr` forks
	// copies of the artifact into the same process group.
	killGroupAndWait(pgid)
	sess.unregister(pgid)
	return Result{Err: waitErr, TimedOut: timedOut}
}

func waitInteractive(cmd *exec.Cmd, pgid int, sigCh <-chan os.Signal) error {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	var timer *time.Timer
	var grace <-chan time.Time
	for {
		select {
		case err := <-done:
			if timer != nil {
				timer.Stop()
			}
			return err
		case sig := <-sigCh:
			if s, ok := sig.(syscall.Signal); ok {
				_ = syscall.Kill(-pgid, s)
			} else {
				_ = syscall.Kill(-pgid, syscall.SIGTERM)
			}
			if timer == nil {
				timer = time.NewTimer(5 * time.Second)
				grace = timer.C
			} else {
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
			}
		case <-grace:
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			grace = nil
		}
	}
}

func findTTY(cmd *exec.Cmd) int {
	if f, ok := cmd.Stdin.(*os.File); ok && f != nil && isTTY(int(f.Fd())) {
		return int(f.Fd())
	}
	if f, ok := cmd.Stdout.(*os.File); ok && f != nil && isTTY(int(f.Fd())) {
		return int(f.Fd())
	}
	if f, ok := cmd.Stderr.(*os.File); ok && f != nil && isTTY(int(f.Fd())) {
		return int(f.Fd())
	}
	return -1
}

func isTTY(fd int) bool {
	var ws [4]uint16
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(syscall.TIOCGWINSZ), uintptr(unsafe.Pointer(&ws)))
	return errno == 0
}

func tcgetpgrp(fd int) int {
	var pgrp int32
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(syscall.TIOCGPGRP), uintptr(unsafe.Pointer(&pgrp)))
	if errno != 0 {
		return -1
	}
	return int(pgrp)
}

func restoreForeground(fd int) {
	pgrp := int32(syscall.Getpgrp())
	_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(syscall.TIOCSPGRP), uintptr(unsafe.Pointer(&pgrp)))
}
