// Configuration of the offline wallet actions.

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"galben.org/node"
)

func TestOfflineWalletConfiguration(t *testing.T) {
	base := []string{"--node=false", "--wallet", "--offline", "--wallet-file=wallet", "--wallet-password-file=private-password"}
	for _, tc := range []struct {
		extra []string
		want  string
	}{
		{[]string{}, "supported one-shot action"},
		{[]string{"--wallet-action=balance"}, "require a local node"},
		{[]string{"--wallet-action=pending"}, "require a local node"},
		{[]string{"--wallet-action=stake-authorize"}, "require a local node"},
		{[]string{"--wallet-action=broadcast"}, "Wallet action must be"},
		{[]string{"--wallet-action=inspect", "--rpc"}, "RPC requires a local node"},
		{[]string{"--wallet-action=inspect", "--tx-index"}, "Node options require"},
		{[]string{"--wallet-action=inspect", "--p2p-port=20000"}, "Node options require"},
		{[]string{"--wallet-action=inspect", "--wallet-unlock-seconds=1"}, "session controls require"},
		{[]string{"--wallet-action=new-address", "--node=true", "--offline=false"}, "requires --node=false"},
		{[]string{"--wallet-action=history", "--wallet-history-limit=0"}, "limit must be between"},
		{[]string{"--wallet-action=create"}, "require --wallet-recovery-file"},
		{[]string{"--wallet-action=inspect", "--remote-node=private-endpoint"}, "mutually exclusive"},
	} {
		var out, stderr bytes.Buffer
		if code := Run(context.Background(), append(append([]string{}, base...), tc.extra...), &out, &stderr); code != ExitUsage ||
			out.Len() != 0 || !strings.Contains(stderr.String(), tc.want) || strings.Contains(stderr.String(), "private-") {
			t.Fatal(tc.extra, code, stderr.String())
		}
	}
	for _, action := range []string{"create", "restore", "create-watch-only", "inspect", "new-address", "history"} {
		args := append(append([]string{}, base...), "--wallet-action="+action, "--print-config")
		switch action {
		case "create", "restore":
			args = append(args, "--wallet-recovery-file=private-recovery")
		case "create-watch-only":
			args = append(args, "--wallet-addresses-file=private-addresses")
		}
		var out, stderr bytes.Buffer
		var cfg effectiveConfig
		if code := Run(context.Background(), args, &out, &stderr); code != ExitSuccess || stderr.Len() != 0 ||
			json.Unmarshal(out.Bytes(), &cfg) != nil || !cfg.WalletOffline || cfg.Services.Node || !cfg.Services.Wallet ||
			cfg.WalletAction != action || strings.Contains(out.String(), "private-") {
			t.Fatal(action, code, stderr.String())
		}
	}
}

func TestOfflineUnconfiguredMainnet(t *testing.T) {
	if node.CompiledNetwork() == "testnet" {
		t.Skip("mainnet configuration test")
	}
	if runtime.GOOS == "windows" {
		t.Skip("Windows ACL verification is not implemented")
	}
	// The supplied mainnet has no configured genesis. Never manufacture one.
	if _, err := node.CompiledWalletNetwork(); err == nil {
		t.Fatal("unconfigured mainnet accepted")
	}
	root := t.TempDir()
	pass := filepath.Join(root, "password")
	if err := os.WriteFile(pass, []byte("private-password"), 0600); err != nil {
		t.Fatal(err)
	}
	file, recovery, data, log := filepath.Join(root, "wallet"), filepath.Join(root, "recovery"), filepath.Join(root, "data"), filepath.Join(root, "log")
	var out, stderr bytes.Buffer
	if code := Run(context.Background(), []string{"--node=false", "--wallet", "--offline", "--wallet-action=create", "--wallet-file", file,
		"--wallet-password-file", pass, "--wallet-recovery-file", recovery, "--data-dir", data, "--log-file", log}, &out, &stderr); code != ExitOperational ||
		out.Len() != 0 || !strings.Contains(stderr.String(), "genesis is not configured") || strings.Contains(stderr.String(), "private-password") {
		t.Fatal(code, stderr.String())
	}
	for _, path := range []string{file, file + ".lock", recovery, data, log} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("unexpected file", path, err)
		}
	}
}
