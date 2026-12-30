// Command galbend runs a Galben node in the foreground.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"galben.org/daemon/internal/daemon"
)

func main() {
	os.Exit(run())
}

// run cancels the daemon on Ctrl+C or SIGTERM and returns the exit code after
// a complete shutdown.
func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return daemon.Run(ctx, os.Args[1:], os.Stdout, os.Stderr)
}
