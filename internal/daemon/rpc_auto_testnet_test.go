//go:build testnet

// Requests to a daemon that is still opening its node.

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"galben.org/node"
	"galben.org/rpc"
)

// waitFor repeats a check until it succeeds.
func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !f(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timeout:", what)
		}
	}
}

// skipWithoutSockets ends the test if the environment denies local sockets.
func skipWithoutSockets(t *testing.T) {
	t.Helper()
	socket, _, _ := rpcTestFiles(t)
	if err := probeRPC(socket); err != nil {
		t.Skip("environment denies local sockets: ", err)
	}
}

// callRPC sends one request with the token of a permission.
func callRPC(ctx context.Context, c rpc.Connection, role rpc.Permission, method, params string) (rpc.Response, error) {
	var reply rpc.Response
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return dialRPC(ctx, c.Endpoint) }}
	defer transport.CloseIdleConnections()
	body := `{"version":1,"method":"` + method + `"`
	if params != "" {
		body += `,"params":` + params
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://local"+rpc.Path, strings.NewReader(body+"}"))
	if err != nil {
		return reply, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.Tokens[role])
	res, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		return reply, err
	}
	defer res.Body.Close()
	return reply, json.NewDecoder(res.Body).Decode(&reply)
}

// A client must see the progress of a long opening and be able to stop it.
func TestRPCDuringOpening(t *testing.T) {
	skipWithoutSockets(t)
	previousNode, previousInput := openNode, stdin
	t.Cleanup(func() { openNode, stdin = previousNode, previousInput })
	openNode = func(ctx context.Context, _ node.Config, o node.Options) (*node.Node, error) {
		o.Progress(node.StageRebuildingIndexes, 30, 120)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	for _, end := range []string{"stop", "stdin"} {
		t.Run(end, func(t *testing.T) {
			input, writer := io.Pipe()
			defer writer.Close()
			stdin = input
			data := t.TempDir()
			var out bytes.Buffer
			var logs lockedBuffer
			done := make(chan int, 1)
			go func() {
				done <- Run(t.Context(), []string{"--data-dir", data, "--rpc-auto", "--wallet", "--stop-on-stdin-eof", "--log-level=info"}, &out, &logs)
			}()
			dir := filepath.Join(data, node.CompiledNetwork(), "rpc")
			waitFor(t, "RPC", func() bool { _, err := os.Stat(filepath.Join(dir, rpc.ConnectionFile)); return err == nil })
			c := readConnection(t, dir)
			var r struct {
				State, Network string
				Startup        *startupView
			}
			waitFor(t, "progress", func() bool {
				reply, err := callRPC(t.Context(), c, rpc.Read, "status", "")
				if err != nil || reply.Error != nil {
					t.Fatal(reply.Error, err)
				}
				raw, _ := json.Marshal(reply.Result)
				if err := json.Unmarshal(raw, &r); err != nil {
					t.Fatal(err)
				}
				return r.Startup != nil && r.Startup.Stage == "rebuilding_indexes"
			})
			if r.State != "Starting" || r.Network != node.CompiledNetwork() || r.Startup.Done != 30 || r.Startup.Total != 120 || r.Startup.Percent == nil || *r.Startup.Percent != 25 {
				t.Fatal(r, r.Startup)
			}
			for method, role := range map[string]rpc.Permission{"peers": rpc.Read, "genesis.status": rpc.Read, "mining.status": rpc.Mining, "wallet.status": rpc.Wallet, "wallet.mnemonic": rpc.Spend} {
				if reply, err := callRPC(t.Context(), c, role, method, ""); err != nil || reply.Error == nil || reply.Error.Code != rpc.CodeStarting {
					t.Fatal(method, reply.Error, err)
				}
			}
			if end == "stop" {
				if reply, err := callRPC(t.Context(), c, rpc.Stop, "stop", ""); err != nil || reply.Error != nil {
					t.Fatal(reply.Error, err)
				}
			} else {
				writer.Close()
			}
			select {
			case code := <-done:
				if code != ExitSuccess {
					t.Fatal(code, logs.String())
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the daemon did not stop")
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 || entries[0].Name() != rpcLockFile {
				t.Fatal("files left", entries, err)
			}
			for _, token := range c.Tokens {
				if strings.Contains(logs.String(), token) {
					t.Fatal("token in the log")
				}
			}
		})
	}
}

// The last error line of a failed start must have the code.
func TestStartupFailureCode(t *testing.T) {
	skipWithoutSockets(t)
	previous := openNode
	t.Cleanup(func() { openNode = previous })
	openNode = func(context.Context, node.Config, node.Options) (*node.Node, error) {
		return nil, errors.New("lock node directory private-value: busy")
	}
	var out, logs bytes.Buffer
	args := []string{"--data-dir", t.TempDir(), "--log-format=json", "--log-level=info", "--rpc-auto"}
	if code := Run(t.Context(), args, &out, &logs); code != ExitOperational {
		t.Fatal(code, logs.String())
	}
	var last usageRecord
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var r usageRecord
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(line, err)
		}
		if r.Level == "ERROR" {
			last = r
		}
	}
	if last.Code != "directory_locked" || strings.Contains(logs.String(), "private-value") {
		t.Fatal(logs.String())
	}
}
