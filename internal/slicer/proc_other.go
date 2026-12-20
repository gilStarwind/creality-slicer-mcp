//go:build !windows

package slicer

import (
	"os"
	"os/exec"
	"syscall"
)

// processTree ends a child and everything it started by running the child in
// its own process group and killing the group.
type processTree struct{}

func newProcessTree() *processTree { return &processTree{} }

func (t *processTree) configure(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func (t *processTree) attach(*exec.Cmd) {}

func (t *processTree) kill(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		return cmd.Process.Kill()
	}
	return nil
}

func (t *processTree) close() {}

// exitStatusOf reports how a process ended: a signal death is Signaled with
// the signal number (and exit code 0); otherwise the 0-255 exit status is
// normalized to the signed code the CLI returned.
func exitStatusOf(state *os.ProcessState) (code int32, sig int, signaled bool) {
	if ws, ok := state.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 0, int(ws.Signal()), true
	}
	return unixExitCode(state.ExitCode()), 0, false
}
