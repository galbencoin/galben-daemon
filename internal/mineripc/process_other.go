//go:build !unix && !windows

package mineripc

import "os/exec"

// isolateWorker does nothing on platforms without process groups.
func isolateWorker(cmd *exec.Cmd) {}
