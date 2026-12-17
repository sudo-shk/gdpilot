//go:build unix

package main

import (
	"os/exec"
	"syscall"
)

// killGroup makes cancellation kill Godot and anything it started.
func killGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
