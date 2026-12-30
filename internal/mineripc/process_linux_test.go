// The worker must run in its own process group.

package mineripc

import (
	"syscall"
	"testing"
)

func TestWorkerProcessGroup(t *testing.T) {
	s, err := mock(t, "gpu", nil)
	if err != nil {
		t.Fatal(err)
	}
	pid := s.cmd.Process.Pid
	if group, err := syscall.Getpgid(pid); err != nil || group != pid {
		t.Fatal("worker did not start in a separate process group", group, err)
	}
	if s.cmd.Stderr != nil {
		t.Fatal("expected default null device")
	}
}
