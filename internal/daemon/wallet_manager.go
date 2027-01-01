package daemon

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"galben.org/node"
	api "galben.org/node/walletapi"
	"galben.org/rpc"
	"galben.org/wallet"
)

// walletExtension ends the name of every managed wallet file.
const walletExtension = ".glbwallet"

// Terms of the transactions that the daemon creates. The fee is what it proposes
// for a payment and what it pays for a stake deposit.
const (
	defaultFee        = "0.00001"
	paymentValidity   = 288
	withdrawValidity  = 24
	walletPlanTimeout = 5 * time.Minute
)

// States of the node that matter to the wallets.
const (
	stateSyncingHeaders = "SyncingHeaders"
	stateSyncingBlocks  = "SyncingBlocks"
	stateStopping       = "Stopping"
)

// searchMargin is the time that a restoration keeps to finish after interrupting
// the search of addresses.
const searchMargin = 3 * time.Second

// walletManager owns the wallet that RPC uses and the tasks that work on it.
// There is at most one open wallet. RPC chooses it by name, or the daemon opens
// a single file at the start and RPC cannot replace it.
type walletManager struct {
	arguments arguments
	node      *node.Node
	dir       string
	logger    *slog.Logger
	log       *slog.Logger
	mining    atomic.Pointer[node.Mining]
	// changes admits one operation that modifies a wallet at a time. The
	// queries and the lock do not use it, so they never wait.
	changes chan struct{}
	current atomic.Pointer[activeWallet]
}

// activeWallet is an open wallet with its background tasks. The two lists of
// plans are only used by the operations that hold the changes of the manager.
type activeWallet struct {
	*wallet.Wallet
	name, path string
	ctx        context.Context
	cancel     context.CancelFunc
	tasks      sync.WaitGroup
	withdrawal atomic.Pointer[withdrawalView]
	// stakeSource is the address of the staking session.
	stakeSource atomic.Pointer[string]

	plans, sent []*transferPlan

	mu     sync.Mutex
	relays map[wallet.ID]*relayState
}

// newWalletManager returns a manager without an open wallet.
func newWalletManager(a arguments, n *node.Node, logger *slog.Logger) *walletManager {
	return &walletManager{arguments: a, node: n, dir: managedWalletDir(a), logger: logger, log: logger.With("component", "wallet"), changes: make(chan struct{}, 1)}
}

// activate describes an open wallet.
func activate(w *wallet.Wallet, name, path string) *activeWallet {
	ctx, cancel := context.WithCancel(context.Background())
	return &activeWallet{Wallet: w, name: name, path: path, ctx: ctx, cancel: cancel, relays: make(map[wallet.ID]*relayState)}
}

// adopt uses a wallet that the daemon opened, without background tasks.
func (m *walletManager) adopt(w *wallet.Wallet) *activeWallet {
	s := activate(w, "", m.arguments.modes.walletFile)
	m.current.Store(s)
	return s
}

// start runs the background tasks of a wallet.
func (m *walletManager) start(s *activeWallet) {
	if m.arguments.config.TxIndex && m.arguments.config.AddressIndex {
		s.tasks.Go(func() { m.synchronize(s) })
	}
	s.tasks.Go(func() { m.relay(s) })
}

// use replaces the open wallet.
func (m *walletManager) use(s *activeWallet) {
	previous := m.current.Swap(s)
	m.start(s)
	if previous != nil {
		m.release(previous)
	}
}

// release stops the tasks of a wallet and closes it. The sessions end first, so
// that nothing else can be signed.
func (m *walletManager) release(s *activeWallet) error {
	s.Lock()
	s.cancel()
	s.tasks.Wait()
	if err := s.Wallet.Close(); err != nil {
		m.logger.With("component", "daemon").Error("[daemon] Close wallet failed")
		return err
	}
	m.log.Info("[daemon] Wallet closed")
	return nil
}

// endMining ends the staking session, because no miner can use it anymore.
func (m *walletManager) endMining() {
	m.mining.Store(nil)
	if s := m.current.Load(); s != nil {
		s.LockStaking()
	}
}

// close closes the wallet in use, if there is one. No request can be active.
func (m *walletManager) close() error {
	if s := m.current.Swap(nil); s != nil {
		return m.release(s)
	}
	return nil
}

// acquire reserves the right to modify the wallets. The caller must release it.
func (m *walletManager) acquire(ctx context.Context) error {
	select {
	case m.changes <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// wait pauses a background task. It returns false when the wallet closes.
func (s *activeWallet) wait(delay time.Duration) bool { return miningWait(s.ctx, delay) }

// errWalletClosed is the answer to any operation that needs an open wallet.
var errWalletClosed = rpc.NewError(rpc.CodeWalletClosed)

// handle runs one request and classifies its error.
func (m *walletManager) handle(ctx context.Context, req rpc.Request) (any, error) {
	s := m.current.Load()
	result, err := m.run(ctx, req, s)
	if err == nil {
		return result, nil
	}
	public := walletRPCError(err)
	// Another request can close the wallet during a query.
	if errors.Is(public, rpc.ErrWalletBackend) && s != nil && m.current.Load() != s {
		public = errWalletClosed
	}
	level := slog.LevelDebug
	if errors.Is(public, rpc.NewError(rpc.CodeStorageError)) {
		level = slog.LevelWarn
	}
	m.log.Log(context.Background(), level, "[daemon] Wallet request failed", "method", req.Method, "reason", walletReason(err))
	return nil, public
}

// walletRPCError returns the public error of a wallet operation. The errors of
// the files come at the end, because the other ones can contain them.
func walletRPCError(err error) error {
	var public *rpc.Error
	var path *fs.PathError
	var link *os.LinkError
	var call *os.SyscallError
	code := ""
	switch {
	case errors.As(err, &public), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, wallet.ErrAuth):
		code = rpc.CodeInvalidPassword
	case errors.Is(err, wallet.ErrNetwork):
		code = rpc.CodeWalletWrongNetwork
	case errors.Is(err, wallet.ErrBusy):
		code = rpc.CodeWalletInUse
	case errors.Is(err, wallet.ErrLocked):
		code = rpc.CodeWalletLocked
	case errors.Is(err, wallet.ErrFunds):
		code = rpc.CodeInsufficientFunds
	case errors.Is(err, wallet.ErrMnemonic):
		code = rpc.CodeInvalidMnemonic
	case errors.Is(err, wallet.ErrAddress):
		code = rpc.CodeInvalidAddress
	case errors.Is(err, wallet.ErrAmount):
		code = rpc.CodeInvalidAmount
	case errors.Is(err, wallet.ErrFee):
		code = rpc.CodeInvalidFee
	case errors.Is(err, wallet.ErrRejected):
		code = rpc.CodeTransactionRejected
	case errors.Is(err, api.ErrHistoryIndex):
		return rpc.ErrWalletIndexes
	case errors.Is(err, wallet.ErrBackend), errors.Is(err, wallet.ErrTimestamp), errors.Is(err, api.ErrChanged):
		return rpc.ErrWalletBackend
	case errors.Is(err, wallet.ErrUncertain), errors.Is(err, wallet.ErrFileSize), errors.Is(err, errWalletPermissions),
		errors.As(err, &path), errors.As(err, &link), errors.As(err, &call):
		code = rpc.CodeStorageError
	case errors.Is(err, wallet.ErrInvalid):
		return rpc.ErrInvalidParams
	default:
		return rpc.ErrUnavailable
	}
	return rpc.NewError(code)
}

// walletErrorCode returns only the code of the public error.
func walletErrorCode(err error) string {
	var public *rpc.Error
	if errors.As(walletRPCError(err), &public) {
		return public.Code
	}
	return rpc.CodeUnavailable
}

// run selects the operation. The methods without parameters receive nil, and the
// other ones have already been validated.
func (m *walletManager) run(ctx context.Context, req rpc.Request, s *activeWallet) (any, error) {
	p, managed := req.Params, m.arguments.modes.managesWallets()
	// The following methods do not need an open wallet.
	switch req.Method {
	case rpc.MethodWalletStatus:
		return m.status(s), nil
	case rpc.MethodWalletFees:
		return walletFees(), nil
	case rpc.MethodWalletMnemonic:
		phrase, err := wallet.GenerateMnemonic()
		return struct{ Mnemonic string }{phrase}, err
	case rpc.MethodWalletList, rpc.MethodWalletCreate, rpc.MethodWalletRestore, rpc.MethodWalletOpen, rpc.MethodWalletClose:
		if !managed {
			return nil, rpc.ErrUnavailable
		}
		if req.Method == rpc.MethodWalletList {
			return m.list(s)
		}
	default:
		if s == nil {
			return nil, errWalletClosed
		}
	}
	// The following ones never wait for another operation.
	switch req.Method {
	case rpc.MethodWalletLock:
		// The deposits of the miner cannot spend anything, so they continue.
		s.LockPayments()
		m.log.Info("[daemon] Wallet locked", "reason", "requested")
		return m.status(s), nil
	case rpc.MethodWalletLockStaking:
		s.LockStaking()
		m.log.Info("[daemon] Wallet staking locked", "reason", "requested")
		return m.status(s), nil
	case rpc.MethodWalletAddresses:
		offset, limit := p.Page()
		return walletAddresses(ctx, s.Wallet, offset, limit)
	case rpc.MethodWalletBalance:
		return s.balance(ctx, p)
	case rpc.MethodWalletHistory, rpc.MethodWalletPending:
		if !m.arguments.config.TxIndex || !m.arguments.config.AddressIndex {
			return nil, rpc.ErrWalletIndexes
		}
		offset, limit := p.Page()
		return s.history(req.Method == rpc.MethodWalletPending, offset, limit), nil
	}
	if err := m.acquire(ctx); err != nil {
		return nil, err
	}
	defer func() { <-m.changes }()
	// The previous operation may have changed the wallet.
	s = m.current.Load()
	switch req.Method {
	case rpc.MethodWalletCreate:
		return m.provision(ctx, p, false)
	case rpc.MethodWalletRestore:
		return m.provision(ctx, p, true)
	case rpc.MethodWalletOpen:
		return m.open(p, s)
	}
	if s == nil {
		return nil, errWalletClosed
	}
	switch req.Method {
	case rpc.MethodWalletClose:
		m.current.Store(nil)
		if err := m.release(s); err != nil {
			return nil, rpc.NewError(rpc.CodeStorageError)
		}
		return m.status(nil), nil
	case rpc.MethodWalletUnlock:
		if err := s.Unlock(p.Password, time.Duration(*p.Seconds)*time.Second); err != nil {
			return nil, err
		}
		m.log.Info("[daemon] Wallet unlocked", "seconds", *p.Seconds)
		return m.status(s), nil
	case rpc.MethodWalletUnlockStaking:
		return m.unlockStaking(p, s)
	case rpc.MethodWalletDiscover:
		if err := discover(ctx, s.Wallet, p.Password); err != nil {
			return nil, err
		}
		return m.status(s), nil
	case rpc.MethodWalletChangePassword:
		if err := s.ChangePassword(p.Password, p.NewPassword); err != nil {
			return nil, err
		}
		s.Lock()
		m.log.Info("[daemon] Wallet password changed")
		return m.status(s), nil
	case rpc.MethodWalletNewAddress:
		label := ""
		if p != nil && p.Label != nil {
			label = *p.Label
		}
		e, err := s.NewAddress(label)
		return walletAddressView{e.Index, e.Address, e.Archived, e.Label}, err
	case rpc.MethodWalletSetAddress:
		return s.setAddress(p)
	case rpc.MethodWalletBackup:
		if err := s.Backup(*p.Path); errors.Is(err, os.ErrExist) {
			return nil, rpc.ErrInvalidParams
		} else if err != nil {
			return nil, err
		}
		m.log.Info("[daemon] Wallet backup saved")
		return struct{ Saved bool }{true}, nil
	case rpc.MethodWalletPrepare:
		return m.prepareTransfer(ctx, p, s)
	case rpc.MethodWalletSend:
		return m.send(ctx, *p.PlanID, s)
	case rpc.MethodGenesisWithdraw:
		return m.withdraw(ctx, *p.Amount, s)
	}
	return nil, rpc.ErrUnavailable
}

// walletStatusResult is the result of wallet.status, and of the operations that
// change it. Staking reports a staking session, which a full one hides in Mode, and
// StakingSeconds the time that it has left.
type walletStatusResult struct {
	Enabled, Managed                                  bool
	Name, Mode                                        string
	Staking                                           bool
	StakingSeconds                                    *uint64 `json:",omitempty"`
	HistoryHeight                                     uint64
	HistoryCurrent, HistoryComplete, DiscoveryPending bool
	Withdrawal                                        *withdrawalView
}

// status describes a wallet. A closed one has no history, so none is missing.
func (m *walletManager) status(s *activeWallet) walletStatusResult {
	r := walletStatusResult{Enabled: true, Managed: m.arguments.modes.managesWallets(), Mode: "closed", HistoryComplete: true}
	if s == nil {
		return r
	}
	h := s.HistoryStatus()
	r.Name, r.Mode, r.Withdrawal = s.name, walletMode(s.Mode()), s.withdrawal.Load()
	r.HistoryHeight, r.HistoryCurrent, r.HistoryComplete, r.DiscoveryPending = h.Height, h.Current, h.Complete, h.DiscoveryPending
	until, staking := s.Staking()
	if r.Staking = staking; staking {
		seconds := uint64(max(time.Until(until), 0) / time.Second)
		r.StakingSeconds = &seconds
	}
	return r
}

// list returns the names of the wallets in the directory.
func (m *walletManager) list(s *activeWallet) (any, error) {
	result := struct {
		Names []string
		Open  string
	}{Names: []string{}}
	if s != nil {
		result.Open = s.name
	}
	entries, err := os.ReadDir(m.dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, e := range entries {
		if name, ok := strings.CutSuffix(e.Name(), walletExtension); ok && rpc.ValidName(name) && e.Type().IsRegular() {
			result.Names = append(result.Names, name)
		}
	}
	slices.Sort(result.Names)
	return result, nil
}

// file returns the path of a managed wallet. A valid name has no separators.
func (m *walletManager) file(name string) string {
	return filepath.Join(m.dir, name+walletExtension)
}

// provision creates a wallet from a phrase and opens it locked. A restored one
// also searches its addresses if the node is synchronized.
func (m *walletManager) provision(ctx context.Context, p *rpc.Params, restore bool) (any, error) {
	if err := createPrivateDir(m.dir); err != nil {
		return nil, err
	}
	path := m.file(*p.Name)
	exists := rpc.NewError(rpc.CodeWalletExists)
	if err := newWalletDestination(path); errors.Is(err, os.ErrExist) {
		return nil, exists
	} else if err != nil {
		return nil, err
	}
	cfg, height, err := walletConfig(m.node, m.logger)
	if err != nil {
		return nil, err
	}
	if err := createWalletLock(path + ".lock"); err != nil {
		return nil, err
	}
	create, message := wallet.Restore, "[daemon] Wallet restored"
	if !restore {
		// No block before this moment can contain the new addresses, including
		// the blocks that the node has not downloaded yet.
		create, message = wallet.CreateFromMnemonic, "[daemon] Wallet created"
		cfg.CreationHeight = max(height, announcedHeight(m.node.Diagnostics()))
	}
	w, err := create(path, p.Password, cfg, string(p.Mnemonic))
	if errors.Is(err, os.ErrExist) {
		return nil, exists
	}
	if err != nil {
		return nil, err
	}
	m.log.Info(message)
	if restore && cfg.Synchronized() {
		m.search(ctx, w, p.Password)
	}
	s := activate(w, *p.Name, path)
	m.use(s)
	return m.status(s), nil
}

// search discovers the addresses of a restored wallet within the time of the
// request. The wallet is already saved, so a failure only leaves the search
// pending.
func (m *walletManager) search(ctx context.Context, w *wallet.Wallet, password []byte) {
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-searchMargin))
		defer cancel()
	}
	if err := discover(ctx, w, password); err != nil {
		m.log.Warn("[daemon] Address discovery pending", "reason", walletReason(err))
	}
}

// discover searches the used addresses of a wallet. It checks the password even
// if the wallet is unlocked, and only opens a session if there is none.
func discover(ctx context.Context, w *wallet.Wallet, password []byte) error {
	if w.Mode() == wallet.Unlocked {
		if err := w.Authenticate(password); err != nil {
			return err
		}
	} else {
		if err := w.Unlock(password, wallet.DefaultUnlockTimeout); err != nil {
			return err
		}
		defer w.LockPayments()
	}
	return w.DiscoverContext(ctx, 0, 0)
}

// open opens a wallet locked. If it is the current one, it only checks the
// password and ends its full session.
func (m *walletManager) open(p *rpc.Params, current *activeWallet) (any, error) {
	path := m.file(*p.Name)
	info, err := privateWalletFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, rpc.NewError(rpc.CodeWalletNotFound)
	}
	if err != nil {
		return nil, err
	}
	if current != nil {
		// Some systems ignore the case of the names.
		if open, err := os.Stat(current.path); err == nil && os.SameFile(info, open) {
			if err := current.Authenticate(p.Password); err != nil {
				return nil, err
			}
			current.LockPayments()
			return m.status(current), nil
		}
	}
	lock := path + ".lock"
	if _, err := privateWalletFile(lock); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := createWalletLock(lock); err != nil {
		return nil, err
	}
	cfg, _, err := walletConfig(m.node, m.logger)
	if err != nil {
		return nil, err
	}
	w, err := wallet.Open(path, p.Password, cfg)
	if err != nil {
		return nil, err
	}
	m.log.Info("[daemon] Wallet opened", "mode", walletMode(w.Mode()))
	s := activate(w, *p.Name, path)
	m.use(s)
	return m.status(s), nil
}

// balance returns the balance of an address, or of the entire wallet.
func (s *activeWallet) balance(ctx context.Context, p *rpc.Params) (any, error) {
	address := ""
	if p != nil && p.Address != nil {
		address = *p.Address
	}
	b, tip, err := s.BalanceAt(ctx, address)
	if errors.Is(err, wallet.ErrAddress) {
		return nil, rpc.ErrInvalidParams
	}
	if err != nil {
		return nil, err
	}
	h := s.HistoryStatus()
	return walletBalance(address, b, tip, h.Current && h.Hash == tip.Hash), nil
}

// history returns one page of the stored records.
func (s *activeWallet) history(pending bool, offset, limit int) any {
	h, records := s.HistoryPage(pending, offset, limit)
	tip := api.Tip{Network: s.Info().Network, Height: h.Height, Hash: h.Hash}
	if h.Hash == [64]byte{} {
		// The history of a wallet that was never synchronized is empty.
		tip.Hash = tip.Network.Genesis
	}
	rows := walletRecords(s.Wallet, records)
	for i, r := range records {
		relayed := s.relayed(r)
		rows[i].Relayed = &relayed
	}
	return walletHistoryResult{walletTip(tip), "retained-and-cached", offset, limit, rows, h.Current}
}

// setAddress changes the parameters that are present.
func (s *activeWallet) setAddress(p *rpc.Params) (any, error) {
	entries := s.Addresses()
	if *p.Index >= uint64(len(entries)) {
		return nil, rpc.ErrInvalidParams
	}
	e := entries[*p.Index]
	if p.Label != nil {
		e.Label = *p.Label
	}
	if p.Archived != nil {
		e.Archived = *p.Archived
	}
	return walletAddressView{e.Index, e.Address, e.Archived, e.Label}, s.SetAddress(e.Index, e.Label, e.Archived)
}

// units converts an amount in minimum units.
func units(n int64) wallet.Amount {
	a, _ := api.FromUnits(big.NewInt(n))
	return a
}

// walletFees returns the accepted fees and the one that the daemon proposes.
func walletFees() any {
	fee, _ := wallet.ParseAmount(defaultFee)
	return struct{ Minimum, Maximum, Default string }{units(api.MinimumFee).String(), units(api.MaximumFee).String(), fee.String()}
}
