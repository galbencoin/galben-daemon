package daemon

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math/big"
	"slices"
	"time"

	"galben.org/rpc"
	"galben.org/wallet"
)

// Limits of the plans in memory, and time to wait for the history after a new
// block.
const (
	maxOpenPlans     = 64
	maxSentPlans     = 1024
	walletCurrentFor = 5 * time.Second
	walletRetry      = 100 * time.Millisecond
)

// transferPlan is a transfer that waits for the approval of the user, or the
// result of sending it. The result stays while the wallet is open, because a
// client that loses the answer must be able to ask again without paying twice.
type transferPlan struct {
	id      string
	request wallet.Request
	plan    wallet.Plan
	expires time.Time
	result  walletSendResult
	err     error
}

// walletPlanPart is one transaction of a plan.
type walletPlanPart struct {
	Source     string
	Payments   []walletPaymentView
	Fee, Debit string
}

// walletPlanResult is the result of wallet.prepare.
type walletPlanResult struct {
	PlanID                            string
	Parts                             []walletPlanPart
	TotalAmount, TotalFee, TotalDebit string
	ExpiresSeconds                    int
}

// walletSentTransaction is the outcome of one part.
type walletSentTransaction struct {
	ID     string
	Status wallet.TransactionStatus
}

// walletSendResult is the result of wallet.send.
type walletSendResult struct{ Transactions []walletSentTransaction }

// currentHistory waits until the history belongs to the active tip.
func (m *walletManager) currentHistory(ctx context.Context, s *activeWallet) error {
	if !m.arguments.config.TxIndex || !m.arguments.config.AddressIndex {
		return rpc.ErrWalletIndexes
	}
	for deadline := time.Now().Add(walletCurrentFor); !s.HistoryStatus().Current; {
		if !time.Now().Before(deadline) {
			return rpc.NewError(rpc.CodeHistoryNotCurrent)
		}
		if !miningWait(ctx, walletRetry) {
			return ctx.Err()
		}
	}
	return nil
}

// plan prepares a transfer with the current history and expiry. It repeats the
// operation for a few seconds if a block arrives in the middle, or if an address
// has already signed another payment in this second.
func (m *walletManager) plan(ctx context.Context, s *activeWallet, req *wallet.Request) (wallet.Plan, error) {
	cfg, _, err := walletConfig(m.node, nil)
	if err != nil {
		return wallet.Plan{}, err
	}
	for deadline := time.Now().Add(walletCurrentFor); ; {
		if s.Mode() != wallet.Unlocked {
			return wallet.Plan{}, wallet.ErrLocked
		}
		if err := m.currentHistory(ctx, s); err != nil {
			return wallet.Plan{}, err
		}
		tip, err := cfg.Backend.Tip()
		if err != nil {
			return wallet.Plan{}, err
		}
		req.ValidUntilHeight = tip.Height + paymentValidity
		p, err := s.PrepareTransfer(*req)
		again := errors.Is(err, wallet.ErrTimestamp) || errors.Is(err, wallet.ErrBackend)
		if !again || !time.Now().Before(deadline) {
			return p, err
		}
		if !miningWait(ctx, walletRetry) {
			return wallet.Plan{}, ctx.Err()
		}
	}
}

// prepareTransfer returns a plan to review, without signing anything.
func (m *walletManager) prepareTransfer(ctx context.Context, p *rpc.Params, s *activeWallet) (any, error) {
	if s.Mode() != wallet.Unlocked {
		return nil, wallet.ErrLocked
	}
	fee := defaultFee
	if p.Fee != nil {
		fee = *p.Fee
	}
	var req wallet.Request
	var err error
	if req.Fee, err = wallet.ParseAmount(fee); err != nil {
		return nil, wallet.ErrFee
	}
	for _, x := range p.Payments {
		amount, err := wallet.ParseAmount(x.Amount)
		if err != nil {
			return nil, err
		}
		req.Payments = append(req.Payments, wallet.Payment{Address: x.Address, Amount: amount})
	}
	plan, err := m.plan(ctx, s, &req)
	if err != nil {
		return nil, err
	}
	var id [16]byte
	rand.Read(id[:])
	t := &transferPlan{id: hex.EncodeToString(id[:]), request: req, plan: plan, expires: time.Now().Add(walletPlanTimeout)}
	s.keep(t)
	return t.describe(), nil
}

// keep stores a plan, and forgets the expired and the oldest ones.
func (s *activeWallet) keep(t *transferPlan) {
	now := time.Now()
	s.plans = append(slices.DeleteFunc(s.plans, func(old *transferPlan) bool { return !now.Before(old.expires) }), t)
	if len(s.plans) > maxOpenPlans {
		s.plans = slices.Delete(s.plans, 0, 1)
	}
}

// finish moves a plan to the sent ones, which do not expire.
func (s *activeWallet) finish(t *transferPlan) {
	s.plans = slices.DeleteFunc(s.plans, func(old *transferPlan) bool { return old == t })
	if s.sent = append(s.sent, t); len(s.sent) > maxSentPlans {
		s.sent = slices.Delete(s.sent, 0, 1)
	}
}

// describe converts a plan to text.
func (t *transferPlan) describe() walletPlanResult {
	r := walletPlanResult{PlanID: t.id, ExpiresSeconds: int(walletPlanTimeout / time.Second)}
	amount, fee, debit := new(big.Int), new(big.Int), new(big.Int)
	for _, x := range t.plan.Parts() {
		part := walletPlanPart{Source: x.Source, Fee: x.Fee.String(), Debit: x.Debit.String()}
		for _, p := range x.Payments {
			part.Payments = append(part.Payments, walletPaymentView{p.Address, p.Amount.String()})
			amount.Add(amount, p.Amount.Units())
		}
		fee.Add(fee, x.Fee.Units())
		debit.Add(debit, x.Debit.Units())
		r.Parts = append(r.Parts, part)
	}
	r.TotalAmount, r.TotalFee, r.TotalDebit = amountText(amount), amountText(fee), amountText(debit)
	return r
}

// samePlan compares what the user approved: the sources, the recipients, the
// amounts and the fees. The dates and the order of the sources can differ.
func samePlan(a, b wallet.Plan) bool {
	sorted := func(p wallet.Plan) []wallet.Record {
		parts := p.Parts()
		// No source appears twice in a plan.
		slices.SortFunc(parts, func(x, y wallet.Record) int { return cmp.Compare(x.Source, y.Source) })
		return parts
	}
	return slices.EqualFunc(sorted(a), sorted(b), func(x, y wallet.Record) bool {
		return x.Source == y.Source && x.Fee == y.Fee && slices.Equal(x.Payments, y.Payments)
	})
}

// send signs a plan, saves the signatures and submits every part to the local
// mempool. The relay task announces them. Repeating it returns the same result.
func (m *walletManager) send(ctx context.Context, id string, s *activeWallet) (any, error) {
	find := func(t *transferPlan) bool { return t.id == id }
	if i := slices.IndexFunc(s.sent, find); i >= 0 {
		return s.sent[i].result, s.sent[i].err
	}
	i := slices.IndexFunc(s.plans, find)
	if i < 0 || !time.Now().Before(s.plans[i].expires) {
		return nil, rpc.NewError(rpc.CodePlanNotFound)
	}
	t := s.plans[i]
	if err := m.sign(ctx, t, s); err != nil {
		return nil, err
	}
	// The signatures are saved, so the payment must continue even if the client
	// has gone. What fails here is left to the relay task.
	rejected := 0
	for _, part := range t.plan.Parts() {
		err := s.BroadcastTransfer(part.ID)
		if err != nil {
			m.log.Warn("[daemon] Signed transaction not admitted yet", "reason", relayReason(err))
		}
		row := walletSentTransaction{hex.EncodeToString(part.ID[:]), wallet.StatusSigned}
		if r, ok := s.Record(part.ID); ok {
			row.Status = r.Status
		}
		if row.Status == wallet.StatusRejected {
			rejected++
		}
		t.result.Transactions = append(t.result.Transactions, row)
	}
	if rejected == len(t.result.Transactions) {
		t.err = rpc.NewError(rpc.CodeTransactionRejected)
	}
	s.finish(t)
	m.log.Info("[daemon] Transfer sent", "transactions", len(t.result.Transactions), "rejected", rejected)
	return t.result, t.err
}

// sign signs a plan once. A new block invalidates a plan, so it prepares the
// same transfer again and continues only if the user would see no difference.
func (m *walletManager) sign(ctx context.Context, t *transferPlan, s *activeWallet) error {
	for deadline := time.Now().Add(walletCurrentFor); ; {
		if s.signed(t.plan) {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		_, err := s.SignTransfer(t.plan)
		// The file can hold the signatures even if the operation failed.
		if err == nil || s.signed(t.plan) {
			return nil
		}
		stale := errors.Is(err, wallet.ErrBackend) || errors.Is(err, wallet.ErrTimestamp) || errors.Is(err, wallet.ErrFunds)
		if !stale || !time.Now().Before(deadline) {
			return err
		}
		req := t.request
		plan, err := m.plan(ctx, s, &req)
		if errors.Is(err, wallet.ErrFunds) || err == nil && !samePlan(plan, t.plan) {
			return rpc.NewError(rpc.CodePlanChanged)
		}
		if err != nil {
			return err
		}
		t.request, t.plan = req, plan
	}
}

// signed reports whether the wallet already holds the transactions of a plan. A
// signature does not change the identifier.
func (s *activeWallet) signed(p wallet.Plan) bool {
	parts := p.Parts()
	return len(parts) != 0 && !slices.ContainsFunc(parts, func(r wallet.Record) bool {
		_, ok := s.Record(r.ID)
		return !ok
	})
}
