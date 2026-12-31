//go:build testnet

// Opening and closing a wallet together with its node.

package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"galben.org/node"
	"galben.org/wallet"
)

func walletNodeArgs(t *testing.T, dir string) ([]string, node.Config) {
	t.Helper()
	var port int
	for i := 0; i < 10; i++ {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		candidate := l.Addr().(*net.TCPAddr).Port
		udp, err := net.ListenPacket("udp4", fmt.Sprintf("127.0.0.1:%d", candidate))
		l.Close()
		if err == nil {
			udp.Close()
			port = candidate
			break
		}
	}
	if port == 0 {
		t.Fatal("no free TCP and UDP port")
	}
	args := []string{"--data-dir", dir, "--min-free-disk-gib=0", "--db-cache-mib=4",
		fmt.Sprintf("--p2p-port=%d", port), "--p2p-local-only", "--log-level=info"}
	defaults, err := node.DefaultConfig()
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := parse(args, defaults, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	return args, a.config
}

func TestLocalWalletLifecycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows ACL verification is not implemented")
	}
	root := t.TempDir()
	dataDir := filepath.Join(root, "node")
	_, cfg := walletNodeArgs(t, dataDir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n, err := node.Open(ctx, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := n.WalletBackend()
	if err != nil {
		t.Fatal(err)
	}
	tip, err := backend.Tip()
	if err != nil || tip.Hash != tip.Network.Genesis {
		t.Fatal("wallet backend did not use the live ledger", err)
	}
	password := []byte("private-wallet-password-marker")
	defer clear(password)
	passFile := filepath.Join(root, "private-password-file-marker")
	if err := os.WriteFile(passFile, password, 0600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(passFile)
	file := filepath.Join(root, "private-wallet-file-marker")
	w, _, err := wallet.Create(file, password, wallet.Config{Network: tip.Network})
	if err != nil {
		t.Fatal(err)
	}
	addresses := w.Addresses()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	m := modeOptions{walletFile: file, walletPasswordFile: passFile}
	w, err = openLocalWallet(n, m, nil)
	if err != nil {
		t.Fatal(err)
	}
	if w.Mode() != wallet.Locked || w.Info().Network != tip.Network {
		t.Fatal("incorrect wallet opening state")
	}
	if _, err := w.NewAddress("forbidden"); !errors.Is(err, wallet.ErrLocked) {
		t.Fatal("opening granted signing permissions")
	}
	if _, err := openLocalWallet(n, m, nil); !errors.Is(err, wallet.ErrBusy) {
		t.Fatal("wallet lock not enforced", err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	watchFile := filepath.Join(root, "watch")
	watch, err := wallet.CreateWatchOnly(watchFile, password, wallet.Config{Network: tip.Network}, []string{addresses[0].Address})
	if err != nil {
		t.Fatal(err)
	}
	watch.Close()
	wrongNetwork := tip.Network
	wrongNetwork.ChainID[0] ^= 0xff
	wrongFile := filepath.Join(root, "wrong-network")
	wrong, _, err := wallet.Create(wrongFile, password, wallet.Config{Network: wrongNetwork})
	if err != nil {
		t.Fatal(err)
	}
	wrong.Close()
	wrongGenesis := tip.Network
	wrongGenesis.Genesis[0] ^= 0xff
	genesisFile := filepath.Join(root, "wrong-genesis")
	wrong, _, err = wallet.Create(genesisFile, password, wallet.Config{Network: wrongGenesis})
	if err != nil {
		t.Fatal(err)
	}
	wrong.Close()
	corruptFile := filepath.Join(root, "corrupt")
	if err := os.WriteFile(corruptFile, []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := n.WalletBackend(); err == nil {
		t.Fatal("closed node returned a wallet backend")
	}
	for _, tc := range []struct {
		name, path, expected string
	}{
		{"locked", file, "locked"},
		{"watch-only", watchFile, "watch-only"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			var stderr lockedBuffer
			runCtx, stop := context.WithCancel(context.Background())
			defer stop()
			done := make(chan int, 1)
			args, _ := walletNodeArgs(t, dataDir)
			runArgs := append(args, "--wallet", "--wallet-file="+tc.path, "--wallet-password-file="+passFile)
			before, err := os.ReadFile(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			go func() { done <- Run(runCtx, runArgs, &out, &stderr) }()
			deadline := time.Now().Add(15 * time.Second)
			for !strings.Contains(stderr.String(), "Wallet opened") {
				select {
				case <-done:
					t.Fatal("wallet failed to start", stderr.String())
				default:
				}
				if time.Now().After(deadline) {
					t.Fatal("wallet startup timeout")
				}
				time.Sleep(20 * time.Millisecond)
			}
			if !strings.Contains(stderr.String(), "mode="+tc.expected) {
				t.Fatal("incorrect opened mode")
			}
			if _, err := wallet.Open(tc.path, password, wallet.Config{Network: tip.Network}); !errors.Is(err, wallet.ErrBusy) {
				t.Fatal("wallet was not held open", err)
			}
			stop()
			select {
			case code := <-done:
				if code != ExitSuccess {
					t.Fatal(code, stderr.String())
				}
			case <-time.After(10 * time.Second):
				t.Fatal("shutdown timeout")
			}
			log := stderr.String()
			if wi, ni := strings.Index(log, "Wallet closed"), strings.Index(log, "Closing node"); wi < 0 || ni <= wi {
				t.Fatal("incorrect shutdown order", log)
			}
			after, err := os.ReadFile(tc.path)
			if err != nil || !bytes.Equal(before, after) || out.Len() != 0 || strings.Contains(log, "private-") {
				t.Fatal("wallet changed or private data leaked")
			}
			w, err := wallet.Open(tc.path, password, wallet.Config{Network: tip.Network})
			if err != nil {
				t.Fatal("wallet lock leaked", err)
			}
			w.Close()
		})
	}
	badPass := filepath.Join(root, "bad-password")
	if err := os.WriteFile(badPass, []byte("invalid-private-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path, pass, expected string
	}{
		{"network", wrongFile, passFile, "network or genesis mismatch"},
		{"genesis", genesisFile, passFile, "network or genesis mismatch"},
		{"bad password", file, badPass, "invalid password or damaged wallet"},
		{"damaged", corruptFile, passFile, "invalid password or damaged wallet"},
		{"missing", filepath.Join(root, "missing"), passFile, "not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			args, _ := walletNodeArgs(t, dataDir)
			runArgs := append(args, "--wallet", "--wallet-file="+tc.path, "--wallet-password-file="+tc.pass)
			runCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
			defer stop()
			if code := Run(runCtx, runArgs, &out, &stderr); code != ExitOperational || !strings.Contains(stderr.String(), tc.expected) ||
				!strings.Contains(stderr.String(), "Node closed") || strings.Contains(stderr.String(), "private-") || out.Len() != 0 {
				t.Fatal(code, stderr.String())
			}
		})
	}
	_, reopenCfg := walletNodeArgs(t, dataDir)
	if reopened, err := node.Open(ctx, reopenCfg, nil); err != nil {
		t.Fatal("node lock leaked", err)
	} else {
		reopened.Close()
	}
}
