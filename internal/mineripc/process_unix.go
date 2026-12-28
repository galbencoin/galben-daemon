//go:build unix

package mineripc

import (
	"os/exec"
	"syscall"
)

// Let the daemon translate terminal interrupts into an IPC shutdown.
func isolateWorker(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}
