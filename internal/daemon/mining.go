package daemon

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"galben.org/daemon/internal/mineripc"
	"galben.org/node"
)

const (
	miningPoll            = 200 * time.Millisecond
	miningAttempts        = 3
	miningWarningInterval = 30 * time.Second
)

type miningJob interface {
	Challenge() [2925]byte
	Refresh() bool
	Complete([16]byte) node.MiningResult
}

type miningSource interface {
	Ready() bool
	Build() (miningJob, error)
}

type nodeMiningSource struct{ *node.Mining }

func (n nodeMiningSource) Build() (miningJob, error) {
	j, err := n.Mining.Build()
	if err != nil {
		return nil, err
	}
	return j, nil
}

type miningWorker interface {
	NewJob(uint64, [2925]byte) error
	Cancel(uint64) error
	Next() (mineripc.Event, error)
	Shutdown() error
	Close()
}

type workerFactory func(context.Context) (miningWorker, error)

// Retain the single session owner. A healthy worker reports at least once
// per second; a blocked stream is aborted by the five-second IPC deadline.
func runMining(ctx context.Context, source miningSource, path, backend string, threads uint64, device string, log *slog.Logger) error {
	return coordinateMining(ctx, source, func(c context.Context) (miningWorker, error) {
		// The child is trusted but its arbitrary stderr is not a daemon log.
		// Keep it separate from protocol stdout; report fixed diagnostics here.
		w, err := mineripc.StartMiner(c, path, backend, threads, device, nil)
		if err != nil {
			return nil, err
		}
		log.With("component", "mining").Info("Miner backend selected", "backend", w.Backend())
		return w, nil
	}, log, time.Second, miningPoll)
}

func coordinateMining(ctx context.Context, source miningSource, start workerFactory, log *slog.Logger, retry, poll time.Duration) error {
	workerLog := log.With("component", "mining")
	for attempt := 1; attempt <= miningAttempts && ctx.Err() == nil; attempt++ {
		// Allow a graceful SHUTDOWN even after the daemon context is cancelled.
		// Session deadlines still bound all I/O and Close always reaps the child.
		w, err := start(context.WithoutCancel(ctx))
		if err == nil {
			workerLog.Info("Miner worker started", "attempt", attempt)
			err = mineSession(ctx, source, w, log, poll)
			w.Close()
		}
		if ctx.Err() != nil {
			if err != nil {
				workerLog.Warn("Miner worker stopped without a clean shutdown")
			}
			return nil
		}
		if errors.Is(err, mineripc.WorkerError(2)) {
			workerLog.Error("Requested miner backend or device unavailable")
			return err
		}
		workerLog.Warn("Miner worker failed", "attempt", attempt)
		if attempt == miningAttempts {
			return errors.New("mining worker retry limit reached")
		}
		if !miningWait(ctx, retry*time.Duration(attempt)) {
			return nil
		}
	}
	return nil
}

func miningWait(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func mineSession(ctx context.Context, source miningSource, worker miningWorker, log *slog.Logger, poll time.Duration) error {
	var id uint64
	var job miningJob
	var started time.Time
	log = log.With("component", "mining")
	var waitCause, failedCause string
	var failures uint64
	var lastWarning time.Time
	waiting := func(cause string) {
		if cause != waitCause {
			log.Debug("Mining waiting", "cause", cause)
			waitCause = cause
		}
	}
	for {
		if ctx.Err() != nil {
			if job != nil {
				if err := worker.Cancel(id); err != nil {
					return err
				}
			}
			return worker.Shutdown()
		}
		if job != nil && (!source.Ready() || job.Refresh()) {
			if err := worker.Cancel(id); err != nil {
				return err
			}
			log.Debug("Mining job cancelled", "job_id", id)
			job = nil
		}
		if job == nil {
			if !source.Ready() {
				cause := "waiting_for_sync"
				if state, ok := source.(interface{ WaitReason() string }); ok {
					if reason := state.WaitReason(); reason != "" {
						cause = reason
					}
				}
				waiting(cause)
				if !miningWait(ctx, poll) {
					continue
				}
				continue
			}
			next, err := source.Build()
			if err != nil {
				// Eligibility, clock or local resource failures do not indicate
				// a broken worker. Wait rather than spinning or restarting it.
				cause, normal := node.MiningBuildCause(err)
				if normal {
					waiting(cause)
				} else {
					waitCause = ""
					now := time.Now()
					if cause != failedCause {
						failedCause, failures = cause, 1
						lastWarning = now
						log.Warn("Mining job construction failed", "cause", cause, "failures", failures)
					} else {
						failures++
						if now.Sub(lastWarning) >= miningWarningInterval {
							log.Warn("Mining job construction failed", "cause", cause, "failures", failures)
							lastWarning = now
						}
					}
				}
				if !miningWait(ctx, poll) {
					continue
				}
				continue
			}
			if ctx.Err() != nil || !source.Ready() || next.Refresh() {
				miningWait(ctx, poll)
				continue
			}
			id++
			if id == 0 {
				return errors.New("mining job ID exhausted")
			}
			if err := worker.NewJob(id, next.Challenge()); err != nil {
				return err
			}
			job = next
			if failures != 0 {
				log.Info("Mining job construction recovered", "cause", failedCause, "failures", failures)
				failedCause, failures = "", 0
				lastWarning = time.Time{}
			}
			waitCause = ""
			started = time.Now()
			log.Debug("Mining job started", "job_id", id)
		}
		event, err := worker.Next()
		if err != nil {
			return err
		}
		// The session normally filters old IDs. Retain the guard at the
		// coordinator boundary too, before touching a retained candidate.
		if event.JobID < id {
			continue
		}
		if event.JobID != id {
			return mineripc.ErrOrder
		}
		if event.Nonce == nil {
			log.Debug("Mining progress", "job_id", id, "hashes", event.Hashes, "hashes_per_second", float64(event.Hashes)/time.Since(started).Seconds())
			continue
		}
		finished := job
		job = nil // SOLUTION has already stopped the search in the worker.
		if ctx.Err() != nil || !source.Ready() || finished.Refresh() {
			log.Debug("Stale mining solution discarded", "job_id", id)
			continue
		}
		result := finished.Complete(*event.Nonce)
		switch result.Status {
		case node.MiningPendingActivation, node.MiningValid:
			log.Info("Mining block accepted", "job_id", id, "block_id", result.BlockID, "status", string(result.Status))
			if result.RelayError != nil {
				log.Warn("Mining block announcement failed", "block_id", result.BlockID)
			}
		case node.MiningInvalidSolution:
			log.Warn("Invalid mining solution rejected", "job_id", id)
			return errors.New("invalid mining proof")
		case node.MiningStale:
			log.Debug("Stale mining solution discarded", "job_id", id)
		default:
			log.Warn("Mining candidate rejected locally", "job_id", id)
			miningWait(ctx, poll)
		}
	}
}
