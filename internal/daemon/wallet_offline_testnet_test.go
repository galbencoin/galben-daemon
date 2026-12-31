//go:build testnet

// Complete cycle of a wallet without a node.

package daemon

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"galben.org/node"
	"galben.org/wallet"
)

func TestOfflineWalletLifecycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows ACL verification is not implemented")
	}
	root := t.TempDir()
	data := filepath.Join(root, "unused-node-data")
	pass := filepath.Join(root, "password")
	password := []byte("test-private-password")
	if err := os.WriteFile(pass, password, 0600); err != nil {
		t.Fatal(err)
	}
	file, restored, watch, recovery := filepath.Join(root, "wallet"), filepath.Join(root, "restored"), filepath.Join(root, "watch"), filepath.Join(root, "recovery")
	network, err := node.CompiledWalletNetwork()
	if err != nil {
		t.Fatal(err)
	}
	type inspection struct {
		Mode, ChainID, Genesis           string
		CreationHeight, NextAddressIndex uint64
		Addresses                        []wallet.Entry
	}
	run := func(ctx context.Context, file, action string, want int, extra ...string) []byte {
		t.Helper()
		args := []string{"--node=false", "--wallet", "--offline", "--wallet-action", action, "--wallet-file", file,
			"--wallet-password-file", pass, "--data-dir", data, "--log-level", "info"}
		var out, stderr bytes.Buffer
		if code := Run(ctx, append(args, extra...), &out, &stderr); code != want {
			t.Fatal(action, code, stderr.String())
		}
		if bytes.Contains(stderr.Bytes(), password) || bytes.Contains(out.Bytes(), password) ||
			strings.Contains(stderr.String(), "Starting node") || strings.Contains(stderr.String(), "Node started") {
			t.Fatal("unexpected log or credential output")
		}
		if _, err := os.Stat(data); !os.IsNotExist(err) {
			t.Fatal("offline opened node data", err)
		}
		if want != ExitSuccess && out.Len() != 0 {
			t.Fatal("failed action wrote a result")
		}
		return bytes.Clone(out.Bytes())
	}
	ctx := context.Background()
	var first inspection
	if err := json.Unmarshal(run(ctx, file, "create", ExitSuccess, "--wallet-recovery-file", recovery), &first); err != nil {
		t.Fatal(err)
	}
	if len(first.Addresses) != 1 || first.Mode != "locked" || first.CreationHeight != 0 || first.NextAddressIndex != 1 ||
		first.ChainID != hex.EncodeToString(network.ChainID[:]) || first.Genesis != hex.EncodeToString(network.Genesis[:]) {
		t.Fatal(first)
	}
	for _, name := range []string{file, recovery} {
		if info, err := os.Stat(name); err != nil || info.Mode().Perm() != 0600 {
			t.Fatal(name, info, err)
		}
	}
	phrase, err := os.ReadFile(recovery)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(phrase)
	var second inspection
	if err := json.Unmarshal(run(ctx, restored, "restore", ExitSuccess, "--wallet-recovery-file", recovery), &second); err != nil {
		t.Fatal(err)
	}
	if len(second.Addresses) != 1 || first.Addresses[0] != second.Addresses[0] {
		t.Fatal("different restored address")
	}
	var next, recoveredNext wallet.Entry
	if err := json.Unmarshal(run(ctx, file, "new-address", ExitSuccess), &next); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(run(ctx, restored, "new-address", ExitSuccess), &recoveredNext); err != nil {
		t.Fatal(err)
	}
	if next.Index != 1 || next.Address == first.Addresses[0].Address || next != recoveredNext {
		t.Fatal("incorrect offline derivation")
	}
	var reopened inspection
	raw := run(ctx, file, "inspect", ExitSuccess)
	if err := json.Unmarshal(raw, &reopened); err != nil || reopened.Mode != "locked" || reopened.NextAddressIndex != 2 ||
		len(reopened.Addresses) != 2 || reopened.Addresses[1] != next || bytes.Contains(raw, phrase) {
		t.Fatal("incorrect persisted address metadata", err)
	}
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var cached struct {
		Offline, Current bool
		Scope            string
		CachedHeight     uint64
		Records          []walletRecordView
	}
	if err := json.Unmarshal(run(ctx, file, "history", ExitSuccess), &cached); err != nil ||
		!cached.Offline || cached.Current || cached.Scope != "cached-only" || cached.CachedHeight != 0 || cached.Records == nil || len(cached.Records) != 0 {
		t.Fatal(cached, err)
	}
	after, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("read-only history changed encrypted wallet", err)
	}
	addresses := filepath.Join(root, "addresses")
	if err := os.WriteFile(addresses, []byte(next.Address), 0600); err != nil {
		t.Fatal(err)
	}
	run(ctx, watch, "create-watch-only", ExitSuccess, "--wallet-addresses-file", addresses)
	run(ctx, watch, "history", ExitSuccess)
	run(ctx, watch, "new-address", ExitOperational)
	run(ctx, file, "balance", ExitUsage)
	run(ctx, file, "pending", ExitUsage)
	run(ctx, file, "stake-authorize", ExitUsage)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	run(canceled, file, "new-address", ExitOperational)
	// Wrong credentials and a mismatched network must not open or mutate the file.
	if err := os.WriteFile(pass, []byte("wrong"), 0600); err != nil {
		t.Fatal(err)
	}
	run(ctx, file, "inspect", ExitOperational)
	if err := os.WriteFile(pass, password, 0600); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(root, "foreign")
	badNetwork := network
	badNetwork.Genesis[0] ^= 1
	w, _, err := wallet.Create(foreign, password, wallet.Config{Network: badNetwork})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	run(ctx, foreign, "inspect", ExitOperational)
	// Offline wallets can open against the real, compiled testnet ledger.
	_, cfg := walletNodeArgs(t, filepath.Join(root, "online-node"))
	n, err := node.Open(ctx, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	w, err = openLocalWallet(n, modeOptions{walletFile: file, walletPasswordFile: pass}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if w.Info().Network != network || w.Addresses()[1] != next {
		t.Fatal("offline and online identities differ")
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}
