// Mining coordinator with simulated jobs and workers.

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"galben.org/daemon/internal/mineripc"
	"galben.org/node"
)

const payoutAddress = "glb1AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8gISIjJCUmJygpKissLS4vBxFQFQ"

func TestMiningFlags(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "not-created")
	valid := []string{"--mining", "--miner-path", "./worker", "--mining-address", payoutAddress, "--mining-refresh-seconds", "3", "--miner-backend=cpu", "--miner-threads=2"}
	var out, stderr bytes.Buffer
	args := append([]string{"--print-config", "--data-dir", dir}, valid...)
	if code := Run(context.Background(), args, &out, &stderr); code != ExitSuccess {
		t.Fatal(code, stderr.String())
	}
	var cfg effectiveConfig
	if err := json.Unmarshal(out.Bytes(), &cfg); err != nil || !cfg.Services.Mining || cfg.MinerPath != "./worker" ||
		cfg.MinerBackend != "cpu" || cfg.MinerThreads != 2 || cfg.MiningAddress != payoutAddress || cfg.Config.MiningRefreshSeconds != 3 || cfg.MiningAllowOffline {
		t.Fatal(cfg, err)
	}
	out.Reset()
	stderr.Reset()
	gpu := append(append([]string{}, args...), "--miner-backend=gpu", "--miner-device=0")
	if code := Run(context.Background(), gpu, &out, &stderr); code != ExitSuccess {
		t.Fatal(code, stderr.String())
	}
	if err := json.Unmarshal(out.Bytes(), &cfg); err != nil || cfg.MinerBackend != "gpu" || cfg.MinerDevice != "0" {
		t.Fatal(cfg, err)
	}
	for _, options := range [][]string{
		{"--miner-path=private-marker"},
		{"--miner-backend=cpu"},
		{"--miner-threads=0"},
		append(append([]string{}, valid...), "--miner-backend=unknown"),
		append(append([]string{}, valid...), "--miner-device=0"),
		append(append([]string{}, valid...), "--miner-backend=gpu", "--miner-device=-1"),
		append(append([]string{}, valid...), "--miner-backend=gpu", "--miner-device=4294967296"),
		append(append([]string{}, valid...), "--miner-backend=gpu", "--miner-device="),
		{"--miner-device=0"},
		append(append([]string{}, valid...), "--miner-threads=257"),
		{"--mining", "--mining-address=private-marker", "--miner-path=worker"},
		{"--mining", "--mining-address=" + payoutAddress},
		{"--mining", "--miner-path=worker"},
		append(append([]string{}, valid...), "--node=false"),
		append(append([]string{}, valid...), "--mining-allow-offline"),
		append(append([]string{}, valid...), "--mining-refresh-seconds=0"),
	} {
		out.Reset()
		stderr.Reset()
		if code := Run(context.Background(), append([]string{"--data-dir", dir, "--print-config"}, options...), &out, &stderr); code != ExitUsage ||
			out.Len() != 0 || strings.Contains(stderr.String(), "private-marker") {
			t.Fatal(code, options, out.String(), stderr.String())
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("informational validation created data", err)
	}
}

type coordinatorFixture struct {
	ready, stale    bool
	jobs, completed int
}

func (s *coordinatorFixture) Ready() bool { return s.ready }
func (s *coordinatorFixture) Build() (miningJob, error) {
	s.jobs++
	s.stale = false
	return &coordinatorJob{s}, nil
}

type coordinatorJob struct{ source *coordinatorFixture }

func (j *coordinatorJob) Challenge() [2925]byte { return [2925]byte{} }
func (j *coordinatorJob) Refresh() bool         { return j.source.stale }
func (j *coordinatorJob) Complete([16]byte) node.MiningResult {
	j.source.completed++
	return node.MiningResult{Status: node.MiningPendingActivation}
}

type scriptedMiner struct {
	id               uint64
	cancelled        []uint64
	shutdown, closed bool
	next             func(*scriptedMiner) (mineripc.Event, error)
	onCancel         func()
}

func (w *scriptedMiner) NewJob(id uint64, _ [2925]byte) error {
	w.id = id
	return nil
}
func (w *scriptedMiner) Cancel(id uint64) error {
	w.cancelled = append(w.cancelled, id)
	if w.onCancel != nil {
		w.onCancel()
	}
	return nil
}
func (w *scriptedMiner) Next() (mineripc.Event, error) { return w.next(w) }
func (w *scriptedMiner) Shutdown() error               { w.shutdown = true; return nil }
func (w *scriptedMiner) Close()                        { w.closed = true }

func TestMiningCoordinatorCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &coordinatorFixture{ready: true}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	w := &scriptedMiner{}
	var duplicate bool
	w.onCancel = func() { s.ready = true }
	w.next = func(w *scriptedMiner) (mineripc.Event, error) {
		switch w.id {
		case 1:
			s.stale = true
		case 2:
			s.ready = false
		case 3:
			if !duplicate {
				duplicate = true
				return mineripc.Event{JobID: 1, Nonce: &[16]byte{}}, nil
			}
			return mineripc.Event{JobID: 3, Nonce: &[16]byte{}}, nil
		case 4:
			cancel()
		default:
			return mineripc.Event{}, errors.New("unexpected job")
		}
		return mineripc.Event{JobID: w.id}, nil
	}
	if err := coordinateMining(ctx, s, func(context.Context) (miningWorker, error) { return w, nil }, log, time.Millisecond, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if s.completed != 1 || s.jobs != 4 || len(w.cancelled) != 3 || w.cancelled[0] != 1 || w.cancelled[1] != 2 ||
		w.cancelled[2] != 4 || !w.shutdown || !w.closed {
		t.Fatal(s, w.cancelled, w.shutdown, w.closed)
	}
}

func TestMiningSolutionAfterMempoolChange(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &coordinatorFixture{ready: true}
	w := &scriptedMiner{next: func(w *scriptedMiner) (mineripc.Event, error) {
		if w.id == 1 {
			// The pool changes just before the worker reports its solution.
			s.stale = true
			return mineripc.Event{JobID: 1, Nonce: &[16]byte{}}, nil
		}
		cancel()
		return mineripc.Event{JobID: w.id}, nil
	}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := coordinateMining(ctx, s, func(context.Context) (miningWorker, error) { return w, nil }, log, time.Millisecond, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if s.completed != 1 || s.jobs != 2 {
		t.Fatal("valid solution discarded", s.completed, s.jobs)
	}
}

func TestMiningRestartLimit(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := &coordinatorFixture{ready: true}
	var workers []*scriptedMiner
	err := coordinateMining(t.Context(), s, func(context.Context) (miningWorker, error) {
		w := &scriptedMiner{next: func(*scriptedMiner) (mineripc.Event, error) { return mineripc.Event{}, io.ErrUnexpectedEOF }}
		workers = append(workers, w)
		return w, nil
	}, log, time.Millisecond, time.Millisecond)
	if err == nil || len(workers) != miningAttempts || s.completed != 0 {
		t.Fatal(err, len(workers), s.completed)
	}
	for _, w := range workers {
		if !w.closed || w.id != 1 {
			t.Fatal("worker not reaped or job IDs not reset")
		}
	}
}

func TestMiningDeviceUnavailable(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	count := 0
	err := coordinateMining(t.Context(), &coordinatorFixture{ready: true}, func(context.Context) (miningWorker, error) {
		count++
		return nil, mineripc.WorkerError(2)
	}, log, time.Millisecond, time.Millisecond)
	if !errors.Is(err, mineripc.WorkerError(2)) || count != 1 || !strings.Contains(logs.String(), "backend or device unavailable") {
		t.Fatal(err, count, logs.String())
	}
}

func TestMinerSelection(t *testing.T) {
	timeout, exit := context.DeadlineExceeded, io.ErrUnexpectedEOF
	startup, search := "Automatic miner startup failed", "GPU mining failed repeatedly"
	for _, tc := range []struct {
		name, backend, device string
		// Startup error of each launch that does not request CPU. A nil error
		// selects the GPU and then fails during the search.
		gpu      []error
		cpu      error
		launches []string
		warning  string
		stopped  bool
	}{
		{"startup timeout", "auto", "", []error{timeout}, nil, []string{"auto", "cpu"}, startup, true},
		{"startup exit", "auto", "", []error{exit}, nil, []string{"auto", "cpu"}, startup, true},
		{"search failures", "auto", "", []error{nil, nil}, nil, []string{"auto", "auto", "cpu"}, search, true},
		{"search then startup", "auto", "", []error{nil, timeout}, nil, []string{"auto", "auto", "cpu"}, startup, true},
		{"CPU also fails", "auto", "", []error{timeout}, exit, []string{"auto", "cpu", "cpu"}, startup, false},
		{"not backend related", "auto", "", []error{os.ErrNotExist, os.ErrNotExist, os.ErrNotExist}, nil, []string{"auto", "auto", "auto"}, "", false},
		{"explicit device", "auto", "0", []error{timeout, exit, nil}, nil, []string{"auto", "auto", "auto"}, "", false},
		{"explicit GPU", "gpu", "", []error{nil, nil, nil}, nil, []string{"gpu", "gpu", "gpu"}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var logs bytes.Buffer
			log := slog.New(slog.NewTextHandler(&logs, nil))
			var launches []string
			start := func(_ context.Context, backend string) (miningWorker, string, error) {
				launches = append(launches, backend)
				if backend == "cpu" {
					if tc.cpu != nil {
						return nil, "", tc.cpu
					}
					// A healthy CPU worker runs until the daemon stops.
					return &scriptedMiner{next: func(w *scriptedMiner) (mineripc.Event, error) {
						cancel()
						return mineripc.Event{JobID: w.id}, nil
					}}, "cpu", nil
				}
				if err := tc.gpu[len(launches)-1]; err != nil {
					return nil, "", err
				}
				return &scriptedMiner{next: func(*scriptedMiner) (mineripc.Event, error) { return mineripc.Event{}, timeout }}, "gpu", nil
			}
			err := coordinateMining(ctx, &coordinatorFixture{ready: true}, selectMiner(start, tc.backend, tc.device, log), log, time.Millisecond, time.Millisecond)
			if (err == nil) != tc.stopped || !slices.Equal(launches, tc.launches) {
				t.Fatal(err, launches, logs.String())
			}
			warnings := strings.Count(logs.String(), "using CPU until restart")
			if tc.warning == "" && warnings != 0 || tc.warning != "" && (warnings != 1 || !strings.Contains(logs.String(), tc.warning)) {
				t.Fatal(logs.String())
			}
		})
	}
}

type failingMiningSource struct {
	attempts int
	cancel   context.CancelFunc
}

func (s *failingMiningSource) Ready() bool { return true }
func (s *failingMiningSource) Build() (miningJob, error) {
	s.attempts++
	if s.attempts == 3 {
		s.cancel()
	}
	return nil, errors.New("private candidate diagnostic")
}

func TestMiningBuildFailureWarning(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	source := &failingMiningSource{cancel: cancel}
	worker := &scriptedMiner{}
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	if err := mineSession(ctx, source, worker, log, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if source.attempts != 3 || !worker.shutdown || worker.id != 0 {
		t.Fatal("unexpected mining retry or worker activity")
	}
	var warnings int
	dec := json.NewDecoder(&logs)
	for {
		var event map[string]any
		if err := dec.Decode(&event); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if event["level"] == "WARN" && event["msg"] == "[daemon] Mining job construction failed" {
			warnings++
			if event["component"] != "mining" || event["cause"] != "candidate_build_failed" {
				t.Fatal("unstable construction warning", event)
			}
		}
	}
	if warnings != 1 {
		t.Fatalf("expected one construction warning, got %d", warnings)
	}
}

func TestMiningMeter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		m := miningMeter{log: slog.New(slog.NewJSONHandler(&logs, nil)), since: time.Now()}
		// One of every 256 digests is below this target.
		var challenge [2925]byte
		challenge[8], challenge[2861] = 7, 1
		m.begin(challenge)
		m.add(64)
		m.add(128)
		if m.height != 7 || m.expected != 256 || m.effortPercent() != 50 {
			t.Fatal(m)
		}
		time.Sleep(miningStatusInterval - 1)
		m.report("")
		if logs.Len() != 0 {
			t.Fatal(logs.String())
		}
		// The effort continues in the next job, but the summary starts again.
		m.begin(challenge)
		m.add(472)
		time.Sleep(1)
		m.report("")
		time.Sleep(miningStatusInterval)
		m.report("waiting_for_sync")
		type summary struct {
			Msg, State, Cause    string
			Height, Jobs, Hashes uint64
			Speed                float64 `json:"hashes_per_second"`
			Expected             uint64  `json:"expected_hashes"`
			Effort               float64 `json:"effort_percent"`
		}
		d := json.NewDecoder(&logs)
		for _, want := range []summary{
			{"[daemon] Mining status", "searching", "", 7, 2, 600, 10, 256, 234.38},
			{"[daemon] Mining status", "waiting", "waiting_for_sync", 7, 0, 0, 0, 256, 234.38},
		} {
			var got summary
			if err := d.Decode(&got); err != nil || got != want {
				t.Fatal(got, want, err)
			}
		}
	})
	// No digest is below a zero target.
	if expectedHashes(make([]byte, 64)) != math.MaxUint64 || expectedHashes(bytes.Repeat([]byte{255}, 64)) != 1 {
		t.Fatal("expected attempts")
	}
}

func TestMiningSpeed(t *testing.T) {
	var m miningSpeed
	now := time.Now()
	m.begin(now)
	if _, ok := m.add(500, now.Add(500*time.Millisecond)); ok {
		t.Fatal("speed published too early")
	}
	if v, ok := m.add(1000, now.Add(time.Second)); !ok || v != 1000 {
		t.Fatal(v, ok)
	}
	// The wait before the next job does not count.
	now = now.Add(time.Minute)
	m.begin(now)
	if v, ok := m.add(1000, now.Add(time.Second)); !ok || v != 1000 {
		t.Fatal(v, ok)
	}
	// A new speed replaces the old one in a few windows.
	for i := 1; i <= 60; i++ {
		now = now.Add(time.Second)
		v, _ := m.add(1000+uint64(i)*3000, now.Add(time.Second))
		if i == 60 && (v < 2900 || v > 3000) {
			t.Fatal(v)
		}
	}
}

func TestMiningStatus(t *testing.T) {
	s := newLocalService(arguments{}, slog.New(slog.DiscardHandler))
	s.observeSpeed(5)
	if r := s.miningStatus(); r.Enabled || r.HashesPerSecond != nil {
		t.Fatal(r)
	}
	s.arguments.modes.Mining = true
	s.observeMining(stakeWalletLocked)
	if r := s.miningStatus(); !r.Enabled || r.Waiting != stakeWalletLocked || *r.HashesPerSecond != 5 || r.Error != "" {
		t.Fatal(r)
	}
	s.failMining("miner_failed")
	if r := s.miningStatus(); r.Error != "miner_failed" || r.Waiting != "" || r.HashesPerSecond != nil {
		t.Fatal(r)
	}
}

func TestMinerCause(t *testing.T) {
	for want, err := range map[string]error{
		"backend_unavailable":  mineripc.WorkerError(2),
		"timeout":              context.DeadlineExceeded,
		"unexpected_exit":      io.ErrUnexpectedEOF,
		"executable_not_found": &os.PathError{Op: "fork/exec", Path: "private-path", Err: os.ErrNotExist},
		"protocol_error":       mineripc.ErrOrder,
		"other":                errors.New("private"),
	} {
		if got := minerCause(err); got != want {
			t.Fatal(got, want)
		}
	}
}
