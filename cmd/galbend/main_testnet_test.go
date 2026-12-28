//go:build testnet && unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSignals(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var key []byte
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDaemonSignalWorker$")
			cmd.Env = append(os.Environ(), "GALBEN_TEST_DAEMON_DIR="+dir, "GALBEN_TEST_DAEMON_PORT="+strconv.Itoa(port), "GOLOG_LOG_LEVEL=debug", "GOLOG_OUTPUT=stdout")
			var output, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &output, &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait(); close(done) }()
			defer func() {
				cancel()
				<-done
			}()
			for {
				select {
				case err := <-done:
					t.Fatal("child exited before signal", err, output.String())
				case <-ctx.Done():
					t.Fatal("child did not listen")
				default:
				}
				conn, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", port), 50*time.Millisecond)
				if err == nil {
					conn.Close()
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			got, err := os.ReadFile(filepath.Join(dir, "testnet", "peer.key"))
			if err != nil || key != nil && !bytes.Equal(key, got) {
				t.Fatal("identity missing or changed", err)
			}
			key = got
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err, output.String())
				}
			case <-ctx.Done():
				t.Fatal("child did not close after signal")
			}
			for _, line := range strings.Split(strings.TrimSpace(stderr.String()), "\n") {
				if line == "" {
					continue
				}
				var row struct{ Component, Level string }
				if err := json.Unmarshal([]byte(line), &row); err != nil || row.Component == "" || row.Level == "DEBUG" || row.Level == "INFO" {
					t.Fatal(line, err)
				}
			}
		})
	}
}

func TestDaemonSignalWorker(t *testing.T) {
	dir := os.Getenv("GALBEN_TEST_DAEMON_DIR")
	if dir == "" {
		t.Skip("subprocess only")
	}
	os.Args = []string{"galbend", "--data-dir", dir, "--p2p-port", os.Getenv("GALBEN_TEST_DAEMON_PORT"), "--p2p-local-only", "--p2p-listen-address=127.0.0.1", "--min-free-disk-gib=0", "--db-cache-mib=4", "--log-format=json"}
	if code := run(); code != 0 {
		t.Fatal("daemon exit code", code)
	}
}
