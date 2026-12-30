//go:build testnet

// Balance, history, pending and stake actions on a real chain.

package daemon

import (
	"bytes"
	"context"
	"crypto/sha3"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"galben.org/node"
	api "galben.org/node/walletapi"
	"galben.org/rpc"
	"galben.org/wallet"
)

func TestWalletQueriesAndStake(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows ACL verification is not implemented")
	}
	root := t.TempDir()
	_, cfg := walletNodeArgs(t, filepath.Join(root, "node"))
	cfg.TxIndex, cfg.AddressIndex = true, true
	var now atomic.Uint64
	now.Store(uint64(time.Now().Unix()))
	rules, err := node.DefaultTestnetRules()
	if err != nil {
		t.Fatal(err)
	}
	rules.MinimumBlockInterval = 1
	params := node.TestnetConsensus{BaseDifficulty: 2, DifficultyGrowthInterval: 100}
	ctx := context.Background()
	n, err := node.OpenWithRules(ctx, cfg, now.Load, nil, nil, false, &params, &rules)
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
	m := modeOptions{walletFile: filepath.Join(root, "wallet"), walletPasswordFile: filepath.Join(root, "password"), walletHistoryLimit: 100}
	password := []byte("test-wallet-password")
	if err := os.WriteFile(m.walletPasswordFile, password, 0600); err != nil {
		t.Fatal(err)
	}
	w, _, err := wallet.Create(m.walletFile, password, wallet.Config{Network: tip.Network, Backend: b})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	source := w.Addresses()[0].Address
	handler := rpcRequestHandler(arguments{config: cfg}, n, w)
	call := func(method string, params *rpc.Params) any {
		t.Helper()
		result, err := handler(ctx, rpc.Request{Version: rpc.Version, Method: method, Params: params})
		if err != nil {
			t.Fatal(method, err)
		}
		return result
	}
	limit := 1
	page := &rpc.Params{Limit: &limit}
	if got := call("wallet.addresses", page).(walletAddressesResult); len(got.Addresses) != 1 || got.Addresses[0].Address != source || got.Limit != limit {
		t.Fatal(got)
	}
	if got := call("wallet.balance", &rpc.Params{Address: &source}).(walletBalanceResult); got.Address != source || got.Balance.Total != "0.00000000" {
		t.Fatal(got)
	}
	if got := call("wallet.history", page).(walletHistoryResult); len(got.Records) != 0 || got.Limit != limit {
		t.Fatal(got)
	}
	other, _ := api.Encode(api.Address{43})
	if _, err := handler(ctx, rpc.Request{Method: "wallet.balance", Params: &rpc.Params{Address: &other}}); !errors.Is(err, rpc.ErrInvalidParams) {
		t.Fatal("unowned address accepted", err)
	}
	disabled := rpcRequestHandler(arguments{}, n, w)
	if _, err := disabled(ctx, rpc.Request{Method: "wallet.history"}); !errors.Is(err, rpc.ErrWalletIndexes) {
		t.Fatal("missing index accepted", err)
	}
	query := func(w *wallet.Wallet, action string, target any) {
		t.Helper()
		m.walletAction = action
		var out bytes.Buffer
		if err := queryWallet(ctx, w, b, m, &out); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(out.Bytes(), target); err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(out.Bytes(), []byte("\"Raw\"")) || bytes.Contains(out.Bytes(), password) {
			t.Fatal("private transaction bytes or password in query")
		}
	}
	var balance struct{ Balance walletBalanceView }
	query(w, "balance", &balance)
	if balance.Balance.Total != "0.00000000" {
		t.Fatal(balance)
	}
	// The first issuance in the compiled public testnet genesis.
	var issuance wallet.ID
	if !decodeStakeHex("323e03d90a1e6c041fbe615380a9471ba7818aac7e434d29c6144b870e2d57f75b5e280dbba4a1c1001688eaa3fdb5d9", issuance[:]) {
		t.Fatal("bad issuance fixture")
	}
	amount, _ := wallet.ParseAmount("0.5")
	r, err := w.PrepareGenesisWithdrawal(issuance, wallet.Payment{Address: source, Amount: amount}, 10)
	if err != nil {
		t.Fatal(err)
	}
	// Wallet timestamps use wall time; advance the fixture clock beyond
	// the withdrawal timestamp before admitting and mining it.
	now.Store(max(now.Load(), r.Timestamp+1))
	if err := w.BroadcastGenesisWithdrawal(r.ID); err != nil {
		t.Fatal(err)
	}
	if got := call("wallet.pending", page).(walletHistoryResult); len(got.Records) != 1 || got.Records[0].Status != wallet.StatusPending {
		t.Fatal(got)
	}
	var history struct{ Records []walletRecordView }
	query(w, "pending", &history)
	if len(history.Records) != 1 || history.Records[0].Status != wallet.StatusPending || history.Records[0].Payments[0].Amount != "0.50000000" {
		t.Fatal(history)
	}
	query(w, "balance", &balance)
	if balance.Balance.PendingIncoming != "0.50000000" || balance.Balance.Spendable != "0.00000000" {
		t.Fatal(balance)
	}
	watch, err := wallet.CreateWatchOnly(filepath.Join(root, "watch"), password, wallet.Config{Network: tip.Network, Backend: b}, []string{source})
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Close()
	query(watch, "pending", &history)
	if len(history.Records) != 1 || history.Records[0].Local {
		t.Fatal(history)
	}
	payout, _ := api.Encode(api.Address{42})
	miner, err := n.OpenMining(payout, true)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(12 * time.Second)
	for !miner.Ready() {
		if time.Now().After(deadline) {
			t.Fatal("mining not ready")
		}
		time.Sleep(20 * time.Millisecond)
	}
	job, err := miner.Build()
	if err != nil {
		t.Fatal(err)
	}
	challenge := job.Challenge()
	var nonce [16]byte
	found := false
	for i := uint64(0); i < 100000; i++ {
		binary.BigEndian.PutUint64(nonce[8:], i)
		hash := sha3.Sum512(append(challenge[:], nonce[:]...))
		if bytes.Compare(hash[:], challenge[2861:]) < 0 {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("no fixture nonce")
	}
	if got := job.Complete(nonce); got.Status != node.MiningPendingActivation {
		t.Fatal(got)
	}
	now.Store(binary.BigEndian.Uint64(challenge[81:89]))
	deadline = time.Now().Add(15 * time.Second)
	for n.Diagnostics().Height == 0 {
		if time.Now().After(deadline) {
			t.Fatal("activation timeout", n.Diagnostics())
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The first answer can be lost. A retry after the confirmation is not a
	// rejection, even if the wallet has not synchronized yet.
	if err := w.BroadcastGenesisWithdrawal(r.ID); err != nil {
		t.Fatal(err)
	}
	if rows := w.History(0, 1); len(rows) != 1 || rows[0].Status != wallet.StatusPending {
		t.Fatal("confirmed payment recorded as rejected", rows)
	}
	query(w, "history", &history)
	if len(history.Records) != 1 || history.Records[0].Status != wallet.StatusConfirmed || history.Records[0].Confirmations != 1 {
		t.Fatal(history)
	}
	query(w, "pending", &history)
	if len(history.Records) != 0 {
		t.Fatal(history)
	}
	m.walletAddress = source
	query(watch, "balance", &balance)
	if balance.Balance.Available != "0.50000000" || balance.Balance.PendingIncoming != "0.00000000" || watch.Mode() != wallet.WatchOnly {
		t.Fatal(balance, watch.Mode())
	}
	m.walletAddress = payout
	var invalid bytes.Buffer
	if err := queryWallet(ctx, watch, b, m, &invalid); !errors.Is(err, wallet.ErrInvalid) || invalid.Len() != 0 {
		t.Fatal("non-owned address accepted", err)
	}
	m.walletAddress = ""
	tip, err = b.Tip()
	if err != nil {
		t.Fatal(err)
	}
	producer := api.Key([api.SeedSize]byte{1}).PublicKey()
	req := stakeRequestFile{ChainID: hex.EncodeToString(tip.Network.ChainID[:]), Genesis: hex.EncodeToString(tip.Network.Genesis[:]), Parent: hex.EncodeToString(tip.Hash[:]), Producer: hex.EncodeToString(producer[:]), Source: source, Amount: "0.1", Fee: "0.00000001"}
	m.walletAction = "stake-authorize"
	m.walletStakeRequestFile = filepath.Join(root, "request")
	m.walletStakeOutputFile = filepath.Join(root, "signed")
	writeJSON := func(path string, v any) {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeJSON(m.walletStakeRequestFile, req)
	if saved, err := authorizeWalletStake(ctx, watch, b, m); saved || !errors.Is(err, wallet.ErrLocked) {
		t.Fatal(saved, err)
	}
	if saved, err := authorizeWalletStake(ctx, w, b, m); !saved || err != nil || w.Mode() != wallet.Locked {
		t.Fatal(saved, err, w.Mode())
	}
	raw, err := os.ReadFile(m.walletStakeOutputFile)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(m.walletStakeOutputFile)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	tx, err := api.Unmarshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	deposit, ok := tx.(*api.StakeDeposit)
	if !ok {
		t.Fatal("not a stake deposit")
	}
	stakeContext := api.Context{ChainID: tip.Network.ChainID, PreviousBlockHash: tip.Hash, PublicKey: producer}
	if err := stakeContext.Verify(deposit, deposit.SenderPublicKey); err != nil {
		t.Fatal(err)
	}
	if saved, err := authorizeWalletStake(ctx, w, b, m); saved || !errors.Is(err, os.ErrExist) {
		t.Fatal(saved, err)
	}
	m.walletStakeOutputFile = filepath.Join(root, "conflicting")
	req.Amount = "0.2"
	writeJSON(m.walletStakeRequestFile, req)
	if saved, err := authorizeWalletStake(ctx, w, b, m); saved || !errors.Is(err, wallet.ErrConflict) {
		t.Fatal(saved, err)
	}
	req.ChainID = strings.Repeat("00", 32)
	writeJSON(m.walletStakeRequestFile, req)
	if saved, err := authorizeWalletStake(ctx, w, b, m); saved || !errors.Is(err, wallet.ErrPolicy) {
		t.Fatal(saved, err)
	}
	req.ChainID = hex.EncodeToString(tip.Network.ChainID[:])
	req.Parent = hex.EncodeToString(tip.Network.Genesis[:])
	writeJSON(m.walletStakeRequestFile, req)
	if saved, err := authorizeWalletStake(ctx, w, b, m); saved || !errors.Is(err, wallet.ErrPolicy) {
		t.Fatal(saved, err)
	}
	req.Parent = hex.EncodeToString(tip.Hash[:])
	producer = api.Key([api.SeedSize]byte{2}).PublicKey()
	req.Producer = hex.EncodeToString(producer[:])
	writeJSON(m.walletStakeRequestFile, req)
	m.walletStakePolicyFile = filepath.Join(root, "policy")
	policy := stakePolicyFile{SourceAddress: source, AllowedProducers: []string{req.Producer}, MaximumStake: "0.1", MaximumFee: "0.00000001", MinimumRemainingBalance: "0.1", ExpiresAt: time.Now().Add(time.Minute)}
	writeJSON(m.walletStakePolicyFile, policy)
	if saved, err := authorizeWalletStake(ctx, w, b, m); saved || !errors.Is(err, wallet.ErrPolicy) {
		t.Fatal(saved, err)
	}
	req.Amount = "0.1"
	writeJSON(m.walletStakeRequestFile, req)
	if saved, err := authorizeWalletStake(ctx, w, b, m); !saved || err != nil || w.Mode() != wallet.Locked {
		t.Fatal(saved, err, w.Mode())
	}
	query(w, "pending", &history)
	if len(history.Records) != 0 {
		t.Fatal("stake was submitted", history)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(m.walletFile)
	if err != nil {
		t.Fatal(err)
	}
	var cached struct {
		Offline, Current bool
		Scope            string
		CachedHeight     uint64
		Records          []walletRecordView
	}
	var out, stderr bytes.Buffer
	// The node is still running, holding the data directory lock. The
	// offline history command must not attempt to open it or contact it.
	args := []string{"--node=false", "--wallet", "--offline", "--wallet-action=history",
		"--wallet-file", m.walletFile, "--wallet-password-file", m.walletPasswordFile, "--data-dir", cfg.DataDir}
	if code := Run(ctx, args, &out, &stderr); code != ExitSuccess || json.Unmarshal(out.Bytes(), &cached) != nil ||
		!cached.Offline || cached.Current || cached.Scope != "cached-only" || cached.CachedHeight != 1 ||
		len(cached.Records) != 1 || cached.Records[0].Status != wallet.StatusConfirmed || cached.Records[0].Confirmations != 1 {
		t.Fatal(code, cached, stderr.String())
	}
	after, err := os.ReadFile(m.walletFile)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("offline history modified wallet", err)
	}
}

func TestWalletQueryMissingIndexAndCLI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows ACL verification is not implemented")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "node")
	_, cfg := walletNodeArgs(t, dir)
	cfg.TxIndex, cfg.AddressIndex = false, false
	ctx := context.Background()
	n, err := node.Open(ctx, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := n.WalletBackend()
	if err != nil {
		t.Fatal(err)
	}
	tip, err := b.Tip()
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Movements(api.Address{1}, func(api.Movement) error { return nil }); !errors.Is(err, api.ErrHistoryIndex) {
		t.Fatal("missing index did not surface", err)
	}
	file := filepath.Join(root, "wallet")
	pass := filepath.Join(root, "password")
	password := []byte("test-password")
	if err := os.WriteFile(pass, password, 0600); err != nil {
		t.Fatal(err)
	}
	w, _, err := wallet.Create(file, password, wallet.Config{Network: tip.Network, Backend: b})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := queryWallet(ctx, w, b, modeOptions{walletAction: "history", walletHistoryLimit: 100}, &out); !errors.Is(err, api.ErrHistoryIndex) || out.Len() != 0 {
		t.Fatal("missing index reported as empty history", err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := n.Close(); err != nil {
		t.Fatal(err)
	}
	// Start a fresh indexed node through the actual daemon entry point.
	indexedDir := filepath.Join(root, "indexed-node")
	for _, action := range []string{"balance", "history", "pending"} {
		args, _ := walletNodeArgs(t, indexedDir)
		args = append(args, "--wallet", "--wallet-file", file, "--wallet-password-file", pass,
			"--tx-index", "--address-index", "--wallet-action", action)
		var stdout, stderr bytes.Buffer
		if code := Run(ctx, args, &stdout, &stderr); code != ExitSuccess || !json.Valid(stdout.Bytes()) ||
			bytes.Contains(stderr.Bytes(), password) || !strings.Contains(stderr.String(), "Wallet closed") || !strings.Contains(stderr.String(), "Node closed") {
			t.Fatal(code, stdout.String(), stderr.String())
		}
	}
}
