//go:build !unix && !windows

package proc

import (
	"os"
	"os/signal"
)

func pidAlive(pid int) bool { return false }

func notifyTermSignals(ch chan<- os.Signal) { signal.Notify(ch, os.Interrupt) }
