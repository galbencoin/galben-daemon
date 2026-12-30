//go:build testnet

// Watch-only wallet with a running node.

package daemon

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"galben.org/node"
	"galben.org/wallet"
)

func TestLocalWatchOnlyWallet(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows ACL verification is not implemented")
	}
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
	password := []byte("private-watch-password")
	pwd := filepath.Join(dir, "private-password-file")
	addressFile := filepath.Join(dir, "private-address-list")
	regular := filepath.Join(dir, "private-regular-wallet")
	watch := filepath.Join(dir, "private-watch-wallet")
	if err := os.WriteFile(pwd, password, 0600); err != nil {
		t.Fatal(err)
	}
	w, _, err := wallet.Create(regular, password, wallet.Config{Network: tip.Network})
	if err != nil {
		t.Fatal(err)
	}
	address := w.Addresses()[0].Address
	w.Close()
	second, err := wallet.EncodeAddress(wallet.Address{8})
	if err != nil {
		t.Fatal(err)
	}
	addressData := []byte(address + "\n" + second + "\n")
	if err := os.WriteFile(addressFile, addressData, 0600); err != nil {
		t.Fatal(err)
	}
	run := func(file, action string, expected int, extra ...string) []byte {
		t.Helper()
		args, _ := walletNodeArgs(t, dataDir)
		args = append(args, "--wallet", "--wallet-file="+file, "--wallet-password-file="+pwd, "--wallet-action="+action)
		args = append(args, extra...)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		var out, stderr bytes.Buffer
		code := Run(ctx, args, &out, &stderr)
		log := stderr.String()
		if code != expected || ctx.Err() != nil || strings.Contains(log, "private-") ||
			strings.Contains(log, address) || strings.Contains(log, second) {
			t.Fatal("unexpected wallet result", code, log)
		}
		if expected == ExitSuccess {
			if wi, ni := strings.Index(log, "Wallet closed"), strings.Index(log, "Closing node"); wi < 0 || ni <= wi ||
				!strings.Contains(log, "Node closed") {
				t.Fatal("incorrect shutdown order", log)
			}
		}
		return out.Bytes()
	}
	if out := run(watch, "create-watch-only", ExitSuccess, "--wallet-addresses-file="+addressFile); len(out) != 0 {
		t.Fatal("watch-only creation printed wallet data")
	}
	w, err = wallet.Open(watch, password, wallet.Config{Network: tip.Network})
	if err != nil {
		t.Fatal(err)
	}
	if w.Mode() != wallet.WatchOnly || !w.Info().Watch || !errors.Is(w.Unlock(password, time.Second), wallet.ErrLocked) {
		w.Close()
		t.Fatal("watch-only wallet can unlock")
	}
	if _, err := w.NewAddress(""); !errors.Is(err, wallet.ErrLocked) {
		w.Close()
		t.Fatal("watch-only wallet can derive a private address")
	}
	if _, err := w.PrepareTransfer(wallet.Request{}); !errors.Is(err, wallet.ErrLocked) {
		w.Close()
		t.Fatal("watch-only wallet permits signing preparation")
	}
	w.Close()
	for _, tc := range []struct {
		file, mode string
		watchOnly  bool
		count      int
	}{
		{regular, "locked", false, 1},
		{watch, "watch-only", true, 2},
	} {
		before, err := os.ReadFile(tc.file)
		if err != nil {
			t.Fatal(err)
		}
		var view struct {
			Mode, ChainID, Genesis string
			WatchOnly              bool
			NextAddressIndex       uint64
			Addresses              []wallet.Entry
		}
		if err := json.Unmarshal(run(tc.file, "inspect", ExitSuccess), &view); err != nil ||
			view.Mode != tc.mode || view.WatchOnly != tc.watchOnly ||
			view.ChainID != hex.EncodeToString(tip.Network.ChainID[:]) ||
			view.Genesis != hex.EncodeToString(tip.Network.Genesis[:]) ||
			view.NextAddressIndex != uint64(tc.count) || len(view.Addresses) != tc.count ||
			view.Addresses[0].Address != address {
			t.Fatal("incorrect public wallet metadata")
		}
		if tc.count == 2 && view.Addresses[1].Address != second {
			t.Fatal("watch-only address list changed")
		}
		after, err := os.ReadFile(tc.file)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("inspection modified encrypted wallet")
		}
	}
	run(watch, "open", ExitOperational, "--wallet-unlock-seconds=1")
	run(watch, "create-watch-only", ExitOperational, "--wallet-addresses-file="+addressFile)
	invalid := filepath.Join(dir, "invalid-addresses")
	if err := os.WriteFile(invalid, []byte(address+"\n"+address), 0600); err != nil {
		t.Fatal(err)
	}
	badWallet := filepath.Join(dir, "bad-wallet")
	run(badWallet, "create-watch-only", ExitOperational, "--wallet-addresses-file="+invalid)
	if _, err := os.Stat(badWallet); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invalid watch-only list created wallet")
	}
	got, err := os.ReadFile(addressFile)
	if err != nil || !bytes.Equal(got, addressData) {
		t.Fatal("input address list modified")
	}
}
