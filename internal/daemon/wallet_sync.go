package daemon

import (
	"context"
	"errors"
	"math"
	"time"

	"galben.org/node"
	"galben.org/wallet"
)

// Times of the background tasks of a wallet.
const (
	walletPoll         = 500 * time.Millisecond
	walletSyncInterval = 2 * time.Second
	relayFirstRetry    = 10 * time.Second
	relayLastRetry     = 5 * time.Minute
)

// tipMargin is the distance to the announced height of a node that has the whole
// chain and only waits for the next blocks.
const tipMargin = 2

// announcedHeight returns the highest block that the peers claim to have.
func announcedHeight(d node.Diagnostics) uint64 {
	height := d.Progress.AnnouncedTargetHeight
	for _, p := range d.Peers {
		if p.AnnouncedHeight != nil {
			height = max(height, *p.AnnouncedHeight)
		}
	}
	return height
}

// walletReady reports whether a node has a chain worth reading. During a long
// download, each block would start another scan for nothing. Without peers the
// chain does not advance, and the payments must still work.
//
// The synchronizing states alone do not mean a download. The node also uses them
// while a new block waits for its activation time.
func walletReady(d node.Diagnostics) bool {
	switch d.State {
	case stateStopping:
		return false
	case stateSyncingHeaders, stateSyncingBlocks:
		return announcedHeight(d) <= d.Height+tipMargin
	}
	return true
}

// nodeSynchronized reports whether a node has the current chain, as far as its
// peers know.
func nodeSynchronized(d node.Diagnostics) bool {
	switch d.State {
	case stateSynced:
		return true
	case stateSyncingHeaders, stateSyncingBlocks:
		return d.PeerCounts.Connected != 0 && walletReady(d)
	}
	return false
}

// synchronize keeps the history up to date, so that no query has to do it. It
// scans again when the tip, the mempool or the addresses change.
func (m *walletManager) synchronize(s *activeWallet) {
	type position struct {
		tip       string
		mempool   uint64
		addresses int
	}
	var last position
	var started time.Time
	valid, failure := false, ""
	for ok := true; ok; ok = s.wait(walletPoll) {
		d := m.node.Diagnostics()
		now := position{d.Tip, d.Mempool.Revision, len(s.Addresses())}
		if !walletReady(d) || valid && now == last || time.Since(started) < walletSyncInterval {
			continue
		}
		started = time.Now()
		err := s.SyncContext(s.ctx)
		if s.ctx.Err() != nil {
			return
		}
		// The position is the one before the scan, so a change during it starts
		// another one.
		last, valid = now, err == nil
		if err == nil {
			failure = ""
			continue
		}
		// The next attempt is close. Report each reason only once.
		if reason := walletReason(err); reason != failure && !errors.Is(err, wallet.ErrBackend) {
			failure = reason
			m.log.Warn("[daemon] Wallet synchronization failed", "reason", reason)
		}
	}
}

// relayState is the announcement of one local transaction.
type relayState struct {
	// admitted means that the local mempool has received it since the wallet was
	// opened, and done that the peers have.
	admitted, done bool
	next           time.Time
	delay          time.Duration
}

// unresolved returns every transaction that is not confirmed yet and still could
// be.
func (s *activeWallet) unresolved() []wallet.Record { return s.PendingHistory(0, math.MaxInt) }

// relayed reports whether other nodes know a transaction. It is always true for
// the ones that this wallet did not create.
func (s *activeWallet) relayed(r wallet.Record) bool {
	if !r.Local || r.Status == wallet.StatusConfirmed {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.relays[r.ID]
	return state != nil && state.done
}

// relayable reports whether a record still needs the network: it is local, not
// confirmed, and could still be. A prepared withdrawal needs no signature, so it
// is as ready as a signed payment.
func relayable(r wallet.Record) bool {
	if !r.Local || len(r.Raw) == 0 {
		return false
	}
	switch r.Status {
	case wallet.StatusSigned, wallet.StatusPending, wallet.StatusOrphaned:
		return true
	case wallet.StatusPrepared:
		return r.Source == ""
	}
	return false
}

// relay submits the unconfirmed transactions of the wallet to the local mempool,
// which is empty after a restart, and announces them to the peers.
//
// Each one is announced until it succeeds once, and never again. A periodic
// repetition would tell the network which node owns the transaction, and the
// peers already exchange their mempools.
func (m *walletManager) relay(s *activeWallet) {
	peers := 0
	for ok := true; ok; ok = s.wait(walletPoll) {
		d := m.node.Diagnostics()
		if !walletReady(d) {
			continue
		}
		first := peers == 0 && d.PeerCounts.Connected != 0
		peers = d.PeerCounts.Connected
		for _, r := range s.unresolved() {
			if !relayable(r) || s.ctx.Err() != nil {
				continue
			}
			m.relayRecord(s, r, peers, first)
		}
	}
}

// relayRecord does what is left for one record, if it is time.
func (m *walletManager) relayRecord(s *activeWallet, r wallet.Record, peers int, first bool) {
	s.mu.Lock()
	state := s.relays[r.ID]
	// A transaction can leave the chain long after its announcement.
	if state == nil || state.done && r.Status == wallet.StatusOrphaned {
		state = &relayState{}
		s.relays[r.ID] = state
	}
	if first {
		state.next, state.delay = time.Time{}, 0
	}
	now := *state
	s.mu.Unlock()
	if now.done || now.admitted && peers == 0 || time.Now().Before(now.next) {
		return
	}
	err := s.submit(r)
	now.admitted = err == nil
	if err == nil && peers != 0 {
		err = m.node.BroadcastTransaction(r.Raw)
		now.done = err == nil
	}
	if err != nil {
		now.delay = min(max(2*now.delay, relayFirstRetry), relayLastRetry)
		now.next = time.Now().Add(now.delay)
		m.log.Debug("[daemon] Transaction relay delayed", "admitted", now.admitted, "reason", relayReason(err), "retry", now.delay)
	} else if now.done {
		m.log.Info("[daemon] Transaction relayed", "peers", peers)
	}
	s.mu.Lock()
	*state = now
	s.mu.Unlock()
}

// submit admits a stored transaction in the local mempool. Repeating it has no
// effect.
func (s *activeWallet) submit(r wallet.Record) error {
	if r.Source == "" {
		return s.BroadcastGenesisWithdrawal(r.ID)
	}
	return s.BroadcastTransfer(r.ID)
}

// relayReason returns a stable cause for a failed announcement.
func relayReason(err error) string {
	switch {
	case errors.Is(err, wallet.ErrRejected):
		return "rejected"
	case errors.Is(err, node.ErrRelayDeferred):
		return "deferred"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	default:
		return walletReason(err)
	}
}
