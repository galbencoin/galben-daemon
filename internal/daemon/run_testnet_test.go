//go:build testnet

// Startup and shutdown of a node in the foreground.

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"galben.org/node"
)

func TestForegroundShutdown(t *testing.T) {
	var configs []node.Config
	for _, level := range []string{"", "info", "debug", "error"} {
		dir := t.TempDir()
		t.Run(level, func(t *testing.T) {
			configs = append(configs, testForegroundShutdown(t, level, dir))
		})
	}
	// Local QUIC retains idle UDP sockets until its periodic cleanup.
	// Require reuse of every original port within a single deadline.
	deadline := time.Now().Add(45 * time.Second)
	for _, c := range configs {
		addr := fmt.Sprintf("127.0.0.1:%d", c.P2P.Port)
		for {
			conn, err := net.ListenPacket("udp4", addr)
			if err == nil {
				conn.Close()
				break
			}
			if !errors.Is(err, syscall.EADDRINUSE) || time.Now().After(deadline) {
				t.Fatal("UDP port not released:", err)
			}
			time.Sleep(100 * time.Millisecond)
		}
		n, err := node.Open(context.Background(), c, nil)
		if err != nil {
			t.Fatal("resources not released:", err)
		}
		height := n.Diagnostics().Height
		if err := n.Close(); err != nil || height != 0 {
			t.Fatal(height, err)
		}
	}
}

func testForegroundShutdown(t *testing.T, level, dir string) node.Config {
	t.Setenv("GALBEN_PASSWORD", "private-password-marker")
	t.Setenv("GALBEN_SEED", "private-seed-marker")
	_, c := walletNodeArgs(t, dir)
	port := c.P2P.Port
	args := []string{"--data-dir", dir, "--p2p-local-only", "--p2p-listen-address=127.0.0.1", "--min-free-disk-gib=0", "--db-cache-mib=4", fmt.Sprintf("--p2p-port=%d", port)}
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
			// Every message starts with the module that writes it.
			if !regexp.MustCompile(`^\[[a-z0-9-]+\] [A-Z]`).MatchString(row.Msg) {
				t.Fatal(line)
			}
			if level == "error" && row.Level != "ERROR" {
				t.Fatal(line)
			}
			if row.Msg == "[daemon] Node started" {
				started = row.Network == "testnet" && row.PeerID != "" && len(row.Addresses) != 0 && row.Height != nil && *row.Height == 0
			}
			closed = closed || row.Msg == "[daemon] Node closed"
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
	c.P2P.LocalOnly, c.P2P.ListenAddress = true, "127.0.0.1"
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal("TCP port not released:", err)
	}
	listener.Close()
	return c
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
