// Configuration of the queries and validation of the stake files.

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"galben.org/wallet"
)

func TestWalletQueryConfiguration(t *testing.T) {
	base := []string{"--wallet", "--wallet-file=wallet", "--wallet-password-file=private-password", "--tx-index", "--address-index"}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--wallet-action=balance", "--tx-index=false"}, "requires --tx-index and --address-index"},
		{[]string{"--wallet-action=history", "--address-index=false"}, "requires --tx-index and --address-index"},
		{[]string{"--wallet-action=pending", "--tx-index=false", "--address-index=false"}, "requires --tx-index and --address-index"},
		{[]string{"--wallet-action=history", "--wallet-history-offset=-1"}, "offset must be nonnegative"},
		{[]string{"--wallet-action=pending", "--wallet-history-limit=1001"}, "limit must be between"},
		{[]string{"--wallet-action=balance", "--wallet-history-limit=1"}, "pagination requires"},
		{[]string{"--wallet-action=history", "--wallet-address=private-address"}, "address requires"},
		{[]string{"--wallet-action=stake-authorize"}, "requires request and output files"},
		{[]string{"--wallet-stake-policy-file=private-policy"}, "Stake files require"},
		{[]string{"--wallet-action=balance", "--wallet-unlock-seconds=1"}, "session controls require"},
	} {
		var out, stderr bytes.Buffer
		if code := Run(context.Background(), append(append([]string{}, base...), tc.args...), &out, &stderr); code != ExitUsage ||
			!strings.Contains(stderr.String(), tc.want) || strings.Contains(stderr.String(), "private-") || out.Len() != 0 {
			t.Fatal(code, stderr.String())
		}
	}
	for _, action := range []string{"balance", "history", "pending", "stake-authorize"} {
		args := append(append([]string{}, base...), "--wallet-action="+action, "--print-config")
		if action == "stake-authorize" {
			args = append(args, "--wallet-stake-request-file=private-request", "--wallet-stake-output-file=private-output", "--wallet-stake-policy-file=private-policy")
		}
		var out, stderr bytes.Buffer
		var cfg effectiveConfig
		if code := Run(context.Background(), args, &out, &stderr); code != ExitSuccess || stderr.Len() != 0 ||
			json.Unmarshal(out.Bytes(), &cfg) != nil || strings.Contains(out.String(), "private-") || cfg.WalletAction != action ||
			cfg.WalletHistoryLimit != 100 || (action == "stake-authorize" && (!cfg.WalletStakeRequestFileSet || !cfg.WalletStakeOutputFileSet || !cfg.WalletStakePolicyFileSet)) {
			t.Fatal(code, stderr.String())
		}
	}
}

func TestWalletStakeFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows ACL verification is not implemented")
	}
	dir := t.TempDir()
	m := modeOptions{walletFile: filepath.Join(dir, "wallet"), walletPasswordFile: filepath.Join(dir, "password"), walletStakeRequestFile: filepath.Join(dir, "request"), walletStakeOutputFile: filepath.Join(dir, "output")}
	for _, path := range []string{m.walletFile, m.walletPasswordFile, m.walletStakeRequestFile} {
		if err := os.WriteFile(path, []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkWalletStakeFiles(m); err != nil {
		t.Fatal(err)
	}
	if !walletLogConflict(m, m.walletStakeOutputFile) || !walletLogConflict(m, m.walletStakeRequestFile) {
		t.Fatal("stake files can alias logs")
	}
	if _, err := readStakeRequest(m.walletStakeRequestFile); !errors.Is(err, wallet.ErrInvalid) {
		t.Fatal(err)
	}
	for _, invalid := range []string{`{} {}`, `{"Amount":"1","amount":"2"}`, `{"Unknown":1}`} {
		if err := os.WriteFile(m.walletStakeRequestFile, []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		var request stakeRequestFile
		if err := readStakeJSON(m.walletStakeRequestFile, &request); !errors.Is(err, wallet.ErrInvalid) {
			t.Fatal("ambiguous JSON accepted", err)
		}
	}
	alias := filepath.Join(dir, "alias")
	if err := os.Link(m.walletPasswordFile, alias); err != nil {
		t.Fatal(err)
	}
	m.walletStakePolicyFile = alias
	if err := checkWalletStakeFiles(m); !errors.Is(err, errWalletFileConflict) {
		t.Fatal(err)
	}
	m.walletStakePolicyFile = ""
	if err := os.Chmod(m.walletStakeRequestFile, 0644); err != nil {
		t.Fatal(err)
	}
	if err := checkWalletStakeFiles(m); !errors.Is(err, errWalletPermissions) {
		t.Fatal(err)
	}
	if err := os.Chmod(m.walletStakeRequestFile, 0600); err != nil {
		t.Fatal(err)
	}
	write := func(text string) func(*os.File) error {
		return func(f *os.File) error { _, err := f.WriteString(text); return err }
	}
	if saved, err := savePrivateWalletOutput(m.walletStakeOutputFile, ".test-*", write("signed")); !saved || err != nil {
		t.Fatal(saved, err)
	}
	if err := checkWalletStakeFiles(m); !errors.Is(err, os.ErrExist) {
		t.Fatal(err)
	}
	if saved, err := savePrivateWalletOutput(m.walletStakeOutputFile, ".test-*", write("replacement")); saved || !errors.Is(err, os.ErrExist) {
		t.Fatal(saved, err)
	}
	raw, err := os.ReadFile(m.walletStakeOutputFile)
	if err != nil || string(raw) != "signed" {
		t.Fatal(err)
	}
}
