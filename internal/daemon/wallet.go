package daemon

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"galben.org/node"
	api "galben.org/node/walletapi"
	"galben.org/wallet"
)

// maxWalletPassword is the maximum size of a password file in bytes.
const maxWalletPassword = 4096

// Errors about the files that protect a wallet.
var (
	errWalletPermissions = errors.New("wallet and password files must be private regular files")
)

// The operator must keep the containing directories under their control.
// Check the opened file identity as well as the path before reading secrets.
func privateWalletFile(path string) (os.FileInfo, error) {
	info, err := api.StatPrivateFile(path)
	return info, walletFileError(err)
}

// walletFileError replaces the errors of private files with those of the
// wallet.
func walletFileError(err error) error {
	switch {
	case errors.Is(err, api.ErrPrivateFile):
		return errWalletPermissions
	case errors.Is(err, api.ErrPrivateFileSize):
		return wallet.ErrInvalid
	}
	return err
}

// readWalletPassword reads the password file. It must not be the wallet
// itself.
func readWalletPassword(path string, walletInfo os.FileInfo) ([]byte, error) {
	return readWalletInput(path, walletInfo, maxWalletPassword)
}

// readWalletInput reads a complete private file, up to limit bytes. The
// caller must clear the result.
func readWalletInput(path string, forbidden os.FileInfo, limit int) ([]byte, error) {
	data, info, err := api.ReadPrivateFile(path, 1, limit)
	if err != nil {
		return nil, walletFileError(err)
	}
	if forbidden != nil && os.SameFile(info, forbidden) {
		clear(data)
		return nil, wallet.ErrInvalid
	}
	return data, nil
}

// openLocalWallet opens a wallet that uses the ledger of the running node.
func openLocalWallet(n *node.Node, m modeOptions, logger *slog.Logger) (*wallet.Wallet, error) {
	cfg, _, err := walletConfig(n, logger)
	if err != nil {
		return nil, err
	}
	return openWallet(m, cfg)
}

// walletConfig connects a wallet with the ledger of the running node. It also
// returns the height of the active tip.
func walletConfig(n *node.Node, logger *slog.Logger) (wallet.Config, uint64, error) {
	backend, err := n.WalletBackend()
	if err != nil {
		return wallet.Config{}, 0, err
	}
	tip, err := backend.Tip()
	if err != nil {
		return wallet.Config{}, 0, err
	}
	synchronized := func() bool { return nodeSynchronized(n.Diagnostics()) }
	return wallet.Config{Network: tip.Network, Backend: backend, Synchronized: synchronized, Logger: logger}, tip.Height, nil
}

// openWallet checks the files and opens an existing wallet.
func openWallet(m modeOptions, cfg wallet.Config) (*wallet.Wallet, error) {
	lock := m.walletFile + ".lock"
	if err := checkDistinctWalletFiles([]string{m.walletFile, lock, m.walletPasswordFile}); err != nil {
		return nil, err
	}
	if _, err := privateWalletFile(lock); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	info, err := privateWalletFile(m.walletFile)
	if err != nil {
		return nil, err
	}
	password, err := readWalletPassword(m.walletPasswordFile, info)
	if err != nil {
		return nil, err
	}
	defer clear(password)
	if err := createWalletLock(lock); err != nil {
		return nil, err
	}
	return wallet.Open(m.walletFile, password, cfg)
}

// createWalletLock creates a missing lock as a private file. On Windows the
// wallet library would create it with the permissions of its directory, and the
// next check could reject it.
func createWalletLock(path string) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	f, err := api.CreatePrivateFile(path)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return f.Close()
}

// comparablePath returns the form of a path that identifies its file. Windows
// ignores the case.
func comparablePath(path string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

// walletMode returns the public name of a mode.
func walletMode(mode wallet.Mode) string {
	switch mode {
	case wallet.WatchOnly:
		return "watch-only"
	case wallet.Unlocked:
		return "unlocked"
	case wallet.StakingOnly:
		return "staking-only"
	default:
		return "locked"
	}
}

// Never log raw errors, filenames, passwords or wallet contents.
func walletReason(err error) string {
	switch {
	case errors.Is(err, wallet.ErrLocked):
		return "wallet locked or operation not permitted"
	case errors.Is(err, wallet.ErrAuth):
		return "invalid password or damaged wallet"
	case errors.Is(err, wallet.ErrNetwork):
		return "network or genesis mismatch"
	case errors.Is(err, wallet.ErrBusy):
		return "wallet in use"
	case errors.Is(err, wallet.ErrFileSize):
		return "wallet file size limit reached"
	case errors.Is(err, wallet.ErrUncertain):
		return "wallet file saved without confirmed durability; check the storage"
	case errors.Is(err, errWalletFileConflict):
		return errWalletFileConflict.Error()
	case errors.Is(err, errWalletPermissions):
		return "wallet, password, recovery and address files must be private regular files"
	case errors.Is(err, os.ErrPermission):
		return "permission denied"
	case errors.Is(err, os.ErrExist):
		return "wallet destination already exists"
	case errors.Is(err, os.ErrNotExist):
		return "wallet input file not found"
	case errors.Is(err, api.ErrHistoryIndex):
		return "wallet synchronization requires transaction and address indexes"
	case errors.Is(err, wallet.ErrBackend):
		return "wallet backend unavailable or tip changed; retry"
	case errors.Is(err, wallet.ErrPolicy):
		return "stake authorization denied"
	case errors.Is(err, wallet.ErrFunds):
		return "insufficient spendable balance"
	case errors.Is(err, wallet.ErrConflict):
		return "stale plan or transaction conflict"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "wallet action cancelled"
	case errors.Is(err, wallet.ErrInvalid):
		return "invalid wallet input"
	default:
		return "wallet operation failed"
	}
}

// Reject overlapping log destinations before logging can append or rotate
// files. Resolve directory aliases and detect existing hard-link aliases.
func walletLogConflict(m modeOptions, logFile string) bool {
	if logFile == "" {
		return false
	}
	canonical := func(path string) string {
		abs, err := filepath.Abs(path)
		if err != nil {
			return comparablePath(filepath.Clean(path))
		}
		dir, err := filepath.EvalSymlinks(filepath.Dir(abs))
		if err == nil {
			abs = filepath.Join(dir, filepath.Base(abs))
		}
		return comparablePath(abs)
	}
	logPath := canonical(logFile)
	logInfo, _ := os.Stat(logFile)
	for _, path := range []string{m.walletFile, m.walletPasswordFile, m.walletFile + ".lock", m.walletRecoveryFile, m.walletAddressesFile, m.walletStakeRequestFile, m.walletStakeOutputFile, m.walletStakePolicyFile} {
		if path == "" {
			continue
		}
		filePath := canonical(path)
		if filePath == logPath || strings.HasPrefix(filePath, logPath+".galbend.") {
			return true
		}
		if info, err := os.Stat(path); err == nil && logInfo != nil && os.SameFile(info, logInfo) {
			return true
		}
	}
	return false
}

// walletCancellationMessage describes a cancelled one-shot action.
func walletCancellationMessage(m modeOptions) string {
	if m.walletAction == "inspect" {
		return "[daemon] Wallet inspection cancelled"
	}
	if m.requiresWalletIndexes() || m.walletAction == "new-address" {
		return "[daemon] Wallet action cancelled"
	}
	return "[daemon] Wallet provisioning cancelled"
}
