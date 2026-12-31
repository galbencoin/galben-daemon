package daemon

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"

	"galben.org/wallet"
)

// Offline operations never get a backend, even a mock or cached ledger.
// All live balance, admission, current pending and stake operations require it.
func runOfflineWallet(ctx context.Context, m modeOptions, network wallet.Network, logger *slog.Logger, out io.Writer) (code int) {
	log := logger.With("component", "daemon")
	walletLog := logger.With("component", "wallet")
	if ctx.Err() != nil {
		log.Error(walletCancellationMessage(m))
		return ExitOperational
	}
	// Without a backend, the wallet rejects any operation that needs the
	// chain.
	cfg := wallet.Config{Network: network, Logger: logger}
	var w *wallet.Wallet
	var err error
	if m.provisionsWallet() {
		var saved bool
		w, saved, err = provisionWallet(m, cfg, 0)
		if saved {
			walletLog.Info("[daemon] Recovery file published")
			if err != nil {
				log.Error("[daemon] Recovery file retained; wallet creation did not complete")
			}
		}
	} else {
		w, err = openWallet(m, cfg)
	}
	if err != nil {
		log.Error("[daemon] Offline wallet open or provisioning failed", "reason", walletReason(err))
		return ExitOperational
	}
	defer func() {
		if err := w.Close(); err != nil {
			log.Error("[daemon] Close wallet failed")
			code = ExitOperational
		} else {
			walletLog.Info("[daemon] Wallet closed")
		}
	}()
	walletLog.Info("[daemon] Offline wallet ready", "mode", walletMode(w.Mode()))
	if ctx.Err() != nil {
		log.Error(walletCancellationMessage(m))
		return ExitOperational
	}
	switch m.walletAction {
	case "create", "restore", "create-watch-only", "inspect":
		// Provisioning also returns existing public addresses, never the phrase.
		err = inspectWallet(w, out)
	case "history":
		err = offlineHistory(ctx, w, m, out)
	case "new-address":
		err = offlineNewAddress(ctx, w, m, out)
	default:
		err = wallet.ErrBackend
	}
	if err != nil {
		log.Error("[daemon] Offline wallet action failed", "reason", walletReason(err))
		return ExitOperational
	}
	walletLog.Info("[daemon] Offline wallet action completed", "action", m.walletAction)
	return ExitSuccess
}

// offlineHistory prints the stored records and marks them as not current.
func offlineHistory(ctx context.Context, w *wallet.Wallet, m modeOptions, out io.Writer) error {
	height, records := w.CachedHistory(m.walletHistoryOffset, m.walletHistoryLimit)
	network := w.Info().Network
	view := struct {
		ChainID, Genesis string
		Offline, Current bool
		Scope            string
		CachedHeight     uint64
		Offset, Limit    int
		Records          []walletRecordView
	}{
		hex.EncodeToString(network.ChainID[:]), hex.EncodeToString(network.Genesis[:]),
		true, false, "cached-only", height, m.walletHistoryOffset, m.walletHistoryLimit, walletRecords(w, records),
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(view)
}

// offlineNewAddress unlocks the wallet only to derive the next address.
func offlineNewAddress(ctx context.Context, w *wallet.Wallet, m modeOptions, out io.Writer) error {
	if err := unlockLocalWallet(w, m); err != nil {
		return err
	}
	defer w.Lock()
	if err := ctx.Err(); err != nil {
		return err
	}
	entry, err := w.NewAddress("")
	if err != nil {
		return err
	}
	w.Lock()
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(entry)
}
