//go:build testnet && unix

// The daemon must exit when the node stops by itself.

package daemon

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"galben.org/node"
)

// A supervisor can only restart the daemon if the process ends.
func TestNodeStopEndsDaemon(t *testing.T) {
	previous := nodeStopped
	t.Cleanup(func() { nodeStopped = previous })
	for _, mode := range []string{"node", "mining", "wallet", "rpc"} {
		for _, failure := range []bool{true, false} {
			name := mode + " requested stop"
			if failure {
				name = mode + " storage failure"
			}
			t.Run(name, func(t *testing.T) {
				stopped := make(chan struct{})
				nodeStopped = func(*node.Node) <-chan struct{} { return stopped }
				args, _ := walletNodeArgs(t, filepath.Join(t.TempDir(), "node"))
				ready := "Node started"
				switch mode {
				case "mining":
					path, _ := workerProgram(t, "solve")
					args = append(args, "--mining", "--mining-allow-offline", "--miner-path", path, "--mining-address", payoutAddress)
					ready = "Miner worker started"
				case "wallet":
					dir := t.TempDir()
					pass := filepath.Join(dir, "password")
					if err := os.WriteFile(pass, []byte("test-wallet-password"), 0600); err != nil {
						t.Fatal(err)
					}
					files := []string{"--wallet", "--wallet-file", filepath.Join(dir, "wallet"), "--wallet-password-file", pass}
					create := append([]string{"--node=false", "--offline", "--wallet-action=create", "--wallet-recovery-file", filepath.Join(dir, "recovery")}, files...)
					if code := Run(t.Context(), create, io.Discard, io.Discard); code != ExitSuccess {
						t.Fatal("wallet fixture", code)
					}
					args = append(args, files...)
					ready = "Wallet opened"
				case "rpc":
					socket, file, _ := rpcTestFiles(t)
					probe, err := net.Listen("unix", filepath.Join(filepath.Dir(socket), "probe"))
					if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
						t.Skip("environment denies Unix sockets: ", err)
					}
					if err != nil {
						t.Fatal(err)
					}
					probe.Close()
					args = append(args, "--rpc", "--rpc-socket", socket, "--rpc-credentials-file", file)
					ready = "Local RPC started"
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var out bytes.Buffer
				var logs lockedBuffer
				done := make(chan int, 1)
				go func() { done <- Run(ctx, args, &out, &logs) }()
				waitMining(t, ready, func() bool { return strings.Contains(logs.String(), ready) })
				want := ExitSuccess
				if failure {
					want = ExitOperational
					close(stopped)
				} else {
					cancel()
				}
				select {
				case code := <-done:
					if code != want || strings.Contains(logs.String(), "Node stopped after a storage failure") != failure || !strings.Contains(logs.String(), "Node closed") {
						t.Fatal(code, logs.String())
					}
				case <-time.After(10 * time.Second):
					t.Fatal("daemon still running", logs.String())
				}
			})
		}
	}
}
