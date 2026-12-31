//go:build testnet

package daemon

import (
	"context"
	"net"

	"github.com/Microsoft/go-winio"
)

// dialRPC connects to the pipe of the daemon.
func dialRPC(ctx context.Context, socket string) (net.Conn, error) {
	return winio.DialPipeContext(ctx, socket)
}

// probeRPC does nothing, because any user can create a named pipe.
func probeRPC(string) error { return nil }
