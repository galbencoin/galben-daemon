//go:build testnet

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"galben.org/node"
)

func TestForegroundShutdown(t *testing.T) {
	for _, level := range []string{"", "info", "debug", "error"} {
		t.Run(level, func(t *testing.T) { testForegroundShutdown(t, level) })
	}
}

func testForegroundShutdown(t *testing.T, level string) {
	t.Setenv("GALBEN_PASSWORD", "private-password-marker")
	t.Setenv("GALBEN_SEED", "private-seed-marker")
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
	if level != "" {
		args = append(args, "--node=true", "--wallet=false", "--mining=false", "--rpc=false")
		args = append(args, "--log-level", level, "--log-format", "json")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	var out bytes.Buffer
	var stderr lockedBuffer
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
			if level != "info" && level != "debug" || strings.Contains(stderr.String(), "Node started") {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("node did not listen")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case code := <-done:
		if code != ExitSuccess || out.Len() != 0 || strings.Contains(stderr.String(), "private-password-marker") || strings.Contains(stderr.String(), "private-seed-marker") {
			t.Fatal(code, out.String(), stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("shutdown did not complete")
	}
	if level == "" {
		if strings.Contains(stderr.String(), "level=INFO") || strings.Contains(stderr.String(), "level=DEBUG") {
			t.Fatal(stderr.String())
		}
	} else {
		var started, closed bool
		for _, line := range strings.Split(strings.TrimSpace(stderr.String()), "\n") {
			if line == "" {
				continue
			}
			var row struct {
				Level, Msg, Component, Network string
				PeerID                         string `json:"peer_id"`
				Addresses                      []string
				Height                         *uint64
			}
			if err := json.Unmarshal([]byte(line), &row); err != nil || row.Component == "" {
				t.Fatal(line, err)
			}
			if level == "error" && row.Level != "ERROR" {
				t.Fatal(line)
			}
			if row.Msg == "Node started" {
				started = row.Network == "testnet" && row.PeerID != "" && len(row.Addresses) != 0 && row.Height != nil && *row.Height == 0
			}
			closed = closed || row.Msg == "Node closed"
		}
		if (level == "info" || level == "debug") && (!started || !closed) {
			t.Fatal(stderr.String())
		}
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

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}
