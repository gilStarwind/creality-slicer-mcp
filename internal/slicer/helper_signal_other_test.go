//go:build !windows

package slicer

import (
	"os"
	"strconv"
	"syscall"
	"time"
)

// helperRaiseSignal kills the helper process with the given signal number.
func helperRaiseSignal(num string) {
	// The runtime re-reads GOTRACEBACK on Setenv: no goroutine dump on a
	// self-inflicted fatal signal.
	_ = os.Setenv("GOTRACEBACK", "none")
	n, err := strconv.Atoi(num)
	if err != nil {
		os.Exit(94)
	}
	_ = syscall.Kill(os.Getpid(), syscall.Signal(n))
	// Safety net: the signal should have ended this process already. If it
	// did not, exit (not signaled) rather than linger.
	time.Sleep(5 * time.Second)
	os.Exit(95)
}
