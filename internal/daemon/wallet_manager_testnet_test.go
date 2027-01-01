//go:build testnet

// Managed wallets on a real node: files, sessions, payments, announcements,
// genesis withdrawals and stake deposits.

package daemon

import (
	"bytes"
	"context"
	"crypto/sha3"
	"encoding/binary"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"galben.org/node"
	api "galben.org/node/walletapi"
	"galben.org/rpc"
	"galben.org/wallet"
)

// managedNode is a node with a manager, whose clock only advances with the
// blocks of the test.
type managedNode struct {
	t       *testing.T
	node    *node.Node
	config  node.Config
	wallets *walletManager
	service *localService
	clock   atomic.Uint64
	logs    lockedBuffer
}

// openManaged opens a node with blocks that are easy to mine. The options
// contain the seeds, and the data directory can exist.
func openManaged(t *testing.T, dir string, o node.Options) *managedNode {
	t.Helper()
	_, cfg := walletNodeArgs(t, dir)
	cfg.TxIndex, cfg.AddressIndex = true, true
	m := &managedNode{t: t, config: cfg}
	m.clock.Store(uint64(time.Now().Unix()) + 1)
	if o.Rules == nil {
		rules, err := node.DefaultTestnetRules()
		if err != nil {
			t.Fatal(err)
		}
		rules.MinimumBlockInterval = 1
		o.Rules = &rules
	}
	o.Consensus = &node.TestnetConsensus{BaseDifficulty: 2, DifficultyGrowthInterval: 100}
	if o.Clock == nil {
		o.Clock = m.now
	}
	n, err := node.OpenWithOptions(context.Background(), cfg, o)
	if err != nil {
		t.Fatal(err)
	}
	m.node = n
	a := arguments{config: cfg, modes: modeOptions{services: services{Node: true, Wallet: true, RPC: true, Mining: true}, rpcAuto: true}}
	logger := slog.New(slog.NewTextHandler(&m.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	m.wallets, m.service = newWalletManager(a, n, logger), newLocalService(a, logger)
	m.service.open(n, m.wallets)
	t.Cleanup(m.close)
	return m
}

// now never goes behind the wall clock, which dates the payments.
func (m *managedNode) now() uint64 { return max(m.clock.Load(), uint64(time.Now().Unix())) }

func (m *managedNode) close() {
	if err := errors.Join(m.wallets.close(), m.node.Close()); err != nil {
		m.t.Error(err)
	}
}

// call runs a method that must work, and converts its result.
func (m *managedNode) call(method string, p rpc.Params, result any) {
	m.t.Helper()
	value, err := m.request(method, p)
	if err != nil {
		m.t.Fatal(method, err)
	}
	raw, err := json.Marshal(value)
	if err == nil && result != nil {
		err = json.Unmarshal(raw, result)
	}
	if err != nil {
		m.t.Fatal(method, err)
	}
}

// fails runs a method that must return a code.
func (m *managedNode) fails(code, method string, p rpc.Params) {
	m.t.Helper()
	value, err := m.request(method, p)
	var public *rpc.Error
	if !errors.As(err, &public) || public.Code != code {
		m.t.Fatal(method, value, err)
	}
}

// request sends parameters only if there are any, like a client.
func (m *managedNode) request(method string, p rpc.Params) (any, error) {
	ctx, cancel := context.WithTimeout(m.t.Context(), rpcWalletTimeout)
	defer cancel()
	req := rpc.Request{Version: rpc.Version, Method: method}
	if raw, _ := json.Marshal(p); string(raw) != "{}" {
		req.Params = &p
	}
	return m.service.handle(ctx, req)
}

// create creates and unlocks a wallet. It returns its first address.
func (m *managedNode) create(name, password string) string {
	m.t.Helper()
	var phrase struct{ Mnemonic rpc.Secret }
	m.call(rpc.MethodWalletMnemonic, rpc.Params{}, &phrase)
	m.call(rpc.MethodWalletCreate, rpc.Params{Name: &name, Password: rpc.Secret(password), Mnemonic: phrase.Mnemonic}, nil)
	seconds := uint64(3600)
	m.call(rpc.MethodWalletUnlock, rpc.Params{Password: rpc.Secret(password), Seconds: &seconds}, nil)
	var r walletAddressesResult
	m.call(rpc.MethodWalletAddresses, rpc.Params{}, &r)
	return r.Addresses[0].Address
}

// peer opens another node connected to this one, with the same clock and rules. It
// returns when this node has a peer to compare its chain with.
func (m *managedNode) peer(dir string, rules *node.TestnetRules) *managedNode {
	m.t.Helper()
	b := openManaged(m.t, dir, node.Options{Rules: rules, Bootstrap: m.seed(), Clock: m.now})
	waitFor(m.t, "peer", func() bool { return m.node.Diagnostics().Synchronized && b.node.Diagnostics().Synchronized })
	return b
}

// alone closes the peer and waits until the node notices it.
func (m *managedNode) alone(b *managedNode) {
	m.t.Helper()
	b.close()
	waitFor(m.t, "disconnection", func() bool { d := m.node.Diagnostics(); return d.PeerCounts.Connected == 0 && !d.Synchronized })
}

// withdrawn waits for the end of a withdrawal.
func (m *managedNode) withdrawn() (view withdrawalView) {
	m.t.Helper()
	waitFor(m.t, "withdrawal", func() bool {
		view = *m.status().Withdrawal
		return view.State != withdrawalRunning
	})
	return
}

func (m *managedNode) status() (r walletStatusResult) {
	m.t.Helper()
	m.call(rpc.MethodWalletStatus, rpc.Params{}, &r)
	return
}

func (m *managedNode) balance() walletBalanceView {
	m.t.Helper()
	var r walletBalanceResult
	m.call(rpc.MethodWalletBalance, rpc.Params{}, &r)
	return r.Balance
}

// mine adds one block with the given source of jobs.
func (m *managedNode) mine(source miningSource) {
	m.t.Helper()
	height := m.node.Diagnostics().Height
	waitFor(m.t, "mining", source.Ready)
	job, err := source.Build()
	if err != nil {
		m.t.Fatal(err)
	}
	challenge := job.Challenge()
	var nonce [16]byte
	for i := uint64(0); ; i++ {
		binary.BigEndian.PutUint64(nonce[8:], i)
		hash := sha3.Sum512(append(challenge[:], nonce[:]...))
		if bytes.Compare(hash[:], challenge[2861:]) < 0 {
			break
		}
	}
	if r := job.Complete(nonce); r.Status != node.MiningPendingActivation && r.Status != node.MiningValid {
		m.t.Fatal(r)
	}
	// The block becomes active at its own date.
	m.clock.Store(max(m.clock.Load(), binary.BigEndian.Uint64(challenge[81:89])))
	waitFor(m.t, "activation", func() bool { return m.node.Diagnostics().Height == height+1 })
}

// openMiner prepares the miner of an isolated node, which can only create the first
// block without peers.
func (m *managedNode) openMiner(address string) *stakingSource {
	m.t.Helper()
	miner, err := m.node.OpenMining(address, true)
	if err != nil {
		m.t.Fatal(err)
	}
	m.wallets.mining.Store(miner)
	return &stakingSource{nodeMiningSource: nodeMiningSource{miner}, wallets: m.wallets, service: m.service}
}

// seed returns the address that another node needs to connect.
func (m *managedNode) seed() []string {
	d := m.node.Diagnostics()
	for _, a := range d.ListenAddresses {
		if strings.Contains(a, "/tcp/") {
			return []string{a + "/p2p/" + d.PeerID}
		}
	}
	m.t.Fatal("no TCP address", d.ListenAddresses)
	return nil
}

func pointer[T any](v T) *T { return &v }

func TestManagedWallets(t *testing.T) {
	m := openManaged(t, t.TempDir(), node.Options{})
	if r := m.status(); !r.Enabled || !r.Managed || r.Mode != "closed" || r.Name != "" {
		t.Fatal(r)
	}
	password, other := rpc.Secret("secret-password"), rpc.Secret("other-password")
	for _, method := range []string{rpc.MethodWalletBalance, rpc.MethodWalletHistory, rpc.MethodWalletClose, rpc.MethodWalletLock} {
		m.fails(rpc.CodeWalletClosed, method, rpc.Params{})
	}
	first := m.create("first", string(password))
	mnemonic := rpc.Secret(strings.Repeat("abandon ", 23) + "art")
	m.fails(rpc.CodeWalletExists, rpc.MethodWalletCreate, rpc.Params{Name: pointer("first"), Password: password, Mnemonic: mnemonic})
	m.fails(rpc.CodeInvalidMnemonic, rpc.MethodWalletRestore, rpc.Params{Name: pointer("second"), Password: password, Mnemonic: rpc.Secret("abandon")})
	m.fails(rpc.CodeInvalidRequest, rpc.MethodWalletOpen, rpc.Params{Name: pointer("../first"), Password: password})
	m.fails(rpc.CodeWalletNotFound, rpc.MethodWalletOpen, rpc.Params{Name: pointer("second"), Password: password})
	m.fails(rpc.CodeInvalidPassword, rpc.MethodWalletOpen, rpc.Params{Name: pointer("first"), Password: other})

	var address walletAddressView
	m.call(rpc.MethodWalletNewAddress, rpc.Params{Label: pointer("shop")}, &address)
	if address.Index != 1 || address.Label != "shop" || address.Address == first {
		t.Fatal(address)
	}
	// The omitted parameters keep their value.
	m.call(rpc.MethodWalletSetAddress, rpc.Params{Index: pointer(uint64(1)), Archived: pointer(true)}, &address)
	if address.Label != "shop" || !address.Archived {
		t.Fatal(address)
	}
	m.fails(rpc.CodeInvalidRequest, rpc.MethodWalletSetAddress, rpc.Params{Index: pointer(uint64(2)), Archived: pointer(true)})

	// The lock and the queries do not wait for the operation in progress.
	if err := m.wallets.acquire(t.Context()); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	m.call(rpc.MethodWalletBalance, rpc.Params{}, nil)
	m.call(rpc.MethodWalletAddresses, rpc.Params{}, nil)
	var r walletStatusResult
	m.call(rpc.MethodWalletLockStaking, rpc.Params{}, &r)
	if r.Mode != "unlocked" {
		t.Fatal(r)
	}
	m.call(rpc.MethodWalletLock, rpc.Params{}, &r)
	if r.Mode != "locked" || time.Since(start) > time.Second {
		t.Fatal(r, time.Since(start))
	}
	<-m.wallets.changes
	m.fails(rpc.CodeWalletLocked, rpc.MethodWalletNewAddress, rpc.Params{})

	backup := filepath.Join(t.TempDir(), "copy")
	m.call(rpc.MethodWalletBackup, rpc.Params{Path: &backup}, nil)
	if _, err := privateWalletFile(backup); err != nil {
		t.Fatal(err)
	}
	m.fails(rpc.CodeInvalidRequest, rpc.MethodWalletBackup, rpc.Params{Path: &backup})
	m.call(rpc.MethodWalletChangePassword, rpc.Params{Password: password, NewPassword: other}, &r)
	if r.Mode != "locked" {
		t.Fatal(r)
	}
	m.fails(rpc.CodeInvalidPassword, rpc.MethodWalletUnlock, rpc.Params{Password: password, Seconds: pointer(uint64(5))})

	// Without peers the search of addresses cannot be final.
	m.call(rpc.MethodWalletRestore, rpc.Params{Name: pointer("second"), Password: password, Mnemonic: mnemonic}, &r)
	if r.Name != "second" || r.Mode != "locked" || !r.DiscoveryPending {
		t.Fatal(r)
	}
	m.call(rpc.MethodWalletDiscover, rpc.Params{Password: password}, &r)
	if r.Mode != "locked" || !r.DiscoveryPending {
		t.Fatal(r)
	}
	var list struct {
		Names []string
		Open  string
	}
	m.call(rpc.MethodWalletList, rpc.Params{}, &list)
	if !slices.Equal(list.Names, []string{"first", "second"}) || list.Open != "second" {
		t.Fatal(list)
	}
	// A file from another program must not be opened or listed.
	if err := os.WriteFile(filepath.Join(m.wallets.dir, "not valid"+walletExtension), nil, 0600); err != nil {
		t.Fatal(err)
	}
	m.call(rpc.MethodWalletList, rpc.Params{}, &list)
	if len(list.Names) != 2 {
		t.Fatal(list)
	}
	m.call(rpc.MethodWalletOpen, rpc.Params{Name: pointer("first"), Password: other}, &r)
	if r.Name != "first" {
		t.Fatal(r)
	}
	if _, err := wallet.Open(m.wallets.file("first"), other, wallet.Config{Network: m.wallets.current.Load().Info().Network}); !errors.Is(err, wallet.ErrBusy) {
		t.Fatal("open wallet not reserved", err)
	}
	m.call(rpc.MethodWalletClose, rpc.Params{}, &r)
	if r.Mode != "closed" {
		t.Fatal(r)
	}
	for _, secret := range []string{string(password), string(other), "abandon", first, "shop", backup} {
		if strings.Contains(m.logs.String(), secret) {
			t.Fatal("private data in the log")
		}
	}
}

func TestManagedPayments(t *testing.T) {
	root := t.TempDir()
	m := openManaged(t, filepath.Join(root, "a"), node.Options{})
	address := m.create("main", "password")
	recipient, _ := api.Encode(api.Address{9})
	pay := func(amount string) rpc.Params {
		return rpc.Params{Payments: []rpc.Payment{{Address: recipient, Amount: amount}}}
	}
	var genesis genesisStatusResult
	m.call(rpc.MethodGenesisStatus, rpc.Params{}, &genesis)
	total := genesis.Available
	m.fails(rpc.CodeInvalidAmount, rpc.MethodGenesisWithdraw, rpc.Params{Amount: pointer("0.00001")})
	// A new node does not know the height of the network yet.
	m.fails(rpc.CodeNotSynchronized, rpc.MethodGenesisWithdraw, rpc.Params{Amount: pointer("1.5")})
	if m.status().Withdrawal != nil || m.node.Diagnostics().Mempool.Transactions != 0 {
		t.Fatal("withdrawal without peers")
	}
	b := m.peer(filepath.Join(root, "b"), nil)
	m.fails(rpc.CodeInsufficientFunds, rpc.MethodGenesisWithdraw, rpc.Params{Amount: pointer("999999999")})
	var view withdrawalView
	m.call(rpc.MethodGenesisWithdraw, rpc.Params{Amount: pointer("1.5")}, &view)
	if view != (withdrawalView{Requested: "1.50000000", State: "running", Transactions: 2}) {
		t.Fatal(view)
	}
	m.fails(rpc.CodeWithdrawalInProgress, rpc.MethodGenesisWithdraw, rpc.Params{Amount: pointer("1")})
	if view = m.withdrawn(); view != (withdrawalView{Requested: "1.50000000", State: "finished", Transactions: 2, Submitted: 2}) {
		t.Fatal(view)
	}
	m.call(rpc.MethodGenesisStatus, rpc.Params{}, &genesis)
	before, _ := wallet.ParseAmount(total)
	now, _ := wallet.ParseAmount(genesis.Available)
	if used, err := before.Sub(now); err != nil || used.String() != "1.50000000" || genesis.Pending != used.String() {
		t.Fatal(total, genesis)
	}
	m.fails(rpc.CodeInsufficientFunds, rpc.MethodWalletPrepare, pay("1"))
	if b := m.balance(); b.PendingIncoming != "1.50000000" || b.Total != "0.00000000" {
		t.Fatal(b)
	}

	source := m.openMiner(payoutAddress)
	m.mine(source)
	waitFor(t, "history", func() bool { return m.status().HistoryCurrent })
	if b := m.balance(); b.Available != "1.50000000" {
		t.Fatal(b)
	}
	var history walletHistoryResult
	m.call(rpc.MethodWalletHistory, rpc.Params{}, &history)
	withdrawals := 0
	for _, r := range history.Records {
		if r.Category == wallet.CategoryGenesisWithdrawal {
			withdrawals++
		}
		if r.Relayed == nil || !*r.Relayed {
			t.Fatal("confirmed transaction not relayed", r)
		}
	}
	if !history.Current || withdrawals != 2 || history.Scope != "retained-and-cached" {
		t.Fatal(history)
	}

	// The payments also work without peers. These two plans cannot both be paid.
	m.alone(b)
	var plan, conflict walletPlanResult
	m.call(rpc.MethodWalletPrepare, pay("1"), &plan)
	m.call(rpc.MethodWalletPrepare, pay("1.2"), &conflict)
	if len(plan.Parts) != 1 || plan.Parts[0].Source != address || plan.TotalAmount != "1.00000000" || plan.TotalFee != "0.00001000" || plan.TotalDebit != "1.00001000" || plan.ExpiresSeconds != 300 {
		t.Fatal(plan)
	}
	m.call(rpc.MethodWalletLock, rpc.Params{}, nil)
	m.fails(rpc.CodeWalletLocked, rpc.MethodWalletSend, rpc.Params{PlanID: &plan.PlanID})
	m.fails(rpc.CodeWalletLocked, rpc.MethodWalletPrepare, pay("1"))
	m.call(rpc.MethodWalletUnlock, rpc.Params{Password: rpc.Secret("password"), Seconds: pointer(uint64(600))}, nil)
	var sent, repeated walletSendResult
	m.call(rpc.MethodWalletSend, rpc.Params{PlanID: &plan.PlanID}, &sent)
	m.call(rpc.MethodWalletSend, rpc.Params{PlanID: &plan.PlanID}, &repeated)
	if len(sent.Transactions) != 1 || sent.Transactions[0].Status != wallet.StatusPending || !slices.Equal(sent.Transactions, repeated.Transactions) {
		t.Fatal(sent, repeated)
	}
	m.fails(rpc.CodePlanChanged, rpc.MethodWalletSend, rpc.Params{PlanID: &conflict.PlanID})
	m.fails(rpc.CodePlanNotFound, rpc.MethodWalletSend, rpc.Params{PlanID: pointer("missing")})
	m.fails(rpc.CodeInvalidAddress, rpc.MethodWalletPrepare, rpc.Params{Payments: []rpc.Payment{{Address: "glb1", Amount: "1"}}})
	m.fails(rpc.CodeInvalidAmount, rpc.MethodWalletPrepare, pay("x"))
	m.fails(rpc.CodeInvalidFee, rpc.MethodWalletPrepare, rpc.Params{Payments: pay("0.1").Payments, Fee: pointer("1")})
	if m.node.Diagnostics().Mempool.Transactions != 1 {
		t.Fatal("unexpected payments", m.node.Diagnostics().Mempool)
	}
	m.call(rpc.MethodWalletPending, rpc.Params{}, &history)
	if len(history.Records) != 1 || *history.Records[0].Relayed || history.Records[0].Category != wallet.CategorySent || history.Records[0].Amount != "1.00000000" {
		t.Fatal(history)
	}

	// The payment leaves with the first peer, also after opening the wallet
	// again.
	m.call(rpc.MethodWalletClose, rpc.Params{}, nil)
	m.call(rpc.MethodWalletOpen, rpc.Params{Name: pointer("main"), Password: rpc.Secret("password")}, nil)
	m.fails(rpc.CodePlanNotFound, rpc.MethodWalletSend, rpc.Params{PlanID: &plan.PlanID})
	b = m.peer(filepath.Join(root, "b"), nil)
	waitFor(t, "relay", func() bool {
		m.call(rpc.MethodWalletPending, rpc.Params{}, &history)
		return len(history.Records) == 1 && *history.Records[0].Relayed && b.node.Diagnostics().Mempool.Transactions == 1
	})
	if m.status().Mode != "locked" {
		t.Fatal("the relay needs a session")
	}

	// A block between the approval and the signature changes nothing.
	m.call(rpc.MethodWalletUnlock, rpc.Params{Password: rpc.Secret("password"), Seconds: pointer(uint64(600))}, nil)
	waitFor(t, "history", func() bool { return m.status().HistoryCurrent })
	m.call(rpc.MethodWalletPrepare, pay("0.25"), &plan)
	m.mine(source)
	m.call(rpc.MethodWalletSend, rpc.Params{PlanID: &plan.PlanID}, &sent)
	if len(sent.Transactions) != 1 || sent.Transactions[0].Status != wallet.StatusPending {
		t.Fatal(sent)
	}
	for _, private := range []string{address, recipient, plan.PlanID, sent.Transactions[0].ID, "1.50000000"} {
		if strings.Contains(m.logs.String(), private) {
			t.Fatal("private data in the log")
		}
	}
}

// A withdrawal must not continue on a node that no longer follows the network.
func TestInterruptedWithdrawal(t *testing.T) {
	previous := withdrawInterval
	t.Cleanup(func() { withdrawInterval = previous })
	// Longer than the second that separates two withdrawals.
	withdrawInterval = 100 * time.Millisecond
	root := t.TempDir()
	m := openManaged(t, filepath.Join(root, "a"), node.Options{})
	m.create("main", "password")
	b := m.peer(filepath.Join(root, "b"), nil)
	m.call(rpc.MethodGenesisWithdraw, rpc.Params{Amount: pointer("30")}, nil)
	waitFor(t, "first transaction", func() bool { return m.status().Withdrawal.Submitted != 0 })
	m.alone(b)
	view := m.withdrawn()
	if view.State != "stopped" || view.Error != "not_synchronized" || view.Submitted < 1 || view.Submitted >= view.Transactions || view.Transactions != 30 {
		t.Fatal(view)
	}
	if n := m.node.Diagnostics().Mempool.Transactions; n != view.Submitted {
		t.Fatal("wrong number of transactions", n, view)
	}
	m.fails(rpc.CodeNotSynchronized, rpc.MethodGenesisWithdraw, rpc.Params{Amount: pointer("1")})
	if again := m.status().Withdrawal; *again != view {
		t.Fatal("result lost", again)
	}
	// The next withdrawal replaces the result.
	m.peer(filepath.Join(root, "b"), nil)
	m.call(rpc.MethodGenesisWithdraw, rpc.Params{Amount: pointer("1")}, nil)
	if view = m.withdrawn(); view != (withdrawalView{Requested: "1.00000000", State: "finished", Transactions: 1, Submitted: 1}) {
		t.Fatal(view)
	}
	m.call(rpc.MethodWalletClose, rpc.Params{}, nil)
	if m.status().Withdrawal != nil {
		t.Fatal("result of a closed wallet")
	}
}

func TestStakingSource(t *testing.T) {
	rules, err := node.DefaultTestnetRules()
	if err != nil {
		t.Fatal(err)
	}
	rules.MinimumBlockInterval, rules.StakeActivationHeight = 1, 2
	root := t.TempDir()
	m := openManaged(t, filepath.Join(root, "a"), node.Options{Rules: &rules})
	address := m.create("main", "password")
	m.peer(filepath.Join(root, "b"), &rules)
	m.call(rpc.MethodGenesisWithdraw, rpc.Params{Amount: pointer("6")}, nil)
	if view := m.withdrawn(); view.State != withdrawalFinished {
		t.Fatal(view)
	}
	unlock := rpc.Params{Password: rpc.Secret("password"), Seconds: pointer(uint64(3600)), Address: &address}
	m.fails(rpc.CodeUnavailable, rpc.MethodWalletUnlockStaking, unlock)
	source := m.openMiner(address)
	m.mine(source)
	waitFor(t, "next block", source.Ready)

	waits := func(want string) {
		t.Helper()
		_, err := source.Build()
		if cause, normal := miningBuildCause(err); cause != want || !normal {
			t.Fatal(cause, normal, err)
		}
	}
	waits(stakeWalletLocked)
	other, _ := api.Encode(api.Address{9})
	m.fails(rpc.CodeInvalidAddress, rpc.MethodWalletUnlockStaking, rpc.Params{Password: unlock.Password, Seconds: unlock.Seconds, Address: &other})
	var r walletStatusResult
	m.call(rpc.MethodWalletUnlockStaking, unlock, &r)
	if r.Mode != "unlocked" || !r.Staking || r.StakingSeconds == nil || *r.StakingSeconds > *unlock.Seconds {
		t.Fatal(r)
	}
	if _, err := source.Build(); err != nil {
		t.Fatal(err)
	}
	// Another candidate on the same parent uses the same deposit.
	deposit := source.deposit
	if _, err := source.Build(); err != nil || source.deposit != deposit {
		t.Fatal("deposit signed twice", err)
	}
	m.mine(source)
	m.mine(source)
	if b := m.balance(); b.Locked == "0.00000000" {
		t.Fatal("block without a deposit", b)
	}
	// A payment and its session do not interrupt the miner.
	m.call(rpc.MethodWalletUnlock, rpc.Params{Password: unlock.Password, Seconds: pointer(uint64(1))}, nil)
	waitFor(t, "expiry", func() bool { return m.status().Mode == "staking-only" })
	m.mine(source)
	// Neither does locking the wallet, which is locked for everything else.
	m.call(rpc.MethodWalletUnlock, rpc.Params{Password: unlock.Password, Seconds: pointer(uint64(3600))}, nil)
	m.call(rpc.MethodWalletLock, rpc.Params{}, &r)
	if r.Mode != "staking-only" || !r.Staking {
		t.Fatal(r)
	}
	m.fails(rpc.CodeWalletLocked, rpc.MethodWalletNewAddress, rpc.Params{})
	m.fails(rpc.CodeWalletLocked, rpc.MethodWalletPrepare, rpc.Params{Payments: []rpc.Payment{{Address: other, Amount: "1"}}})
	m.mine(source)
	// Only the staking session decides, and its end also discards the job.
	m.call(rpc.MethodWalletUnlock, rpc.Params{Password: unlock.Password, Seconds: pointer(uint64(3600))}, nil)
	waitFor(t, "next block", source.Ready)
	job, err := source.Build()
	if err != nil || job.Refresh() {
		t.Fatal("job not ready", err)
	}
	r = walletStatusResult{}
	m.call(rpc.MethodWalletLockStaking, rpc.Params{}, &r)
	if r.Mode != "unlocked" || r.Staking || r.StakingSeconds != nil || !job.Refresh() {
		t.Fatal(r)
	}
	waits(stakeWalletLocked)
	source.Observe(stakeWalletLocked)
	var mining miningStatusResult
	m.call(rpc.MethodMiningStatus, rpc.Params{}, &mining)
	if !mining.Enabled || mining.Waiting != stakeWalletLocked {
		t.Fatal(mining)
	}
	m.call(rpc.MethodWalletClose, rpc.Params{}, nil)
	waits(stakeWalletClosed)
	m.create("empty", "password")
	var addresses walletAddressesResult
	m.call(rpc.MethodWalletAddresses, rpc.Params{}, &addresses)
	unlock.Address, unlock.Password = &addresses.Addresses[0].Address, rpc.Secret("password")
	m.call(rpc.MethodWalletUnlockStaking, unlock, nil)
	waits(stakeInsufficientFunds)
}
