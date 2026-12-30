// Password files, path conflicts and the public text of wallet errors.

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

func TestWalletConfiguration(t *testing.T) {
	dir := t.TempDir()
	var out, stderr bytes.Buffer
	args := []string{"--wallet", "--wallet-file=" + filepath.Join(dir, "wallet"), "--wallet-password-file=private-password-path", "--print-config", "--log-components=wallet"}
	if code := Run(context.Background(), args, &out, &stderr); code != ExitSuccess || stderr.Len() != 0 {
		t.Fatal(code, stderr.String())
	}
	var cfg effectiveConfig
	if err := json.Unmarshal(out.Bytes(), &cfg); err != nil || !cfg.Services.Wallet || !cfg.Services.Node ||
		cfg.WalletFile != filepath.Join(dir, "wallet") || !cfg.WalletPasswordFileSet ||
		strings.Contains(out.String(), "private-password-path") {
		t.Fatal("invalid public wallet configuration")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("unexpected informational side effects")
	}
}

func TestWalletPasswordFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		if _, err := privateWalletFile("unused"); !errors.Is(err, errWalletPlatform) {
			t.Fatal("unverified ACLs accepted")
		}
		return
	}
	dir := t.TempDir()
	walletFile := filepath.Join(dir, "wallet")
	passwordFile := filepath.Join(dir, "password")
	if err := os.WriteFile(walletFile, []byte("wallet"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := privateWalletFile(walletFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		data []byte
		mode os.FileMode
		want error
	}{
		{"raw bytes", []byte(" password\n"), 0600, nil},
		{"empty", nil, 0600, wallet.ErrInvalid},
		{"oversize", make([]byte, maxWalletPassword+1), 0600, wallet.ErrInvalid},
		{"public", []byte("password"), 0644, errWalletPermissions},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(passwordFile, tc.data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(passwordFile, tc.mode); err != nil {
				t.Fatal(err)
			}
			got, err := readWalletPassword(passwordFile, info)
			defer clear(got)
			if !errors.Is(err, tc.want) || tc.want == nil && !bytes.Equal(got, tc.data) {
				t.Fatal("unexpected password file result")
			}
		})
	}
	if _, err := readWalletPassword(walletFile, info); !errors.Is(err, wallet.ErrInvalid) {
		t.Fatal("wallet cannot be used as password file")
	}
	if _, err := privateWalletFile(dir); !errors.Is(err, errWalletPermissions) {
		t.Fatal("directory accepted")
	}
	if err := os.Chmod(walletFile, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := privateWalletFile(walletFile); !errors.Is(err, errWalletPermissions) {
		t.Fatal("public wallet file accepted")
	}
	if err := os.Chmod(walletFile, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(walletFile, link); err == nil {
		if _, err := privateWalletFile(link); !errors.Is(err, errWalletPermissions) {
			t.Fatal("symlink accepted")
		}
	}
}

func TestWalletLogConflict(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "daemon.log")
	for _, path := range []string{logFile, logFile + ".galbend.1"} {
		if err := os.WriteFile(path, []byte("private-marker"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, option := range []string{"--wallet-file", "--wallet-password-file"} {
			m := []string{"--wallet", "--wallet-file=" + filepath.Join(dir, "wallet"),
				"--wallet-password-file=" + filepath.Join(dir, "password"),
				option + "=" + path, "--log-file=" + logFile}
			var out, stderr bytes.Buffer
			if code := Run(context.Background(), m, &out, &stderr); code != ExitUsage ||
				!strings.Contains(stderr.String(), "must not be log files") || strings.Contains(stderr.String(), "private-marker") {
				t.Fatal(code, stderr.String())
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != "private-marker" {
				t.Fatal("wallet or password file modified")
			}
		}
	}
	alias := filepath.Join(dir, "alias")
	if err := os.Link(logFile, alias); err == nil && !walletLogConflict(modeOptions{walletFile: alias}, logFile) {
		t.Fatal("hard-link alias accepted")
	}
}

func TestWalletLockValidation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows ACL verification is not implemented")
	}
	dir := t.TempDir()
	m := modeOptions{walletFile: filepath.Join(dir, "wallet"), walletPasswordFile: filepath.Join(dir, "pass")}
	lock := m.walletFile + ".lock"
	if err := os.WriteFile(lock, []byte("marker"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(lock, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := openWallet(m, wallet.Config{}); !errors.Is(err, errWalletPermissions) {
		t.Fatal("public lock accepted", err)
	}
	m.walletPasswordFile = lock
	if _, err := openWallet(m, wallet.Config{}); !errors.Is(err, errWalletFileConflict) {
		t.Fatal("lock alias accepted", err)
	}
	if data, err := os.ReadFile(lock); err != nil || string(data) != "marker" {
		t.Fatal("lock changed", err)
	}
}

func TestWalletStorageReasons(t *testing.T) {
	// The storage reason has priority over the cause that it contains.
	if got := walletReason(errors.Join(wallet.ErrUncertain, os.ErrPermission)); !strings.Contains(got, "durability") {
		t.Fatal(got)
	}
	if got := walletReason(wallet.ErrFileSize); !strings.Contains(got, "size limit") {
		t.Fatal(got)
	}
}
