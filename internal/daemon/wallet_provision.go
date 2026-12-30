package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"galben.org/node"
	"galben.org/wallet"
)

// Limits of the input files.
const (
	maxWalletRecovery      = 4096
	maxWatchAddressesBytes = 1 << 20
	maxWatchAddresses      = 4096
)

// errWalletFileConflict reports two options that name the same file.
var errWalletFileConflict = errors.New("wallet, lock and input/output files must be distinct")

// Provisioning requires new destinations. The wallet package also commits
// with a no-replace link, so concurrent creation cannot overwrite a wallet.
func newWalletDestination(path string) error {
	if _, err := os.Lstat(path); err == nil {
		return os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	info, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return wallet.ErrInvalid
	}
	return nil
}

// checkWalletProvisioning validates every path before creating anything.
func checkWalletProvisioning(m modeOptions) error {
	if runtime.GOOS == "windows" {
		return errWalletPlatform
	}
	if !m.provisionsWallet() {
		return wallet.ErrInvalid
	}
	// Resolve aliases through existing parent directories; the operator
	// is responsible for keeping these directories under their control.
	input := m.walletRecoveryFile
	if m.walletAction == "create-watch-only" {
		input = m.walletAddressesFile
	}
	paths := []string{m.walletFile, m.walletFile + ".lock", m.walletPasswordFile, input}
	if err := checkDistinctWalletFiles(paths); err != nil {
		return err
	}
	if err := newWalletDestination(m.walletFile); err != nil {
		return err
	}
	// Do not open an existing symlink or non-regular lock file.
	if _, err := privateWalletFile(m.walletFile + ".lock"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := privateWalletFile(m.walletPasswordFile); err != nil {
		return err
	}
	if m.walletAction == "create" {
		return newWalletDestination(m.walletRecoveryFile)
	}
	_, err := privateWalletFile(input)
	return err
}

// checkDistinctWalletFiles compares the paths by name and by file identity,
// so links are also detected.
func checkDistinctWalletFiles(paths []string) error {
	names := make(map[string]bool)
	var files []os.FileInfo
	for _, path := range paths {
		if path == "" {
			return wallet.ErrInvalid
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		dir, err := filepath.EvalSymlinks(filepath.Dir(abs))
		if err != nil {
			return err
		}
		name := filepath.Join(dir, filepath.Base(abs))
		if names[name] {
			return errWalletFileConflict
		}
		names[name] = true
		info, err := os.Lstat(path)
		if err == nil {
			for _, previous := range files {
				if os.SameFile(info, previous) {
					return errWalletFileConflict
				}
			}
			files = append(files, info)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// Save the recovery phrase before committing the encrypted wallet. Publish
// it atomically without replacement, and synchronize it and its directory.
// If publication succeeds but a subsequent step fails, retain the phrase.
func saveWalletRecovery(path, phrase string) (bool, error) {
	return savePrivateWalletOutput(path, ".galbend-recovery-*", func(f *os.File) error { _, err := f.WriteString(phrase); return err })
}

// savePrivateWalletOutput writes a new private file without replacing an
// existing one. It returns true once the file is visible, even if a later
// step fails.
func savePrivateWalletOutput(path, pattern string, write func(*os.File) error) (bool, error) {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return false, err
	}
	defer os.Remove(f.Name())
	if err = write(f); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return false, err
	}
	if closeErr != nil {
		return false, closeErr
	}
	// The link publishes the complete file and fails if the destination
	// exists.
	if err := os.Link(f.Name(), path); err != nil {
		return false, err
	}
	parent, err := os.Open(dir)
	if err != nil {
		return true, err
	}
	defer parent.Close()
	return true, parent.Sync()
}

// provisionLocalWallet creates a wallet for the network of the running node.
func provisionLocalWallet(n *node.Node, m modeOptions) (*wallet.Wallet, bool, error) {
	backend, err := n.WalletBackend()
	if err != nil {
		return nil, false, err
	}
	tip, err := backend.Tip()
	if err != nil {
		return nil, false, err
	}
	return provisionWallet(m, wallet.Config{Network: tip.Network, Backend: backend}, tip.Height)
}

// provisionWallet runs the selected creation action. The boolean reports
// whether the recovery file was written.
func provisionWallet(m modeOptions, cfg wallet.Config, height uint64) (*wallet.Wallet, bool, error) {
	if err := checkWalletProvisioning(m); err != nil {
		return nil, false, err
	}
	password, err := readWalletPassword(m.walletPasswordFile, nil)
	if err != nil {
		return nil, false, err
	}
	defer clear(password)
	if m.walletAction == "create-watch-only" {
		addresses, err := readWatchAddresses(m.walletAddressesFile)
		if err != nil {
			return nil, false, err
		}
		w, err := wallet.CreateWatchOnly(m.walletFile, password, cfg, addresses)
		return w, false, err
	}
	if m.walletAction == "create" {
		cfg.CreationHeight = height
		phrase, err := wallet.GenerateMnemonic()
		if err != nil {
			return nil, false, err
		}
		// Save the phrase before the wallet, so that funds are never at risk.
		saved, err := saveWalletRecovery(m.walletRecoveryFile, phrase)
		if err != nil {
			return nil, saved, err
		}
		w, err := wallet.Restore(m.walletFile, password, cfg, phrase)
		return w, saved, err
	}
	// Restoring unknown historical keys must not claim a new creation
	// height. Index zero is recovered; discovery is a separate operation.
	recovery, err := readWalletInput(m.walletRecoveryFile, nil, maxWalletRecovery)
	if err != nil {
		return nil, false, err
	}
	defer clear(recovery)
	w, err := wallet.Restore(m.walletFile, password, cfg, string(recovery))
	return w, false, err
}

// readWatchAddresses reads a list of unique canonical addresses.
func readWatchAddresses(path string) ([]string, error) {
	raw, err := readWalletInput(path, nil, maxWatchAddressesBytes)
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	addresses := strings.Fields(string(raw))
	if len(addresses) == 0 || len(addresses) > maxWatchAddresses {
		return nil, wallet.ErrInvalid
	}
	seen := make(map[string]bool, len(addresses))
	for _, address := range addresses {
		decoded, err := wallet.DecodeAddress(address)
		if err != nil {
			return nil, wallet.ErrInvalid
		}
		canonical, err := wallet.EncodeAddress(decoded)
		if err != nil || canonical != address || seen[address] {
			return nil, wallet.ErrInvalid
		}
		seen[address] = true
	}
	return addresses, nil
}
