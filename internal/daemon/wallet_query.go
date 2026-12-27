package daemon

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"

	api "galben.org/node/walletapi"
	"galben.org/wallet"
)

type walletTipView struct {
	ChainID, Genesis, Tip string
	Height                uint64
}

func walletTip(t api.Tip) walletTipView {
	return walletTipView{hex.EncodeToString(t.Network.ChainID[:]), hex.EncodeToString(t.Network.Genesis[:]), hex.EncodeToString(t.Hash[:]), t.Height}
}

type walletBalanceView struct {
	Total, Available, Locked, Immature          string
	PendingIncoming, PendingOutgoing, Spendable string
}

type walletPaymentView struct {
	Address, Amount string
}

type walletRecordView struct {
	ID, Group                               string
	Status                                  wallet.TransactionStatus
	Type                                    uint8
	Source                                  string
	Payments                                []walletPaymentView
	Fee, Debit                              string
	Timestamp, Until, Height, Confirmations uint64
	Block                                   string
	Local, Internal                         bool
}

func walletRecords(records []wallet.Record) []walletRecordView {
	rows := make([]walletRecordView, 0, len(records))
	for _, r := range records {
		payments := make([]walletPaymentView, 0, len(r.Payments))
		for _, p := range r.Payments {
			payments = append(payments, walletPaymentView{p.Address, p.Amount.String()})
		}
		rows = append(rows, walletRecordView{
			ID: hex.EncodeToString(r.ID[:]), Group: hex.EncodeToString(r.Group[:]), Status: r.Status, Type: r.Type,
			Source: r.Source, Payments: payments, Fee: r.Fee.String(), Debit: r.Debit.String(),
			Timestamp: r.Timestamp, Until: r.Until, Height: r.Height, Confirmations: r.Confirmations,
			Block: hex.EncodeToString(r.Block[:]), Local: r.Local, Internal: r.Internal,
		})
	}
	return rows
}

func stableWalletTip(ctx context.Context, b api.Backend, tip api.Tip) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := b.Tip()
	if err != nil {
		return err
	}
	if current != tip {
		return wallet.ErrBackend
	}
	return nil
}

func syncWallet(ctx context.Context, w *wallet.Wallet, b api.Backend) (api.Tip, error) {
	if err := ctx.Err(); err != nil {
		return api.Tip{}, err
	}
	tip, err := b.Tip()
	if err != nil {
		return tip, err
	}
	if err := w.Sync(); err != nil {
		return tip, err
	}
	return tip, stableWalletTip(ctx, b, tip)
}

// Queries synchronize the encrypted cache without unlocking signing keys.
// The mempool is a snapshot rather than a promise of future admission.
func queryWallet(ctx context.Context, w *wallet.Wallet, b api.Backend, m modeOptions, out io.Writer) error {
	tip, err := syncWallet(ctx, w, b)
	if err != nil {
		return err
	}
	var view any
	switch m.walletAction {
	case "balance":
		balance, err := w.Balance(m.walletAddress)
		if err != nil {
			return err
		}
		view = struct {
			walletTipView
			Address string
			Balance walletBalanceView
		}{walletTip(tip), m.walletAddress, walletBalanceView{
			balance.Total.String(), balance.Available.String(), balance.Locked.String(), balance.Immature.String(),
			balance.PendingIncoming.String(), balance.PendingOutgoing.String(), balance.Spendable.String(),
		}}
	case "history", "pending":
		var records []wallet.Record
		if m.walletAction == "history" {
			records = w.History(m.walletHistoryOffset, m.walletHistoryLimit)
		} else {
			records = w.PendingHistory(m.walletHistoryOffset, m.walletHistoryLimit)
		}
		view = struct {
			walletTipView
			Scope         string
			Offset, Limit int
			Records       []walletRecordView
		}{walletTip(tip), "retained-and-cached", m.walletHistoryOffset, m.walletHistoryLimit, walletRecords(records)}
	default:
		return wallet.ErrInvalid
	}
	if err := stableWalletTip(ctx, b, tip); err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(view)
}
