//go:build testnet

// Wallet queries while the mempool holds payments without funds.

package daemon

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"galben.org/node"
	api "galben.org/node/walletapi"
	"galben.org/rpc"
	"galben.org/wallet"
)

// The node admits payments whose sender has no funds. Their content must not
// interrupt the queries of a wallet.
func TestWalletQueriesWithUnfundedPayments(t *testing.T) {
	root := t.TempDir()
	_, cfg := walletNodeArgs(t, filepath.Join(root, "node"))
	cfg.TxIndex, cfg.AddressIndex = true, true
	ctx := context.Background()
	n, err := node.Open(ctx, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	b, err := n.WalletBackend()
	if err != nil {
		t.Fatal(err)
	}
	tip, err := b.Tip()
	if err != nil {
		t.Fatal(err)
	}
	w, _, err := wallet.Create(filepath.Join(root, "wallet"), []byte("test-wallet-password"), wallet.Config{Network: tip.Network, Backend: b})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	own, err := wallet.DecodeAddress(w.Addresses()[0].Address)
	if err != nil {
		t.Fatal(err)
	}
	var maximum, half wallet.Amount
	for i := range maximum {
		maximum[i] = 0xff
	}
	half[0] = 0x80
	fee, err := wallet.ParseAmount("0.0001")
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range []api.Recipient{{RecipientAddress: api.Address{7}, Amount: maximum}, {RecipientAddress: own, Amount: half}, {RecipientAddress: own, Amount: half}} {
		key := api.Key([api.SeedSize]byte{byte(i + 1)})
		tx, err := api.Payment(uint64(time.Now().Unix()), tip.Height+100, key.PublicKey(), []api.Recipient{r}, fee)
		if err != nil {
			t.Fatal(err)
		}
		signer := api.Context{ChainID: tip.Network.ChainID}
		if err := signer.Sign(tx, key); err != nil {
			t.Fatal(err)
		}
		raw, err := api.Marshal(tx)
		if err != nil {
			t.Fatal(err)
		}
		if err := b.Submit(raw); err != nil {
			t.Fatal("unfunded payment not admitted", err)
		}
	}
	// The daemon does this in the background.
	if err := w.Sync(); err != nil {
		t.Fatal(err)
	}
	handler := rpcRequestHandler(arguments{config: cfg}, n, w)
	result, err := handler(ctx, rpc.Request{Version: rpc.Version, Method: "wallet.balance"})
	if err != nil {
		t.Fatal(err)
	}
	balance := result.(walletBalanceResult).Balance
	if balance.PendingIncoming != maximum.String() || balance.Spendable != "0.00000000" {
		t.Fatal(balance)
	}
	result, err = handler(ctx, rpc.Request{Version: rpc.Version, Method: "wallet.pending"})
	if err != nil {
		t.Fatal(err)
	}
	if records := result.(walletHistoryResult).Records; len(records) != 2 {
		t.Fatal(records)
	}
}
