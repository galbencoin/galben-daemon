//go:build testnet

// Creation and restoration of a wallet with a running node.

package daemon

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"galben.org/node"
	"galben.org/wallet"
	"github.com/gofrs/flock"
)

func TestLocalWalletProvision(t *testing.T) {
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
	password := []byte("private-provision-password")
	defer clear(password)
	passPath := filepath.Join(dir, "private-password-file")
	if err := os.WriteFile(passPath, password, 0600); err != nil {
		t.Fatal(err)
	}
	recoveryPath := filepath.Join(dir, "private-recovery-file")
	createdPath := filepath.Join(dir, "private-created-wallet")
	restoredPath := filepath.Join(dir, "private-restored-wallet")
	run := func(action, file, recovery string, expected int) string {
		t.Helper()
		args, _ := walletNodeArgs(t, dataDir)
		args = append(args, "--wallet", "--wallet-action="+action, "--wallet-file="+file,
			"--wallet-password-file="+passPath, "--wallet-recovery-file="+recovery)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		var out, stderr bytes.Buffer
		code := Run(ctx, args, &out, &stderr)
		logs := stderr.String()
		if code != expected || ctx.Err() != nil || out.Len() != 0 || strings.Contains(logs, "private-") {
			t.Fatal("unexpected provisioning result", code, logs)
		}
		if expected == ExitSuccess {
			event := "Wallet created"
			if action == "restore" {
				event = "Wallet restored"
			}
			if wi, ni := strings.Index(logs, "Wallet closed"), strings.Index(logs, "Closing node"); !strings.Contains(logs, event) || wi < 0 || ni <= wi || !strings.Contains(logs, "Node closed") {
				t.Fatal("provisioning lifecycle incomplete", logs)
			}
		}
		return logs
	}
	createdLogs := run("create", createdPath, recoveryPath, ExitSuccess)
	recovery, err := os.ReadFile(recoveryPath)
	if err != nil || len(strings.Fields(string(recovery))) != 24 {
		t.Fatal("missing recovery phrase")
	}
	defer clear(recovery)
	for _, path := range []string{createdPath, recoveryPath} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("unsafe output permissions")
		}
	}
	created, err := wallet.Open(createdPath, password, wallet.Config{Network: tip.Network})
	if err != nil {
		t.Fatal("created wallet cannot be reopened", err)
	}
	info := created.Info()
	addresses := created.Addresses()
	if created.Mode() != wallet.Locked || info.Network != tip.Network || info.CreationHeight != tip.Height ||
		info.NextAddressIndex != 1 || len(addresses) != 1 || addresses[0].Index != 0 {
		created.Close()
		t.Fatal("invalid initial wallet metadata")
	}
	created.Close()
	before, err := os.ReadFile(createdPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(before, recovery) || strings.Contains(createdLogs, string(recovery)) {
		t.Fatal("recovery phrase exposed")
	}
	restoredLogs := run("restore", restoredPath, recoveryPath, ExitSuccess)
	restored, err := wallet.Open(restoredPath, password, wallet.Config{Network: tip.Network})
	if err != nil {
		t.Fatal("restored wallet cannot be reopened", err)
	}
	got := restored.Addresses()
	if restored.Mode() != wallet.Locked || restored.Info().Network != tip.Network ||
		restored.Info().CreationHeight != 0 || len(got) != 1 || got[0].Address != addresses[0].Address {
		restored.Close()
		t.Fatal("restoration did not recover the original address")
	}
	restored.Close()
	if strings.Contains(restoredLogs, string(recovery)) {
		t.Fatal("recovery phrase exposed during restoration")
	}
	run("create", createdPath, filepath.Join(dir, "unused-recovery"), ExitOperational)
	run("create", filepath.Join(dir, "unused-wallet"), recoveryPath, ExitOperational)
	run("restore", createdPath, recoveryPath, ExitOperational)
	badRecovery := filepath.Join(dir, "bad-recovery")
	if err := os.WriteFile(badRecovery, []byte("invalid words"), 0600); err != nil {
		t.Fatal(err)
	}
	badWallet := filepath.Join(dir, "invalid-wallet")
	run("restore", badWallet, badRecovery, ExitOperational)
	if _, err := os.Lstat(badWallet); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invalid recovery created a wallet")
	}
	after, err := os.ReadFile(createdPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("existing wallet modified")
	}
	afterRecovery, err := os.ReadFile(recoveryPath)
	defer clear(afterRecovery)
	if err != nil || !bytes.Equal(recovery, afterRecovery) {
		t.Fatal("recovery backup modified")
	}
	// A failure after the recovery file is published must retain the
	// phrase, not overwrite anything or report successful creation.
	busyWallet := filepath.Join(dir, "busy-wallet")
	busyRecovery := filepath.Join(dir, "busy-recovery")
	lock := flock.New(busyWallet + ".lock")
	if ok, err := lock.TryLock(); err != nil || !ok {
		t.Fatal("could not reserve wallet lock")
	}
	defer lock.Unlock()
	failureLog := run("create", busyWallet, busyRecovery, ExitOperational)
	saved, err := os.ReadFile(busyRecovery)
	defer clear(saved)
	if err != nil || len(strings.Fields(string(saved))) != 24 ||
		!strings.Contains(failureLog, "Recovery file retained") || strings.Contains(failureLog, string(saved)) {
		t.Fatal("failed creation did not retain private recovery")
	}
	if _, err := os.Lstat(busyWallet); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed creation installed a wallet")
	}
	if err := lock.Unlock(); err != nil {
		t.Fatal(err)
	}
	run("restore", busyWallet, busyRecovery, ExitSuccess)
	_, reopenCfg := walletNodeArgs(t, dataDir)
	reopened, err := node.Open(context.Background(), reopenCfg, nil)
	if err != nil {
		t.Fatal("node lock leaked", err)
	}
	reopened.Close()
}
