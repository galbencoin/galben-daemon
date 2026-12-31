package daemon

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"math"
	"math/big"
	"os"
	"time"

	"galben.org/daemon/internal/mineripc"
	"galben.org/daemon/internal/oserr"
)

// miningStatusInterval separates two summaries at the info level.
const miningStatusInterval = time.Minute

// miningMeter measures the search of one worker session.
type miningMeter struct {
	log      *slog.Logger
	height   uint64
	expected uint64  // average attempts to solve the current job
	job      uint64  // attempts already counted for the current job
	effort   float64 // attempts since the last block, divided by the average
	// The fields below start again after each summary.
	jobs, hashes uint64
	since        time.Time
}

// begin prepares the counters for a new job. MINER-PROTOCOL.md describes the
// fields of the challenge.
func (m *miningMeter) begin(challenge [2925]byte) {
	m.height, m.expected, m.job = binary.BigEndian.Uint64(challenge[1:]), expectedHashes(challenge[2861:]), 0
	m.jobs++
}

// add counts the cumulative attempts of the current job.
func (m *miningMeter) add(hashes uint64) {
	if hashes <= m.job {
		return
	}
	n := hashes - m.job
	m.job = hashes
	m.hashes += n
	m.effort += float64(n) / float64(m.expected)
}

// effortPercent compares the attempts since the last block with the average
// number that one block needs. The search has no memory, so the value can
// exceed 100.
func (m *miningMeter) effortPercent() float64 {
	return math.Round(m.effort*10000) / 100
}

// report writes a summary if the interval has passed. The cause explains why
// there is no job, and it is empty while the worker searches.
func (m *miningMeter) report(cause string) {
	elapsed := time.Since(m.since)
	if elapsed < miningStatusInterval {
		return
	}
	state := "searching"
	if cause != "" {
		state = "waiting"
	}
	m.log.Info("[daemon] Mining status", "state", state, "cause", cause, "height", m.height, "jobs", m.jobs, "hashes", m.hashes,
		"hashes_per_second", math.Round(float64(m.hashes)/elapsed.Seconds()), "expected_hashes", m.expected, "effort_percent", m.effortPercent())
	m.jobs, m.hashes, m.since = 0, 0, time.Now()
}

// expectedHashes returns the average number of attempts to find a digest below
// the target. Digest and target have the same size.
func expectedHashes(target []byte) uint64 {
	t := new(big.Int).SetBytes(target)
	if t.Sign() == 0 {
		return math.MaxUint64
	}
	n := new(big.Int).Lsh(big.NewInt(1), uint(8*len(target)))
	if n.Quo(n, t); !n.IsUint64() {
		return math.MaxUint64
	}
	return n.Uint64()
}

// minerCause returns a stable category for a worker failure. The error itself
// can contain the path of the executable.
func minerCause(err error) string {
	var code mineripc.WorkerError
	switch {
	case errors.As(err, &code) && code == 1:
		return "protocol_rejected"
	case errors.As(err, &code) && code == 2:
		return "backend_unavailable"
	case errors.As(err, &code):
		return "internal_failure"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, io.ErrUnexpectedEOF), oserr.BrokenPipe(err):
		return "unexpected_exit"
	case errors.Is(err, os.ErrNotExist):
		return "executable_not_found"
	case errors.Is(err, os.ErrPermission):
		return "permission_denied"
	case errors.Is(err, mineripc.ErrFrame), errors.Is(err, mineripc.ErrVersion), errors.Is(err, mineripc.ErrOrder):
		return "protocol_error"
	default:
		return "other"
	}
}
