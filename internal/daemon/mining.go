package daemon

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"time"

	"galben.org/daemon/internal/mineripc"
	"galben.org/node"
)

// Polling interval, launches of the worker and time between repeated
// warnings.
const (
	miningPoll            = 200 * time.Millisecond
	miningAttempts        = 3
	miningWarningInterval = 30 * time.Second
)

// miningJob is the part of a node job that the coordinator uses.
type miningJob interface {
	Challenge() [2925]byte
	Refresh() bool
	Complete([16]byte) node.MiningResult
}

// miningSource supplies jobs and reports whether mining is possible. The node
// is the real adapter, and tests use a simulated one.
type miningSource interface {
	Ready() bool
	Build() (miningJob, error)
}

// nodeMiningSource adapts node.Mining to the miningSource port.
type nodeMiningSource struct{ *node.Mining }

// Build converts the concrete job to the interface.
func (n nodeMiningSource) Build() (miningJob, error) {
	j, err := n.Mining.Build()
	if err != nil {
		return nil, err
	}
	return j, nil
}

// miningWorker is the port to the process that searches for nonces.
type miningWorker interface {
	NewJob(uint64, [2925]byte) error
	Cancel(uint64) error
	Next() (mineripc.Event, error)
	Shutdown() error
	Close()
}

// workerFactory launches a new worker for each attempt.
type workerFactory func(context.Context) (miningWorker, error)

// minerStart launches one worker and returns the backend that it selected.
type minerStart func(ctx context.Context, backend string) (miningWorker, string, error)

// Retain the single session owner. A healthy worker reports at least once
// per second; a blocked stream is aborted by the five-second IPC deadline.
func runMining(ctx context.Context, source miningSource, path, backend string, threads uint64, device string, log *slog.Logger) error {
	start := func(c context.Context, backend string) (miningWorker, string, error) {
		// The child is trusted but its arbitrary stderr is not a daemon log.
		// Keep it separate from protocol stdout; report fixed diagnostics here.
		w, err := mineripc.StartMiner(c, path, backend, threads, device, nil)
		if err != nil {
			return nil, "", err
		}
		return w, w.Backend(), nil
	}
	return coordinateMining(ctx, source, selectMiner(start, backend, device, log), log, time.Second, miningPoll)
}

// selectMiner keeps the requested backend for every launch, except in auto
// mode without a device. A GPU driver that stalls or kills the worker cannot
// report an error, so the worker never reaches its own CPU fallback. Select
// CPU here after such a startup, and for the last launch if the previous one
// was lost while using a GPU. The choice lasts until the daemon restarts.
func selectMiner(start minerStart, backend, device string, log *slog.Logger) workerFactory {
	log = log.With("component", "mining")
	auto := backend == "auto" && device == ""
	selected, launches := "", 0
	return func(ctx context.Context) (miningWorker, error) {
		launches++
		if auto && selected == "gpu" && launches == miningAttempts {
			log.Warn("[daemon] GPU mining failed repeatedly; using CPU until restart")
			auto, backend = false, "cpu"
		}
		w, name, err := start(ctx, backend)
		selected = name
		if err != nil {
			// Other errors, such as a missing executable, do not depend on
			// the backend.
			timeout := errors.Is(err, context.DeadlineExceeded)
			if auto && (timeout || errors.Is(err, io.ErrUnexpectedEOF)) {
				cause := "unexpected_exit"
				if timeout {
					cause = "timeout"
				}
				log.Warn("[daemon] Automatic miner startup failed; using CPU until restart", "cause", cause)
				auto, backend = false, "cpu"
			}
			return nil, err
		}
		log.Info("[daemon] Miner backend selected", "backend", name)
		return w, nil
	}
}

// coordinateMining keeps a worker running and starts it again after a
// failure, up to the limit of attempts.
func coordinateMining(ctx context.Context, source miningSource, start workerFactory, log *slog.Logger, retry, poll time.Duration) error {
	workerLog := log.With("component", "mining")
	for attempt := 1; attempt <= miningAttempts && ctx.Err() == nil; attempt++ {
		workerLog.Debug("[daemon] Starting miner worker", "attempt", attempt, "attempts", miningAttempts)
		launched := time.Now()
		// Allow a graceful SHUTDOWN even after the daemon context is cancelled.
		// Session deadlines still bound all I/O and Close always reaps the child.
		w, err := start(context.WithoutCancel(ctx))
		if err == nil {
			workerLog.Info("[daemon] Miner worker started", "attempt", attempt, "duration", time.Since(launched).Round(time.Millisecond))
			err = mineSession(ctx, source, w, log, poll)
			w.Close()
		}
		if ctx.Err() != nil {
			if err != nil {
				workerLog.Warn("[daemon] Miner worker stopped without a clean shutdown", "cause", minerCause(err))
			}
			workerLog.Debug("[daemon] Miner worker stopped")
			return nil
		}
		// The user asked for a backend that does not exist here. Retrying is
		// useless.
		if errors.Is(err, mineripc.WorkerError(2)) {
			workerLog.Warn("[daemon] Requested miner backend or device unavailable")
			return err
		}
		workerLog.Warn("[daemon] Miner worker failed", "attempt", attempt, "attempts", miningAttempts, "cause", minerCause(err))
		if attempt == miningAttempts {
			return errors.New("mining worker retry limit reached")
		}
		if !miningWait(ctx, retry*time.Duration(attempt)) {
			return nil
		}
	}
	return nil
}

// miningWait waits for the delay. It returns false if the context ends first.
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

// mineSession runs one worker until the context ends or the worker fails. The
// worker only receives challenges, and the node builds and submits every
// block.
func mineSession(ctx context.Context, source miningSource, worker miningWorker, log *slog.Logger, poll time.Duration) error {
	var id uint64
	var job miningJob
	var started time.Time
	log = log.With("component", "mining")
	var waitCause, failedCause string
	var failures uint64
	var lastWarning time.Time
	meter := miningMeter{log: log, since: time.Now()}
	// Publish the reason of a pause, or an empty text while there is a job.
	observe := func(string) {}
	if o, ok := source.(interface{ Observe(string) }); ok {
		observe = o.Observe
	}
	// Publish the speed of the search too.
	var speed miningSpeed
	observeSpeed := func(float64) {}
	if o, ok := source.(interface{ ObserveSpeed(float64) }); ok {
		observeSpeed = o.ObserveSpeed
	}
	// Log each reason for waiting only once. The user must act if the deposit is
	// missing, so that one is more visible.
	waiting := func(cause string) {
		if cause != waitCause {
			level := slog.LevelDebug
			if strings.HasPrefix(cause, "stake_") {
				level = slog.LevelWarn
			}
			log.Log(ctx, level, "[daemon] Mining waiting", "cause", cause)
			waitCause = cause
			observe(cause)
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
		// The tip or the mempool changed, so replace the job.
		if job != nil && (!source.Ready() || job.Refresh()) {
			if err := worker.Cancel(id); err != nil {
				return err
			}
			log.Debug("[daemon] Mining job cancelled", "job_id", id, "height", meter.height, "hashes", meter.job, "duration", time.Since(started).Round(time.Millisecond))
			job = nil
		}
		if job != nil || waitCause != "" {
			meter.report(waitCause)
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
				cause, normal := miningBuildCause(err)
				if normal {
					waiting(cause)
				} else {
					// Repeated failures are counted and reported once per
					// interval.
					waitCause = ""
					observe(cause)
					now := time.Now()
					if cause != failedCause {
						failedCause, failures = cause, 1
						lastWarning = now
						log.Warn("[daemon] Mining job construction failed", "cause", cause, "failures", failures)
					} else {
						failures++
						if now.Sub(lastWarning) >= miningWarningInterval {
							log.Warn("[daemon] Mining job construction failed", "cause", cause, "failures", failures)
							lastWarning = now
						}
					}
				}
				if !miningWait(ctx, poll) {
					continue
				}
				continue
			}
			// Conditions may have changed while the job was being built.
			if ctx.Err() != nil || !source.Ready() || next.Refresh() {
				miningWait(ctx, poll)
				continue
			}
			id++
			if id == 0 {
				return errors.New("mining job ID exhausted")
			}
			challenge := next.Challenge()
			if err := worker.NewJob(id, challenge); err != nil {
				return err
			}
			job = next
			meter.begin(challenge)
			speed.begin(time.Now())
			if failures != 0 {
				log.Info("[daemon] Mining job construction recovered", "cause", failedCause, "failures", failures)
				failedCause, failures = "", 0
				lastWarning = time.Time{}
			}
			waitCause = ""
			observe("")
			started = time.Now()
			log.Debug("[daemon] Mining job started", "job_id", id, "height", meter.height, "expected_hashes", meter.expected)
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
			meter.add(event.Hashes)
			if value, ok := speed.add(event.Hashes, time.Now()); ok {
				observeSpeed(value)
			}
			log.Debug("[daemon] Mining progress", "job_id", id, "hashes", event.Hashes, "hashes_per_second", float64(event.Hashes)/time.Since(started).Seconds(), "effort_percent", meter.effortPercent())
			continue
		}
		finished := job
		job = nil // SOLUTION has already stopped the search in the worker.
		log.Debug("[daemon] Mining solution received", "job_id", id, "height", meter.height, "duration", time.Since(started).Round(time.Millisecond))
		// Complete rejects an expired job. A newer mempool is not a reason to
		// discard a valid block.
		if ctx.Err() != nil || !source.Ready() {
			log.Debug("[daemon] Stale mining solution discarded", "job_id", id)
			continue
		}
		result := finished.Complete(*event.Nonce)
		switch result.Status {
		case node.MiningPendingActivation, node.MiningValid:
			log.Info("[daemon] Mining block accepted", "job_id", id, "height", meter.height, "block_id", result.BlockID, "status", string(result.Status), "effort_percent", meter.effortPercent())
			meter.effort = 0
			if result.RelayError != nil {
				log.Warn("[daemon] Mining block announcement failed", "block_id", result.BlockID, "cause", result.RelayCause)
			}
		case node.MiningInvalidSolution:
			log.Warn("[daemon] Invalid mining solution rejected", "job_id", id)
			return errors.New("invalid mining proof")
		case node.MiningStale:
			log.Debug("[daemon] Stale mining solution discarded", "job_id", id)
		default:
			log.Warn("[daemon] Mining candidate rejected locally", "job_id", id, "cause", result.Cause)
			miningWait(ctx, poll)
		}
	}
}
