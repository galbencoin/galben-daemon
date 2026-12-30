// Files required to create or restore a wallet.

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
)

func TestWalletProvisionConfiguration(t *testing.T) {
	base := []string{"--wallet", "--wallet-file=wallet", "--wallet-password-file=private-password-path"}
	for _, action := range []string{"create", "restore"} {
		t.Run(action, func(t *testing.T) {
			var out, stderr bytes.Buffer
			args := append(append([]string{}, base...), "--wallet-action="+action,
				"--wallet-recovery-file=private-recovery-path", "--print-config")
			code := Run(context.Background(), args, &out, &stderr)
			var cfg effectiveConfig
			if code != ExitSuccess || stderr.Len() != 0 || json.Unmarshal(out.Bytes(), &cfg) != nil ||
				cfg.WalletAction != action || !cfg.WalletRecoveryFileSet || !cfg.WalletPasswordFileSet ||
				strings.Contains(out.String(), "private-") {
				t.Fatal("invalid public provisioning configuration")
			}
		})
	}
	for _, tc := range []struct {
		extra []string
		want  string
	}{
		{[]string{"--wallet-action=private-marker"}, "Wallet action must be"},
		{[]string{"--wallet-action=create"}, "require --wallet-recovery-file"},
		{[]string{"--wallet-action=restore"}, "require --wallet-recovery-file"},
		{[]string{"--wallet-recovery-file=private-marker"}, "requires wallet action"},
		{[]string{"--wallet-action=create", "--wallet-recovery-file=private-marker", "--mining"}, "cannot run with mining"},
		{[]string{"--wallet=false", "--wallet-action=create"}, "require --wallet"},
		{[]string{"--wallet-action=restore", "--wallet-recovery-file=private-marker", "--node=false", "--offline", "--mining"}, "job provider"},
	} {
		var out, stderr bytes.Buffer
		args := append(append([]string{}, base...), tc.extra...)
		if code := Run(context.Background(), args, &out, &stderr); code != ExitUsage ||
			!strings.Contains(stderr.String(), tc.want) || strings.Contains(stderr.String(), "private-") || out.Len() != 0 {
			t.Fatal("invalid provisioning options", code, stderr.String())
		}
	}
}

func TestWalletProvisionFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows ACL verification is not implemented")
	}
	dir := t.TempDir()
	m := modeOptions{walletAction: "create", walletFile: filepath.Join(dir, "wallet"),
		walletPasswordFile: filepath.Join(dir, "password"), walletRecoveryFile: filepath.Join(dir, "recovery")}
	if err := os.WriteFile(m.walletPasswordFile, []byte("test credential"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkWalletProvisioning(m); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{m.walletFile, m.walletFile + ".lock", m.walletPasswordFile} {
		alias := m
		alias.walletRecoveryFile = path
		if err := checkWalletProvisioning(alias); !errors.Is(err, errWalletFileConflict) {
			t.Fatal("aliased destination accepted")
		}
	}
	backup := m.walletRecoveryFile
	if err := os.WriteFile(backup, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkWalletProvisioning(m); !errors.Is(err, os.ErrExist) {
		t.Fatal("existing recovery output accepted")
	}
	if saved, err := saveWalletRecovery(backup, "not a secret"); saved || !errors.Is(err, os.ErrExist) {
		t.Fatal("existing recovery file overwritten")
	}
	if data, err := os.ReadFile(backup); err != nil || string(data) != "existing" {
		t.Fatal("existing recovery file changed")
	}
	if err := os.Remove(backup); err != nil {
		t.Fatal(err)
	}
	if saved, err := saveWalletRecovery(backup, "test recovery data"); !saved || err != nil {
		t.Fatal("recovery publication failed", err)
	}
	if info, err := os.Stat(backup); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("unsafe recovery output")
	}
	m.walletAction = "restore"
	if err := checkWalletProvisioning(m); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(backup, 0644); err != nil {
		t.Fatal(err)
	}
	if err := checkWalletProvisioning(m); !errors.Is(err, errWalletPermissions) {
		t.Fatal("public recovery file accepted")
	}
	if err := os.Chmod(backup, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(backup); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(m.walletPasswordFile, backup); err == nil {
		if err := checkWalletProvisioning(m); !errors.Is(err, errWalletPermissions) {
			t.Fatal("recovery symlink accepted")
		}
		os.Remove(backup)
	}
	if err := os.Link(m.walletPasswordFile, backup); err == nil {
		if err := checkWalletProvisioning(m); !errors.Is(err, errWalletFileConflict) {
			t.Fatal("recovery hard-link alias accepted")
		}
		os.Remove(backup)
	}
	if err := os.WriteFile(m.walletFile, []byte("existing wallet"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkWalletProvisioning(m); !errors.Is(err, os.ErrExist) {
		t.Fatal("existing wallet destination accepted")
	}
	if !walletLogConflict(m, backup) {
		t.Fatal("recovery file may be used as a log")
	}
}

func TestWalletProvisionCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out, stderr bytes.Buffer
	code := Run(ctx, []string{"--wallet", "--wallet-action=create", "--wallet-file=unused",
		"--wallet-password-file=unused-password", "--wallet-recovery-file=unused-recovery"}, &out, &stderr)
	if code != ExitOperational || !strings.Contains(stderr.String(), "Wallet provisioning cancelled") || out.Len() != 0 {
		t.Fatal("cancelled provisioning reported success")
	}
}
