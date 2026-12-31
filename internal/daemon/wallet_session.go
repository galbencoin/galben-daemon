package daemon

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"time"

	"galben.org/wallet"
)

// maxWalletUnlockSeconds is the longest unlock that the daemon accepts.
const maxWalletUnlockSeconds = 3600

// walletUnlockDuration returns the configured duration or the default one.
func walletUnlockDuration(m modeOptions) time.Duration {
	if m.walletUnlockSeconds == 0 {
		return wallet.DefaultUnlockTimeout
	}
	return time.Duration(m.walletUnlockSeconds) * time.Second
}

// Reauthenticate every unlock using the private password file. Revoke any
// existing session first, so a failed reauthentication leaves it locked. A
// staking session is independent and continues.
func unlockLocalWallet(w *wallet.Wallet, m modeOptions) error {
	w.LockPayments()
	if w.Mode() == wallet.WatchOnly {
		return wallet.ErrLocked
	}
	info, err := privateWalletFile(m.walletFile)
	if err != nil {
		return err
	}
	password, err := readWalletPassword(m.walletPasswordFile, info)
	if err != nil {
		return err
	}
	defer clear(password)
	return w.Unlock(password, walletUnlockDuration(m))
}

// startWalletSession unlocks the wallet if requested and handles the control
// signals. The returned function ends the session. It is nil if there is
// nothing to control.
func startWalletSession(w *wallet.Wallet, m modeOptions, logger *slog.Logger) (func(), error) {
	log := logger.With("component", "wallet")
	diagnostic := logger.With("component", "daemon")
	if m.walletUnlockSeconds != 0 {
		if err := unlockLocalWallet(w, m); err != nil {
			return nil, err
		}
		log.Info("[daemon] Wallet unlocked", "seconds", m.walletUnlockSeconds)
	}
	// The wallet stays locked, so no goroutine is needed.
	if !m.walletControlSignals && m.walletUnlockSeconds == 0 {
		return nil, nil
	}
	var signals <-chan os.Signal
	stopSignals := func() {}
	if m.walletControlSignals {
		var err error
		if signals, stopSignals, err = subscribeWalletSignals(); err != nil {
			w.Lock()
			return nil, err
		}
		log.Info("[daemon] Wallet control ready")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer w.Lock()
		// The wallet locks itself. Poll its mode only to log the event.
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		previous := w.Mode()
		for {
			select {
			case <-ctx.Done():
				return
			case sig := <-signals:
				// Do not start another credential operation during shutdown.
				if ctx.Err() != nil {
					return
				}
				switch walletSignalAction(sig) {
				case "lock":
					w.Lock()
					log.Info("[daemon] Wallet lock requested", "mode", walletMode(w.Mode()))
				case "unlock":
					if err := unlockLocalWallet(w, m); err != nil {
						diagnostic.Error("[daemon] Wallet unlock failed", "reason", walletReason(err), "mode", walletMode(w.Mode()))
					} else {
						log.Info("[daemon] Wallet unlocked", "seconds", int64(walletUnlockDuration(m)/time.Second))
					}
				}
				previous = w.Mode()
			case <-ticker.C:
				current := w.Mode()
				if previous == wallet.Unlocked && current == wallet.Locked {
					log.Info("[daemon] Wallet locked", "reason", "timeout")
				}
				previous = current
			}
		}
	}()
	return func() {
		cancel()
		<-done
		stopSignals()
	}, nil
}

// Only public wallet metadata and already allocated addresses are returned.
// No wallet mutation, signing, balance lookup or history scan is performed.
func inspectWallet(w *wallet.Wallet, out io.Writer) error {
	info := w.Info()
	view := struct {
		Mode             string
		ChainID          string
		Genesis          string
		WatchOnly        bool
		CreationHeight   uint64
		NextAddressIndex uint64
		Addresses        []wallet.Entry
	}{
		Mode:             walletMode(w.Mode()),
		ChainID:          hex.EncodeToString(info.Network.ChainID[:]),
		Genesis:          hex.EncodeToString(info.Network.Genesis[:]),
		WatchOnly:        info.Watch,
		CreationHeight:   info.CreationHeight,
		NextAddressIndex: info.NextAddressIndex,
		Addresses:        w.Addresses(),
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(view)
}
