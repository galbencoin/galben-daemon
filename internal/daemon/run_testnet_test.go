//go:build testnet

package daemon

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"galben.org/node"
)

func TestForegroundShutdown(t *testing.T) {
	l, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	args := []string{"--data-dir", dir, "--min-free-disk-gib=0", "--db-cache-mib=4", fmt.Sprintf("--p2p-port=%d", port)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	var out, stderr bytes.Buffer
	go func() { done <- Run(ctx, args, &out, &stderr) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		select {
		case code := <-done:
			t.Fatal("exited before cancellation", code, stderr.String())
		default:
		}
		conn, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", port), 20*time.Millisecond)
		if err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("node did not listen")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case code := <-done:
		if code != ExitSuccess || out.Len() != 0 || stderr.Len() != 0 {
			t.Fatal(code, out.String(), stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("shutdown did not complete")
	}
	if _, err := os.Stat(filepath.Join(dir, "testnet", "peer.key")); err != nil {
		t.Fatal(err)
	}
	c, err := node.DefaultConfig()
	if err != nil {
		t.Fatal(err)
	}
	c.DataDir, c.MinFreeDiskGiB, c.DBCacheMiB, c.P2P.Port = dir, 0, 4, port
	n, err := node.Open(context.Background(), c, nil)
	if err != nil {
		t.Fatal("resources not released:", err)
	}
	defer n.Close()
	if n.Diagnostics().Height != 0 {
		t.Fatal(n.Diagnostics())
	}
}
