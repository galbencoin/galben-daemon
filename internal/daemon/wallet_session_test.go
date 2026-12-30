// Unlock options, session timeout and watch-only address lists.

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"galben.org/wallet"
)

func TestWalletSessionConfiguration(t *testing.T) {
	if walletUnlockDuration(modeOptions{}) != wallet.DefaultUnlockTimeout {
		t.Fatal("unexpected default signal unlock duration")
	}
	base := []string{"--wallet", "--wallet-file=wallet", "--wallet-password-file=private-password-path"}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--wallet-unlock-seconds=3601"}, "between 0 and 3600"},
		{[]string{"--wallet=false", "--wallet-unlock-seconds=1"}, "require --wallet"},
		{[]string{"--wallet-action=inspect", "--wallet-unlock-seconds=1"}, "require wallet action open"},
		{[]string{"--wallet-action=inspect", "--wallet-control-signals"}, "require wallet action open"},
		{[]string{"--wallet-action=inspect", "--mining"}, "cannot run with mining"},
		{[]string{"--wallet-action=create-watch-only"}, "requires --wallet-addresses-file"},
		{[]string{"--wallet-addresses-file=private-addresses"}, "requires wallet action create-watch-only"},
		{[]string{"--wallet-action=create-watch-only", "--wallet-addresses-file=private-addresses", "--wallet-recovery-file=private-recovery"}, "requires wallet action create or restore"},
	} {
		var out, stderr bytes.Buffer
		args := append(append([]string{}, base...), tc.args...)
		if code := Run(context.Background(), args, &out, &stderr); code != ExitUsage ||
			!strings.Contains(stderr.String(), tc.want) || strings.Contains(stderr.String(), "private-") || out.Len() != 0 {
			t.Fatal(code, stderr.String())
		}
	}
	for _, tc := range [][]string{
		{"--wallet-unlock-seconds=60"},
		{"--wallet-action=inspect"},
		{"--wallet-action=create-watch-only", "--wallet-addresses-file=private-addresses"},
	} {
		var out, stderr bytes.Buffer
		args := append(append(append([]string{}, base...), tc...), "--print-config")
		var cfg effectiveConfig
		if code := Run(context.Background(), args, &out, &stderr); code != ExitSuccess ||
			stderr.Len() != 0 || json.Unmarshal(out.Bytes(), &cfg) != nil || strings.Contains(out.String(), "private-") {
			t.Fatal("invalid public session configuration")
		}
		switch cfg.WalletAction {
		case "open":
			if cfg.WalletUnlockSeconds != 60 {
				t.Fatal("unlock duration not reported")
			}
		case "create-watch-only":
			if !cfg.WalletAddressesFileSet {
				t.Fatal("address option not reported")
			}
		case "inspect":
		default:
			t.Fatal("unexpected wallet action")
		}
	}
}

func TestWalletSessionTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows ACL verification is not implemented")
	}
	dir := t.TempDir()
	m := modeOptions{walletFile: filepath.Join(dir, "wallet"), walletPasswordFile: filepath.Join(dir, "password"), walletUnlockSeconds: 1}
	password := []byte("test-only-password")
	if err := os.WriteFile(m.walletPasswordFile, password, 0600); err != nil {
		t.Fatal(err)
	}
	network := wallet.Network{ChainID: [32]byte{1}, Genesis: [64]byte{2}}
	w, _, err := wallet.Create(m.walletFile, password, wallet.Config{Network: network})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := unlockLocalWallet(w, m); err != nil || w.Mode() != wallet.Unlocked {
		t.Fatal("temporary unlock failed", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for w.Mode() != wallet.Locked && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if w.Mode() != wallet.Locked {
		t.Fatal("temporary session did not expire")
	}
	if _, err := w.NewAddress(""); !errors.Is(err, wallet.ErrLocked) {
		t.Fatal("expired session still permits key derivation")
	}
	if err := unlockLocalWallet(w, m); err != nil {
		t.Fatal(err)
	}
	w.Lock()
	if w.Mode() != wallet.Locked {
		t.Fatal("explicit lock did not revoke permissions")
	}
	if err := unlockLocalWallet(w, m); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.walletPasswordFile, []byte("wrong"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := unlockLocalWallet(w, m); !errors.Is(err, wallet.ErrAuth) || w.Mode() != wallet.Locked {
		t.Fatal("failed reauthentication did not lock")
	}
	if err := os.WriteFile(m.walletPasswordFile, password, 0600); err != nil {
		t.Fatal(err)
	}
	stop, err := startWalletSession(w, m, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil || w.Mode() != wallet.Unlocked {
		t.Fatal("session start failed", err)
	}
	stop()
	if w.Mode() != wallet.Locked {
		t.Fatal("stopping session did not revoke unlock")
	}
}

func TestWatchAddressInput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows ACL verification is not implemented")
	}
	path := filepath.Join(t.TempDir(), "addresses")
	first, err := wallet.EncodeAddress(wallet.Address{1})
	if err != nil {
		t.Fatal(err)
	}
	second, err := wallet.EncodeAddress(wallet.Address{2})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		data  string
		valid bool
	}{
		{first + "\n" + second + "\n", true},
		{"", false},
		{first + "\n" + first, false},
		{"invalid-address", false},
		{strings.Repeat("x", maxWatchAddressesBytes+1), false},
	} {
		if err := os.WriteFile(path, []byte(tc.data), 0600); err != nil {
			t.Fatal(err)
		}
		addresses, err := readWatchAddresses(path)
		if tc.valid {
			if err != nil || len(addresses) != 2 || addresses[0] != first || addresses[1] != second {
				t.Fatal("address list rejected", err)
			}
		} else if err == nil {
			t.Fatal("invalid address list accepted")
		}
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readWatchAddresses(path); !errors.Is(err, errWalletPermissions) {
		t.Fatal("public address file accepted")
	}
	if !walletLogConflict(modeOptions{walletAddressesFile: path}, path) {
		t.Fatal("address input may be used as a log")
	}
}
