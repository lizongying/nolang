//go:build windows

package proc

import (
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modNtdll            = windows.NewLazySystemDLL("ntdll.dll")
	procNtResumeProcess = modNtdll.NewProc("NtResumeProcess")
)

// WatchMain is a no-op on Windows: Job Objects provide kernel-enforced
// kill-on-close semantics without a helper process.
func WatchMain() {}

func run(cmd *exec.Cmd, opts Options) Result {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return Result{Err: err}
	}
	defer windows.CloseHandle(job)

	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		return Result{Err: err}
	}

	var sigCh chan os.Signal
	if opts.Interactive {
		sigCh = make(chan os.Signal, 4)
		signal.Notify(sigCh, os.Interrupt)
		defer signal.Stop(sigCh)
	}

	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	// Start suspended so the process cannot fork before it joins the job.
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	if err := cmd.Start(); err != nil {
		return Result{Err: err}
	}

	h, err := windows.OpenProcess(
		windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_SUSPEND_RESUME,
		false,
		uint32(cmd.Process.Pid),
	)
	if err == nil {
		err = windows.AssignProcessToJobObject(job, h)
	}
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if h != 0 {
			windows.CloseHandle(h)
		}
		return Result{Err: err}
	}
	r1, _, e1 := procNtResumeProcess.Call(uintptr(h))
	windows.CloseHandle(h)
	if r1 != 0 {
		_ = windows.TerminateJobObject(job, 1)
		_ = cmd.Wait()
		return Result{Err: e1}
	}

	var (
		waitErr  error
		timedOut bool
	)
	if opts.Interactive {
		waitErr = waitInteractive(cmd, job, sigCh)
	} else if opts.Timeout > 0 {
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		timer := time.NewTimer(opts.Timeout)
		select {
		case waitErr = <-done:
			timer.Stop()
		case <-timer.C:
			timedOut = true
			_ = windows.TerminateJobObject(job, 1)
			waitErr = <-done
		}
	} else {
		waitErr = cmd.Wait()
	}

	// Kill any descendants still inside the job before we return (tmpDir
	// cleanup on Windows needs the executable handles released).
	_ = windows.TerminateJobObject(job, 1)
	return Result{Err: waitErr, TimedOut: timedOut}
}

func waitInteractive(cmd *exec.Cmd, job windows.Handle, sigCh <-chan os.Signal) error {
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
		case <-sigCh:
			// The console delivers Ctrl-C to the child directly; give it a
			// grace window to exit cleanly before terminating the job.
			if timer == nil {
				timer = time.NewTimer(5 * time.Second)
				grace = timer.C
			} else {
				_ = windows.TerminateJobObject(job, 1)
			}
		case <-grace:
			_ = windows.TerminateJobObject(job, 1)
			grace = nil
		}
	}
}
