//go:build testnet && !windows

package daemon

import (
	"context"
	"net"
	"path/filepath"
)

// dialRPC connects to the socket of the daemon.
func dialRPC(ctx context.Context, socket string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "unix", socket)
}

// probeRPC reports whether the environment allows new sockets.
func probeRPC(socket string) error {
	l, err := net.Listen("unix", filepath.Join(filepath.Dir(socket), "probe"))
	if err != nil {
		return err
	}
	return l.Close()
}
