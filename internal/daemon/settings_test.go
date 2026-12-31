// Stable codes of the invalid settings, and the values for local clients.

package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"galben.org/node"
	"galben.org/rpc"
	"galben.org/wallet"
)

// usageRecord is the last error line in JSON format.
type usageRecord struct{ Level, Msg, Component, Field, Code, Limit string }

func TestInvalidSettings(t *testing.T) {
	for _, tc := range []struct {
		args               string
		field, code, limit string
	}{
		{"--prune-gib=3", "PruneGiB", "below_minimum", "5"},
		{"--p2p-port=0", "P2P.Port", "out_of_range", "1-65535"},
		{"--p2p-port=70000", "P2P.Port", "out_of_range", "1-65535"},
		{"--data-dir=", "DataDir", "required", ""},
		{"--p2p-port=private-value", "P2P.Port", "invalid", ""},
		{"--p2p-max-peers=99999999999999999999", "P2P.MaxPeers", "invalid", ""},
		{"--tx-index=private-value", "TxIndex", "invalid", ""},
		{"--signature-workers=private-value", "Validation.SignatureWorkers", "invalid", ""},
		{"--miner-threads=private-value", "MinerThreads", "invalid", ""},
		{"--log-max-size-mib=private-value", "LogMaxSizeMiB", "invalid", ""},
		{"--log-max-files=0", "LogMaxFiles", "invalid", ""},
		{"--log-components=private-value", "LogComponents", "invalid", ""},
		{"--log-level=private-value", "LogLevel", "invalid", ""},
		{"--p2p-listen-address=private-value", "P2P.ListenAddress", "invalid", ""},
		{"--p2p-bootstrap=private-value", "P2PBootstrap", "invalid", ""},
		{"--mining", "MiningAddress", "invalid", ""},
		{"--mining --miner-path=x --mining-address=private-value", "MiningAddress", "invalid", ""},
		{"--wallet --wallet-file=x --wallet-password-file=x --wallet-unlock-seconds=3601", "WalletUnlockSeconds", "out_of_range", "0-3600"},
		{"--rpc", "", "invalid_arguments", ""},
		{"private-value", "", "invalid_arguments", ""},
		{"--private-value", "", "invalid_arguments", ""},
		{"--rpc-auto --rpc-socket=/private-value", "", "invalid_arguments", ""},
		{"--wallet-dir=private-value", "", "invalid_arguments", ""},
		{"--rpc-auto --wallet --wallet-control-signals", "", "invalid_arguments", ""},
	} {
		var out, stderr bytes.Buffer
		args := append([]string{"--data-dir=private-value", "--log-format=json", "--print-config"}, strings.Fields(tc.args)...)
		code := Run(t.Context(), args, &out, &stderr)
		var r usageRecord
		if err := json.Unmarshal(stderr.Bytes(), &r); err != nil {
			t.Fatal(tc.args, stderr.String(), err)
		}
		if code != ExitUsage || r.Level != "ERROR" || r.Component != "daemon" || r.Field != tc.field || r.Code != tc.code || r.Limit != tc.limit || out.Len() != 0 {
			t.Error(tc, code, r)
		}
		if strings.Contains(stderr.String(), "private-value") {
			t.Error("value in the log", stderr.String())
		}
	}
}

// Every numeric or boolean flag must identify its setting.
func TestFlagSettings(t *testing.T) {
	var out, stderr bytes.Buffer
	defaults, err := node.DefaultConfig()
	if err != nil && !errors.Is(err, node.ErrDefaultDir) {
		t.Fatal(err)
	}
	_, flags, err := parse([]string{"--data-dir", t.TempDir()}, defaults, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	flags.SetOutput(&out)
	flags.PrintDefaults()
	checked := 0
	for _, line := range strings.Split(out.String(), "\n") {
		name, ok := strings.CutPrefix(line, "  -")
		if !ok || strings.HasSuffix(name, " string") || strings.HasPrefix(name, "p2p-bootstrap") {
			continue
		}
		name = strings.Fields(name)[0]
		_, _, err := parse([]string{"--" + name + "=?"}, defaults, &stderr)
		var field *node.FieldError
		if !errors.As(err, &field) || field.Field == "" || strings.Contains(field.Field, "-") || field.Code != node.CodeInvalid {
			t.Error(name, err)
		}
		checked++
	}
	if checked < 40 {
		t.Fatal("flags not found", checked)
	}
}

func TestPublicEndpoints(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		args    []string
		wallets string
		indexes bool
	}{
		{nil, filepath.Join(dir, node.CompiledNetwork(), "wallets"), false},
		{[]string{"--rpc-auto"}, filepath.Join(dir, node.CompiledNetwork(), "wallets"), false},
		{[]string{"--rpc-auto", "--wallet"}, filepath.Join(dir, node.CompiledNetwork(), "wallets"), true},
		{[]string{"--rpc-auto", "--wallet", "--tx-index=false"}, filepath.Join(dir, node.CompiledNetwork(), "wallets"), false},
		{[]string{"--rpc-auto", "--wallet", "--wallet-dir", filepath.Join(dir, "other")}, filepath.Join(dir, "other"), true},
	} {
		var out, stderr bytes.Buffer
		var cfg effectiveConfig
		if code := Run(t.Context(), append([]string{"--data-dir", dir, "--print-config"}, tc.args...), &out, &stderr); code != ExitSuccess {
			t.Fatal(tc, code, stderr.String())
		}
		if err := json.Unmarshal(out.Bytes(), &cfg); err != nil {
			t.Fatal(err)
		}
		auto := len(tc.args) != 0
		if cfg.Version == "" || cfg.RPCRevision != rpc.Revision || cfg.RPCFile != filepath.Join(dir, node.CompiledNetwork(), "rpc", "rpc.json") || cfg.WalletDir != tc.wallets ||
			cfg.RPCAuto != auto || cfg.Services.RPC != auto || cfg.Config.TxIndex != tc.indexes {
			t.Fatal(tc, out.String())
		}
	}
}

func TestLogInsideWalletDirectory(t *testing.T) {
	dir := t.TempDir()
	args := []string{"--data-dir", filepath.Join(dir, "data"), "--rpc-auto", "--wallet", "--wallet-dir", dir, "--log-file", filepath.Join(dir, "log")}
	var out, stderr bytes.Buffer
	if code := Run(t.Context(), args, &out, &stderr); code != ExitUsage || !strings.Contains(stderr.String(), "field=LogFile") {
		t.Fatal(code, stderr.String())
	}
}

func TestFailureCodes(t *testing.T) {
	path := func(err error) error { return &fs.PathError{Op: "open", Path: "private", Err: err} }
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("listen: %w", syscall.EADDRINUSE), "address_in_use"},
		{path(syscall.EACCES), "permission_denied"},
		{path(syscall.ENOSPC), "no_space"},
		{fmt.Errorf("open: %w", node.ErrSpace), "no_space"},
		{errDirectoryLocked, "directory_locked"},
		{fmt.Errorf("lock node directory x: %w", errors.New("busy")), "directory_locked"},
		{fmt.Errorf("lock node directory x: %w", path(syscall.EACCES)), "permission_denied"},
		{errors.New("private"), "other"},
	} {
		// Windows has its own error numbers.
		if got := failureCode(tc.err, "other"); got != tc.want && (runtime.GOOS != "windows" || tc.want == "directory_locked") {
			t.Error(tc.err, got)
		}
	}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{wallet.ErrAuth, rpc.CodeInvalidPassword},
		{fmt.Errorf("%w: x", wallet.ErrNetwork), rpc.CodeWalletWrongNetwork},
		{wallet.ErrBusy, rpc.CodeWalletInUse},
		{wallet.ErrLocked, rpc.CodeWalletLocked},
		{wallet.ErrFunds, rpc.CodeInsufficientFunds},
		{wallet.ErrMnemonic, rpc.CodeInvalidMnemonic},
		{wallet.ErrAddress, rpc.CodeInvalidAddress},
		{wallet.ErrAmount, rpc.CodeInvalidAmount},
		{wallet.ErrFee, rpc.CodeInvalidFee},
		{wallet.ErrInvalid, rpc.CodeInvalidRequest},
		{errors.Join(wallet.ErrRejected, wallet.ErrUncertain), rpc.CodeTransactionRejected},
		{wallet.ErrUncertain, rpc.CodeStorageError},
		{wallet.ErrFileSize, rpc.CodeStorageError},
		{path(syscall.ENOSPC), rpc.CodeStorageError},
		{wallet.ErrBackend, rpc.CodeWalletBackendUnavailable},
		{wallet.ErrTimestamp, rpc.CodeWalletBackendUnavailable},
		{errors.New("private"), rpc.CodeUnavailable},
	} {
		var public *rpc.Error
		if err := walletRPCError(tc.err); !errors.As(err, &public) || public.Code != tc.want || strings.Contains(err.Error(), "private") {
			t.Error(tc.err, err)
		}
	}
}
