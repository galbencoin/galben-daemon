package daemon

import (
	"context"
	"errors"
	"math/big"
	"math/rand/v2"
	"time"

	"galben.org/node"
	api "galben.org/node/walletapi"
	"galben.org/rpc"
	"galben.org/wallet"
)

// The network accepts one withdrawal per second and recipient. After this number
// of consecutive failures, the daemon gives up.
const (
	withdrawInterval = time.Second
	withdrawAttempts = 30
)

// genesisStatusResult is the result of genesis.status. Available can be
// withdrawn now, and Pending is already in the mempool.
type genesisStatusResult struct {
	Height                      uint64
	Available, Pending, Minimum string
}

// withdrawalView describes the withdrawal in progress: the amount, and how many
// transactions it needs and has already sent.
type withdrawalView struct {
	Requested               string
	Transactions, Submitted int
}

// reserve is what can still be withdrawn from one genesis issuance.
type reserve struct {
	issuance wallet.ID
	free     *big.Int
}

// genesisFunds reads the reserves of the active tip. It subtracts the
// withdrawals of the mempool and the given ones of the wallet, which can have
// left the mempool.
func genesisFunds(ctx context.Context, b api.Backend, own []wallet.Record) (tip api.Tip, funds []reserve, pending *big.Int, err error) {
	pending = new(big.Int)
	if s, ok := b.(api.SnapshotBackend); ok {
		if b, err = s.Snapshot(); err != nil {
			return
		}
	}
	if tip, err = b.Tip(); err != nil {
		return
	}
	issuances, ok := b.(api.GenesisBackend)
	if !ok {
		err = wallet.ErrBackend
		return
	}
	reserved := make(map[wallet.ID]*big.Int)
	seen := make(map[wallet.ID]bool)
	count := func(id, issuance wallet.ID, amount wallet.Amount) {
		if seen[id] {
			return
		}
		seen[id] = true
		if reserved[issuance] == nil {
			reserved[issuance] = new(big.Int)
		}
		reserved[issuance].Add(reserved[issuance], amount.Units())
	}
	if pool, ok := b.(wallet.PendingBackend); ok {
		hash := api.Context{ChainID: tip.Network.ChainID}
		err = pool.Pending(func(raw []byte) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			tx, err := api.Unmarshal(raw)
			if err != nil {
				return err
			}
			x, ok := tx.(*api.GenesisWithdrawal)
			if !ok {
				return nil
			}
			id, err := hash.Hash(tx)
			if err != nil {
				return err
			}
			count(id, x.GenesisTransactionHash, x.Amount)
			pending.Add(pending, x.Amount.Units())
			return nil
		})
		if err != nil {
			return
		}
	}
	for _, r := range own {
		if r.Type == api.TypeGenesisWithdrawal && len(r.Payments) == 1 && r.Status != wallet.StatusRejected {
			count(r.ID, r.Issuance, r.Payments[0].Amount)
		}
	}
	err = issuances.Issuances(func(id wallet.ID, amount wallet.Amount) error {
		free := amount.Units()
		if x := reserved[id]; x != nil {
			free.Sub(free, x)
		}
		// Less than the minimum cannot be withdrawn.
		if free.Cmp(big.NewInt(api.MinimumPayment)) >= 0 {
			funds = append(funds, reserve{id, free})
		}
		return ctx.Err()
	})
	return
}

// genesisStatus describes the reserves without using any wallet.
func genesisStatus(ctx context.Context, n *node.Node) (any, error) {
	b, err := n.WalletBackend()
	if err != nil {
		return nil, rpc.ErrUnavailable
	}
	tip, funds, pending, err := genesisFunds(ctx, b, nil)
	if err != nil {
		return nil, err
	}
	total := new(big.Int)
	for _, r := range funds {
		total.Add(total, r.free)
	}
	return genesisStatusResult{tip.Height, amountText(total), amountText(pending), units(api.MinimumPayment).String()}, nil
}

// amountText formats a sum of amounts. The supply of the network always fits.
func amountText(n *big.Int) string {
	a, _ := api.FromUnits(n)
	return a.String()
}

// withdrawalPart is one transaction of a withdrawal.
type withdrawalPart struct {
	issuance wallet.ID
	amount   wallet.Amount
}

// splitWithdrawal chooses how much to take from each reserve, in the given
// order. It returns nil if they are not enough.
//
// Less than the minimum can never be withdrawn, so a part must not leave such a
// remainder in its issuance, or for the next parts. Only a request that needs
// almost everything can force it.
func splitWithdrawal(funds []reserve, requested *big.Int) []withdrawalPart {
	minimum := big.NewInt(api.MinimumPayment)
	left := new(big.Int).Set(requested)
	var parts []withdrawalPart
	usable := func(n *big.Int) bool { return n.Sign() == 0 || n.Cmp(minimum) >= 0 }
	take := func(r reserve, waste bool) {
		var best *big.Int
		for _, n := range []*big.Int{r.free, left, new(big.Int).Sub(r.free, minimum), new(big.Int).Sub(left, minimum)} {
			fits := n.Cmp(minimum) >= 0 && n.Cmp(r.free) <= 0 && n.Cmp(left) <= 0 && usable(new(big.Int).Sub(left, n))
			if fits && (waste || usable(new(big.Int).Sub(r.free, n))) && (best == nil || n.Cmp(best) > 0) {
				best = n
			}
		}
		if best == nil {
			return
		}
		amount, err := api.FromUnits(best)
		if err != nil {
			return
		}
		parts = append(parts, withdrawalPart{r.issuance, amount})
		left.Sub(left, best)
	}
	for _, waste := range []bool{false, true} {
		parts = nil
		left.Set(requested)
		for _, r := range funds {
			if left.Sign() == 0 {
				break
			}
			take(r, waste)
		}
		if left.Sign() == 0 {
			return parts
		}
	}
	return nil
}

// planWithdrawal selects the issuances at random, so that two users do not always
// compete for the same ones.
func (m *walletManager) planWithdrawal(ctx context.Context, s *activeWallet, requested *big.Int) ([]withdrawalPart, error) {
	b, err := m.node.WalletBackend()
	if err != nil {
		return nil, wallet.ErrBackend
	}
	_, funds, _, err := genesisFunds(ctx, b, s.unresolved())
	if err != nil {
		return nil, err
	}
	rand.Shuffle(len(funds), func(i, j int) { funds[i], funds[j] = funds[j], funds[i] })
	parts := splitWithdrawal(funds, requested)
	if parts == nil {
		return nil, wallet.ErrFunds
	}
	return parts, nil
}

// withdraw starts a withdrawal towards the wallet. It needs no signature, so it
// also works with a locked wallet.
func (m *walletManager) withdraw(ctx context.Context, text string, s *activeWallet) (any, error) {
	amount, err := wallet.ParseAmount(text)
	if err != nil {
		return nil, err
	}
	if !api.ValidPayment(amount) {
		return nil, wallet.ErrAmount
	}
	if s.withdrawal.Load() != nil {
		return nil, rpc.NewError(rpc.CodeWithdrawalInProgress)
	}
	parts, err := m.planWithdrawal(ctx, s, amount.Units())
	if err != nil {
		return nil, err
	}
	view := withdrawalView{Requested: amount.String(), Transactions: len(parts)}
	s.withdrawal.Store(&view)
	m.log.Info("[daemon] Genesis withdrawal started", "transactions", len(parts))
	s.tasks.Go(func() {
		defer s.withdrawal.Store(nil)
		m.runWithdrawal(s, amount.Units(), parts)
	})
	return view, nil
}

// runWithdrawal sends the parts one by one. What is left is lost if the wallet
// closes, but nothing is sent twice.
func (m *walletManager) runWithdrawal(s *activeWallet, left *big.Int, parts []withdrawalPart) {
	submitted, failures := 0, 0
	for len(parts) != 0 {
		err := m.submitWithdrawal(s, parts[0])
		switch {
		case err == nil:
			submitted++
			failures = 0
			left.Sub(left, parts[0].amount.Units())
			parts = parts[1:]
		case s.ctx.Err() != nil:
			return
		case errors.Is(err, wallet.ErrFunds), errors.Is(err, wallet.ErrRejected):
			// Another withdrawal from the same issuance was faster.
			failures++
			if parts, err = m.planWithdrawal(s.ctx, s, left); err != nil {
				failures = withdrawAttempts
			}
		case errors.Is(err, wallet.ErrTimestamp), errors.Is(err, wallet.ErrBackend):
			failures++
		default:
			failures = withdrawAttempts
		}
		if failures >= withdrawAttempts {
			m.log.Warn("[daemon] Genesis withdrawal stopped", "submitted", submitted, "reason", walletReason(err))
			return
		}
		s.withdrawal.Store(&withdrawalView{s.withdrawal.Load().Requested, submitted + len(parts), submitted})
		if len(parts) != 0 && !s.wait(withdrawInterval) {
			return
		}
	}
	m.log.Info("[daemon] Genesis withdrawal finished", "transactions", submitted)
}

// submitWithdrawal sends one part to the first address in use.
func (m *walletManager) submitWithdrawal(s *activeWallet, part withdrawalPart) error {
	b, err := m.node.WalletBackend()
	if err != nil {
		return wallet.ErrBackend
	}
	tip, err := b.Tip()
	if err != nil {
		return err
	}
	entries := s.Addresses()
	if len(entries) == 0 {
		return wallet.ErrBackend
	}
	address := entries[0].Address
	for _, e := range entries {
		if !e.Archived {
			address = e.Address
			break
		}
	}
	r, err := s.PrepareGenesisWithdrawal(part.issuance, wallet.Payment{Address: address, Amount: part.amount}, tip.Height+withdrawValidity)
	if err != nil {
		return err
	}
	if err := s.BroadcastGenesisWithdrawal(r.ID); errors.Is(err, wallet.ErrRejected) {
		return err
	} else if err != nil {
		// The wallet holds the transaction, so the relay task will submit it.
		m.log.Debug("[daemon] Genesis withdrawal not admitted yet", "reason", walletReason(err))
	}
	return nil
}
