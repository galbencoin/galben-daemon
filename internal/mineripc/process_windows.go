package mineripc

import (
	"os/exec"
	"syscall"
)

// Let the daemon translate terminal interrupts into an IPC shutdown. A new
// process group does not receive Ctrl+C.
func isolateWorker(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}
