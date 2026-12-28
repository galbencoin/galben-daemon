//go:build !unix

package mineripc

import "os/exec"

func isolateWorker(cmd *exec.Cmd) {}
