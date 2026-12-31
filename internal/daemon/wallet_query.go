package daemon

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"

	api "galben.org/node/walletapi"
	"galben.org/rpc"
	"galben.org/wallet"
)

// walletTipView identifies the chain state of a result.
type walletTipView struct {
	ChainID, Genesis, Tip string
	Height                uint64
}

// walletTip converts a tip to text.
func walletTip(t api.Tip) walletTipView {
	return walletTipView{hex.EncodeToString(t.Network.ChainID[:]), hex.EncodeToString(t.Network.Genesis[:]), hex.EncodeToString(t.Hash[:]), t.Height}
}

// walletBalanceView contains the balances as decimal text.
type walletBalanceView struct {
	Total, Available, Locked, Immature          string
	PendingIncoming, PendingOutgoing, Spendable string
}

// walletPaymentView is one recipient of a record.
type walletPaymentView struct {
	Address, Amount string
}

// walletRecordView is the public form of a record. It leaves out the signed
// bytes.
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
	// Category and Amount are what a person wants to see of the record.
	Category wallet.Category
	Amount   string
	// Relayed reports whether other nodes know the transaction. Only a running
	// daemon can tell.
	Relayed *bool `json:",omitempty"`
}

// walletRecords converts the records of one page.
func walletRecords(w *wallet.Wallet, records []wallet.Record) []walletRecordView {
	rows := make([]walletRecordView, 0, len(records))
	for _, r := range records {
		payments := make([]walletPaymentView, 0, len(r.Payments))
		for _, p := range r.Payments {
			payments = append(payments, walletPaymentView{p.Address, p.Amount.String()})
		}
		category, amount := w.Categorize(r)
		rows = append(rows, walletRecordView{
			ID: hex.EncodeToString(r.ID[:]), Group: hex.EncodeToString(r.Group[:]), Status: r.Status, Type: r.Type,
			Source: r.Source, Payments: payments, Fee: r.Fee.String(), Debit: r.Debit.String(),
			Timestamp: r.Timestamp, Until: r.Until, Height: r.Height, Confirmations: r.Confirmations,
			Block: hex.EncodeToString(r.Block[:]), Local: r.Local, Internal: r.Internal,
			Category: category, Amount: amount.String(),
		})
	}
	return rows
}

// stableWalletTip returns an error if the active tip is no longer tip.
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

// syncWallet updates the wallet and returns the tip that it corresponds to.
func syncWallet(ctx context.Context, w *wallet.Wallet, b api.Backend) (api.Tip, error) {
	if err := ctx.Err(); err != nil {
		return api.Tip{}, err
	}
	tip, err := b.Tip()
	if err != nil {
		return tip, err
	}
	if err := w.SyncContext(ctx); err != nil {
		return tip, err
	}
	return tip, stableWalletTip(ctx, b, tip)
}

// walletBalanceResult is the JSON result of a balance query.
type walletBalanceResult struct {
	walletTipView
	Address string
	Balance walletBalanceView
	// HistoryCurrent reports whether the pending and spendable amounts are up
	// to date. The other ones always are.
	HistoryCurrent bool
}

// walletBalance converts the balances of a tip.
func walletBalance(address string, b wallet.Balance, tip api.Tip, current bool) walletBalanceResult {
	return walletBalanceResult{walletTip(tip), address, walletBalanceView{
		b.Total.String(), b.Available.String(), b.Locked.String(), b.Immature.String(),
		b.PendingIncoming.String(), b.PendingOutgoing.String(), b.Spendable.String(),
	}, current}
}

// walletHistoryResult is the JSON result of a history or pending query. Current
// reports whether its tip is still the active one.
type walletHistoryResult struct {
	walletTipView
	Scope         string
	Offset, Limit int
	Records       []walletRecordView
	Current       bool
}

// walletAddressView is a public address with the label of its owner.
type walletAddressView struct {
	Index    uint64
	Address  string
	Archived bool
	Label    string
}

// walletAddressesResult is one page of addresses.
type walletAddressesResult struct {
	Offset, Limit, Total int
	Addresses            []walletAddressView
}

// walletAddresses returns a page of the stored addresses. It does not need
// the chain.
func walletAddresses(ctx context.Context, w *wallet.Wallet, offset, limit int) (walletAddressesResult, error) {
	if err := ctx.Err(); err != nil {
		return walletAddressesResult{}, err
	}
	if offset < 0 || limit < 1 || limit > rpc.MaxPageLimit {
		return walletAddressesResult{}, wallet.ErrInvalid
	}
	entries := w.Addresses()
	result := walletAddressesResult{Offset: offset, Limit: limit, Total: len(entries), Addresses: []walletAddressView{}}
	if offset < len(entries) {
		end := offset + min(limit, len(entries)-offset)
		for _, e := range entries[offset:end] {
			if err := ctx.Err(); err != nil {
				return walletAddressesResult{}, err
			}
			result.Addresses = append(result.Addresses, walletAddressView{e.Index, e.Address, e.Archived, e.Label})
		}
	}
	return result, ctx.Err()
}

// Queries synchronize the encrypted cache without unlocking signing keys.
// The mempool is a snapshot rather than a promise of future admission.
func walletQueryResult(ctx context.Context, w *wallet.Wallet, b api.Backend, m modeOptions) (any, error) {
	tip, err := syncWallet(ctx, w, b)
	if err != nil {
		return nil, err
	}
	var view any
	switch m.walletAction {
	case "balance":
		balance, err := w.BalanceContext(ctx, m.walletAddress)
		if err != nil {
			return nil, err
		}
		view = walletBalance(m.walletAddress, balance, tip, true)
	case "history", "pending":
		var records []wallet.Record
		if m.walletAction == "history" {
			records = w.History(m.walletHistoryOffset, m.walletHistoryLimit)
		} else {
			records = w.PendingHistory(m.walletHistoryOffset, m.walletHistoryLimit)
		}
		view = walletHistoryResult{walletTip(tip), "retained-and-cached", m.walletHistoryOffset, m.walletHistoryLimit, walletRecords(w, records), true}
	default:
		return nil, wallet.ErrInvalid
	}
	// Discard the result if the chain changed during the query.
	if err := stableWalletTip(ctx, b, tip); err != nil {
		return nil, err
	}
	return view, nil
}

// queryWallet prints the result of a one-shot query.
func queryWallet(ctx context.Context, w *wallet.Wallet, b api.Backend, m modeOptions, out io.Writer) error {
	view, err := walletQueryResult(ctx, w, b, m)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(view)
}
