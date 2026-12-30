//go:build testnet && unix

// Lock and unlock of a wallet through process signals.

package daemon

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"galben.org/node"
	"galben.org/wallet"
)

func TestLocalWalletSignalControl(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "node")
	_, cfg := walletNodeArgs(t, dataDir)
	n, err := node.Open(context.Background(), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := n.WalletBackend()
	if err != nil {
		n.Close()
		t.Fatal(err)
	}
	tip, err := backend.Tip()
	if closeErr := n.Close(); err != nil || closeErr != nil {
		t.Fatal("node initialization failed", err, closeErr)
	}
	password := []byte("private-signal-password")
	pwd := filepath.Join(dir, "private-password")
	file := filepath.Join(dir, "private-wallet")
	if err := os.WriteFile(pwd, password, 0600); err != nil {
		t.Fatal(err)
	}
	w, _, err := wallet.Create(file, password, wallet.Config{Network: tip.Network})
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	args, _ := walletNodeArgs(t, dataDir)
	args = append(args, "--wallet", "--wallet-file="+file, "--wallet-password-file="+pwd,
		"--wallet-unlock-seconds=1", "--wallet-control-signals")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out bytes.Buffer
	var stderr lockedBuffer
	done := make(chan int, 1)
	go func() { done <- Run(ctx, args, &out, &stderr) }()
	wait := func(event string, count int) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for strings.Count(stderr.String(), event) < count {
			select {
			case code := <-done:
				t.Fatal("node exited before event", code, stderr.String())
			default:
			}
			if time.Now().After(deadline) {
				t.Fatal("wallet event timeout", event, stderr.String())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	send := func(sig syscall.Signal) {
		t.Helper()
		if err := syscall.Kill(os.Getpid(), sig); err != nil {
			t.Fatal(err)
		}
	}
	wait("Wallet control ready", 1)
	wait("Wallet unlocked", 1)
	send(syscall.SIGUSR1)
	wait("Wallet lock requested", 1)
	if err := os.WriteFile(pwd, []byte("private-wrong-password"), 0600); err != nil {
		t.Fatal(err)
	}
	send(syscall.SIGUSR2)
	wait("Wallet unlock failed", 1)
	if !strings.Contains(stderr.String(), "mode=locked") {
		t.Fatal("failed unlock did not report locked state")
	}
	if err := os.WriteFile(pwd, password, 0600); err != nil {
		t.Fatal(err)
	}
	send(syscall.SIGUSR2)
	wait("Wallet unlocked", 2)
	wait("reason=timeout", 1)
	send(syscall.SIGUSR2)
	wait("Wallet unlocked", 3)
	cancel()
	select {
	case code := <-done:
		log := stderr.String()
		if code != ExitSuccess || strings.Contains(log, "private-") || out.Len() != 0 {
			t.Fatal("wallet shutdown failed", code, log)
		}
		if wi, ni := strings.Index(log, "Wallet closed"), strings.Index(log, "Closing node"); wi < 0 || ni <= wi {
			t.Fatal("incorrect shutdown order")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("session shutdown timed out")
	}
	after, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("session operations modified wallet file")
	}
	w, err = wallet.Open(file, password, wallet.Config{Network: tip.Network})
	if err != nil {
		t.Fatal("wallet remained locked at filesystem level", err)
	}
	defer w.Close()
	if w.Mode() != wallet.Locked {
		t.Fatal("unlock persisted across shutdown")
	}
}
