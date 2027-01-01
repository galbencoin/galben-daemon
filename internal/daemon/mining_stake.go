package daemon

import (
	"errors"
	"time"

	"galben.org/node"
	"galben.org/rpc"
	"galben.org/wallet"
)

// Reasons to wait for a stake deposit. They are part of mining.status.
const (
	stakeWalletDisabled    = "stake_wallet_disabled"
	stakeWalletClosed      = "stake_wallet_closed"
	stakeWalletLocked      = "stake_wallet_locked"
	stakeInsufficientFunds = "stake_insufficient_funds"
	stakeParentChanged     = "parent_changed"
)

// stakeError means that the next block has no deposit yet. The user or the next
// block can solve it, so it is not a failure of the miner.
type stakeError string

// Error returns the reason.
func (e stakeError) Error() string { return string(e) }

// miningBuildCause also classifies the errors of the deposit.
func miningBuildCause(err error) (string, bool) {
	var stake stakeError
	if errors.As(err, &stake) {
		return string(stake), true
	}
	return node.MiningBuildCause(err)
}

// stakeDeposit is a deposit signed for the block after a parent. The wallet can
// only authorize one, so every candidate on that parent uses the same.
type stakeDeposit struct {
	node.SignedStake
	wallet *activeWallet
	source string
}

// stakedJob is a job that ends with the session that authorized its deposit. The
// next block can be far away, and until then nothing else would replace the job.
type stakedJob struct {
	miningJob
	wallet *activeWallet
}

// Refresh also asks for a new job without the session, so that the miner waits
// and reports the reason.
func (j stakedJob) Refresh() bool {
	_, open := j.wallet.Staking()
	return !open || j.miningJob.Refresh()
}

// stakingSource is a node that mines with the deposits of the local wallet.
type stakingSource struct {
	nodeMiningSource
	wallets *walletManager
	service *localService
	deposit *stakeDeposit
}

// Observe publishes the reason of a pause.
func (s *stakingSource) Observe(cause string) { s.service.observeMining(cause) }

// ObserveSpeed publishes the speed of the search.
func (s *stakingSource) ObserveSpeed(speed float64) { s.service.observeSpeed(speed) }

// Build adds the deposit that the next block needs.
func (s *stakingSource) Build() (miningJob, error) {
	required, err := s.Stake()
	if err != nil {
		return nil, err
	}
	if required.Amount == (wallet.Amount{}) {
		return s.nodeMiningSource.Build()
	}
	if err := s.authorize(required); err != nil {
		return nil, err
	}
	j, err := s.Mining.Build(s.deposit.SignedStake)
	if err != nil {
		return nil, err
	}
	return stakedJob{j, s.deposit.wallet}, nil
}

// authorize keeps the deposit of the parent, or asks the wallet for one. Without
// a staking session, not even an earlier deposit can be used again.
func (s *stakingSource) authorize(required node.StakeRequirement) error {
	if s.wallets == nil {
		return stakeError(stakeWalletDisabled)
	}
	w := s.wallets.current.Load()
	if w == nil {
		return stakeError(stakeWalletClosed)
	}
	source := w.stakeSource.Load()
	if _, open := w.Staking(); !open || source == nil {
		return stakeError(stakeWalletLocked)
	}
	if d := s.deposit; d != nil && d.Parent == required.Parent && d.wallet == w && d.source == *source {
		return nil
	}
	fee, err := wallet.ParseAmount(defaultFee)
	if err != nil {
		return err
	}
	raw, err := w.AuthorizeAutomaticStake(wallet.StakeRequest{Network: required.Network, Parent: required.Parent,
		Producer: required.Producer, Source: *source, Amount: required.Amount, Fee: fee})
	switch {
	case errors.Is(err, wallet.ErrFunds):
		return stakeError(stakeInsufficientFunds)
	case errors.Is(err, wallet.ErrLocked):
		return stakeError(stakeWalletLocked)
	case errors.Is(err, wallet.ErrBackend):
		return stakeError(stakeParentChanged)
	case errors.Is(err, wallet.ErrPolicy):
		// The wallet only signs for the active tip.
		if now, e := s.Stake(); e == nil && now.Parent != required.Parent {
			return stakeError(stakeParentChanged)
		}
	}
	if err != nil {
		return err
	}
	s.deposit = &stakeDeposit{node.SignedStake{Parent: required.Parent, Raw: raw}, w, *source}
	return nil
}

// unlockStaking opens a session that can only sign the deposits of the local
// miner. The daemon fixes the producer, the largest deposit that a block can need
// and the fee.
func (m *walletManager) unlockStaking(p *rpc.Params, s *activeWallet) (any, error) {
	miner := m.mining.Load()
	if miner == nil {
		return nil, rpc.ErrUnavailable
	}
	required, err := miner.Stake()
	if err != nil {
		return nil, rpc.ErrUnavailable
	}
	fee, err := wallet.ParseAmount(defaultFee)
	if err != nil {
		return nil, err
	}
	owned := false
	for _, e := range s.Addresses() {
		owned = owned || e.Address == *p.Address
	}
	if !owned {
		return nil, wallet.ErrAddress
	}
	err = s.UnlockStaking(p.Password, wallet.StakePolicy{
		Enabled: true, AllowedProducers: []wallet.PublicKey{required.Producer}, SourceAddress: *p.Address,
		MaximumStake: required.Maximum, MaximumFee: fee, ExpiresAt: time.Now().Add(time.Duration(*p.Seconds) * time.Second),
	})
	if err != nil {
		return nil, err
	}
	// The mining can end during the unlock, which would open a session that
	// endMining does not see.
	if m.mining.Load() == nil {
		s.LockStaking()
		return nil, rpc.ErrUnavailable
	}
	s.stakeSource.Store(p.Address)
	m.log.Info("[daemon] Wallet unlocked for staking", "seconds", *p.Seconds)
	return m.status(s), nil
}
