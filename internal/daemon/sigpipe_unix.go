//go:build unix

package daemon

import (
	"os"
	"os/signal"
	"syscall"
)

// survivePipe keeps the process alive when a write to the standard output or
// error finds a closed pipe. Without it, the first log line after losing the
// parent would end the daemon halfway through its shutdown. The write returns an
// error instead, which the logger ignores.
//
// The channel is never read. Ignoring the signal would also affect the miner,
// because a child process inherits that setting.
func survivePipe() { signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE) }
