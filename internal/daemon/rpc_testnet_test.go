//go:build testnet

// RPC methods served by a running node, and its shutdown order.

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
	"syscall"
	"testing"
	"time"

	"galben.org/node"
	"galben.org/rpc"
)

func TestLocalRPCNodeLifecycle(t *testing.T) {
	t.Run("node", func(t *testing.T) { testLocalRPC(t, false) })
	t.Run("wallet", func(t *testing.T) { testLocalRPC(t, true) })
}

func testLocalRPC(t *testing.T, withWallet bool) {
	socket, file, tokens := rpcTestFiles(t)
	probe, err := net.Listen("unix", filepath.Join(filepath.Dir(socket), "probe"))
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		t.Skip("environment denies Unix sockets: ", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	probe.Close()
	data := filepath.Join(t.TempDir(), "node")
	args, _ := walletNodeArgs(t, data)
	args = append(args, "--rpc", "--rpc-socket", socket, "--rpc-credentials-file", file)
	if withWallet {
		dir := t.TempDir()
		pass := filepath.Join(dir, "password")
		if err := os.WriteFile(pass, []byte("test-wallet-password"), 0600); err != nil {
			t.Fatal(err)
		}
		files := []string{"--wallet", "--wallet-file", filepath.Join(dir, "wallet"), "--wallet-password-file", pass}
		create := []string{"--node=false", "--offline", "--wallet-action=create", "--wallet-recovery-file", filepath.Join(dir, "recovery")}
		var diagnostic bytes.Buffer
		if code := Run(t.Context(), append(create, files...), io.Discard, &diagnostic); code != ExitSuccess {
			t.Fatal(code, diagnostic.String())
		}
		args = append(args, files...)
		args = append(args, "--tx-index", "--address-index")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out, logs bytes.Buffer
	done := make(chan int, 1)
	go func() { done <- Run(ctx, args, &out, &logs) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second}
	deadline := time.Now().Add(10 * time.Second)
	for {
		conn, err := net.Dial("unix", socket)
		if err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("RPC did not become ready")
		}
		time.Sleep(20 * time.Millisecond)
	}
	call := func(token, method string, want int) rpc.Response {
		t.Helper()
		req, err := http.NewRequest("POST", "http://local"+rpc.Path, strings.NewReader(`{"version":1,"method":"`+method+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tokens[token])
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var reply rpc.Response
		if err := json.NewDecoder(res.Body).Decode(&reply); err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != want || reply.Version != rpc.Version {
			t.Fatal(res.StatusCode, reply.Error)
		}
		return reply
	}
	status := call("read", "status", 200)
	raw, err := json.Marshal(status.Result)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot node.Diagnostics
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Network != "testnet" || snapshot.Height != 0 || snapshot.Genesis == "" || snapshot.Tip != snapshot.Genesis || len(snapshot.ListenAddresses) == 0 {
		t.Fatal(snapshot)
	}
	for _, method := range []string{"peers", "sync", "blockchain.info", "mempool.info"} {
		call("read", method, 200)
	}
	if r := call("read", "stop", 403); r.Error == nil || r.Error.Code != "forbidden" {
		t.Fatal(r)
	}
	if r := call("read", "mining.status", 403); r.Error == nil {
		t.Fatal(r)
	}
	if r := call("mining", "mining.status", 200); r.Result.(map[string]any)["Enabled"] != false {
		t.Fatal(r)
	}
	if r := call("wallet", "wallet.status", 200); r.Result.(map[string]any)["Enabled"] != withWallet {
		t.Fatal(r)
	}
	if withWallet {
		for _, method := range []string{"wallet.addresses", "wallet.balance", "wallet.history", "wallet.pending"} {
			call("read", method, 403)
			if r := call("wallet", method, 200); r.Error != nil || r.Result == nil {
				t.Fatal(method, r)
			}
		}
	}
	call("stop", "stop", 200)
	select {
	case code := <-done:
		if code != ExitSuccess {
			t.Fatal(code, logs.String())
		}
		done <- code
	case <-time.After(10 * time.Second):
		t.Fatal("RPC stop did not close node")
	}
	if _, err := os.Lstat(socket); !os.IsNotExist(err) {
		t.Fatal("socket remains", err)
	}
	for _, token := range tokens {
		if strings.Contains(logs.String(), token) || strings.Contains(out.String(), token) {
			t.Fatal("credential exposed")
		}
	}
	rpcClose, nodeClose := strings.Index(logs.String(), "Local RPC closed"), strings.Index(logs.String(), "Closing node")
	if rpcClose < 0 || nodeClose < rpcClose {
		t.Fatal("incorrect shutdown order")
	}
	// Restart the same persisted node without RPC.
	restart, _ := walletNodeArgs(t, data)
	restartCtx, stop := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer stop()
	if code := Run(restartCtx, restart, io.Discard, io.Discard); code != ExitSuccess {
		t.Fatal("RPC-disabled restart", code)
	}
	if _, err := os.Lstat(socket); !os.IsNotExist(err) {
		t.Fatal("disabled RPC created socket")
	}
}

func TestRPCNodeMethods(t *testing.T) {
	_, cfg := walletNodeArgs(t, filepath.Join(t.TempDir(), "node"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n, err := node.Open(ctx, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	handler := rpcRequestHandler(arguments{}, n, nil)
	for _, method := range []string{"status", "peers", "sync", "blockchain.info", "mempool.info", "mining.status", "wallet.status"} {
		value, err := handler(ctx, rpc.Request{Version: rpc.Version, Method: method})
		if err != nil || value == nil {
			t.Fatal(method, err)
		}
		actual, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if method == "status" {
			var d node.Diagnostics
			if err := json.Unmarshal(actual, &d); err != nil {
				t.Fatal(err)
			}
			if d.Network != "testnet" || d.Height != 0 || d.Genesis == "" || d.Tip != d.Genesis || len(d.ListenAddresses) == 0 {
				t.Fatal(d)
			}
		}
		if method == "blockchain.info" {
			var d node.Diagnostics
			if err := json.Unmarshal(actual, &d); err != nil || d.Height != 0 || d.Genesis == "" || d.Tip != d.Genesis {
				t.Fatal(d, err)
			}
		}
		if method == "mining.status" || method == "wallet.status" {
			if string(actual) != `{"Enabled":false}` {
				t.Fatal(method, string(actual))
			}
		}
	}
	cancel()
	if _, err := handler(ctx, rpc.Request{Version: rpc.Version, Method: "status"}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// When the execution environment denies Unix sockets, a failed RPC startup
// must not leave a node running or reveal credentials.
func TestRPCDeniedTransportCleanup(t *testing.T) {
	socket, file, tokens := rpcTestFiles(t)
	probe, err := net.Listen("unix", filepath.Join(filepath.Dir(socket), "probe"))
	if err == nil {
		probe.Close()
		t.Skip("Unix sockets available; covered by TestLocalRPCNodeLifecycle")
	}
	if !errors.Is(err, syscall.EPERM) && !errors.Is(err, syscall.EACCES) {
		t.Fatal(err)
	}
	data := filepath.Join(t.TempDir(), "node")
	args, _ := walletNodeArgs(t, data)
	args = append(args, "--rpc", "--rpc-socket", socket, "--rpc-credentials-file", file)
	var out, logs bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if code := Run(ctx, args, &out, &logs); code != ExitOperational {
		t.Fatal(code, logs.String())
	}
	for _, token := range tokens {
		if strings.Contains(logs.String(), token) || strings.Contains(out.String(), token) {
			t.Fatal("credential exposed")
		}
	}
	if !strings.Contains(logs.String(), "Start RPC failed") || !strings.Contains(logs.String(), "Node closed") {
		t.Fatal("failed startup did not close node")
	}
	if _, err := os.Lstat(socket); !os.IsNotExist(err) {
		t.Fatal("failed startup left socket", err)
	}
}
