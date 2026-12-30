// Protocol tests with the real Rust worker. Requires GALBEN_TEST_MINER_PATH.

package mineripc

import (
	"bytes"
	"context"
	"crypto/sha3"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"
)

func rustWorker(t *testing.T) string {
	t.Helper()
	path := os.Getenv("GALBEN_TEST_MINER_PATH")
	if path == "" {
		t.Skip("set GALBEN_TEST_MINER_PATH to the release Rust worker")
	}
	return path
}

func TestRustWorkerProtocol(t *testing.T) {
	path := rustWorker(t)
	for _, threads := range []uint64{1, 2} {
		exerciseRustWorker(t, path, "cpu", threads, "")
	}
}

func TestRustOpenCLWorkerProtocol(t *testing.T) {
	device, ok := os.LookupEnv("GALBEN_TEST_OPENCL_DEVICE")
	if !ok {
		t.Skip("requires physical OpenCL GPU; set GALBEN_TEST_OPENCL_DEVICE")
	}
	exerciseRustWorker(t, rustWorker(t), "gpu", 0, device)
}

func exerciseRustWorker(t *testing.T, path, backend string, threads uint64, device string) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	s, err := StartMiner(ctx, path, backend, threads, device, nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if s.Backend() != backend {
		s.Close()
		cancel()
		t.Fatal("wrong backend", s.Backend())
	}
	func() {
		defer cancel()
		defer s.Close()
		// A zero target can never qualify; measure actual hash attempts
		// and cancel work while the selected backend is busy.
		if err := s.NewJob(1, [challengeSize]byte{}); err != nil {
			t.Fatal(err)
		}
		first, err := s.Next()
		if err != nil || first.Nonce != nil || first.Hashes == 0 {
			t.Fatal(first, err)
		}
		at := time.Now()
		second, err := s.Next()
		elapsed := time.Since(at)
		if err != nil || second.Nonce != nil || second.Hashes <= first.Hashes {
			t.Fatal(second, err)
		}
		t.Logf("backend=%s threads=%d hashes/s=%.0f", backend, threads, float64(second.Hashes-first.Hashes)/elapsed.Seconds())
		at = time.Now()
		if err := s.Cancel(1); err != nil {
			t.Fatal(err)
		}
		f := fixture()
		f[2861] = 1 // Nontrivial target: approximately one in 128 nonces.
		if err := s.NewJob(0x0102030405060708, *f); err != nil {
			t.Fatal(err)
		}
		for {
			event, err := s.Next()
			if err != nil {
				t.Fatal(err)
			}
			if event.Nonce == nil {
				continue
			}
			digest := sha3.Sum512(append(f[:], event.Nonce[:]...))
			if event.JobID != 0x0102030405060708 || bytes.Compare(digest[:], f[2861:]) >= 0 {
				t.Fatal("Rust proof failed Go verification")
			}
			break
		}
		t.Logf("threads=%d cancel and next solution=%s", threads, time.Since(at))
		if err := s.NewJob(0x0102030405060709, [challengeSize]byte{}); err != nil {
			t.Fatal(err)
		}
		// A stale cancellation cannot stop the new search.
		if err := writeFrame(s.in, frame{kind: cancelJob, id: 1}); err != nil {
			t.Fatal(err)
		}
		if event, err := s.Next(); err != nil || event.JobID != 0x0102030405060709 || event.Hashes == 0 {
			t.Fatal(event, err)
		}
		at = time.Now()
		if err := s.Shutdown(); err != nil {
			t.Fatal(err)
		}
		t.Logf("threads=%d clean shutdown=%s", threads, time.Since(at))
	}()
}

func TestRustWorkerProtocolErrors(t *testing.T) {
	path := rustWorker(t)
	for _, tc := range []struct {
		name string
		args []string
		data []byte
		code byte
	}{
		{"backend", []string{"--backend", "unknown"}, nil, 2},
		{"missing_gpu", []string{"--backend", "gpu", "--device", "4294967295"}, nil, 2},
		{"missing_auto_device", []string{"--backend", "auto", "--device", "4294967295"}, nil, 2},
		{"cpu_device", []string{"--backend", "cpu", "--device", "0"}, nil, 1},
		{"threads", []string{"--threads", "257"}, nil, 1},
		{"length", nil, wire("ffffffff"), 1},
		{"direction", nil, wire("0000000b0102000000000000000001"), 1},
		{"second_hello", nil, wire("0000000a01010000000000000000"), 1},
		{"future_cancel", nil, wire("0000000a01040000000000000001"), 1},
		{"truncated", nil, wire("0000000a0104"), 1},
		{"eof", nil, nil, 0},
		{"eof_busy", []string{"--backend", "cpu", "--threads", "2"}, append(wire("00000b7701030000000000000001"), make([]byte, challengeSize)...), 0},
		{"overlap", []string{"--backend", "cpu", "--threads", "2"}, append(append(wire("00000b7701030000000000000001"), make([]byte, challengeSize)...), append(wire("00000b7701030000000000000002"), make([]byte, challengeSize)...)...), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, path, tc.args...)
			cmd.Env = []string{}
			cmd.Stdin = bytes.NewReader(append(wire("0000000a01010000000000000000"), tc.data...))
			raw, err := cmd.Output()
			r := bytes.NewReader(raw)
			if len(tc.args) == 0 || tc.name == "eof_busy" || tc.name == "overlap" {
				f, e := readFrame(r)
				if e != nil || f.kind != capabilities {
					t.Fatal(f, e)
				}
			}
			if tc.code == 0 {
				if err != nil || r.Len() != 0 {
					t.Fatal(err, raw)
				}
				return
			}
			var exit *exec.ExitError
			f, e := readFrame(r)
			if !errors.As(err, &exit) || e != nil || f.kind != workerError || f.data[0] != tc.code || r.Len() != 0 {
				t.Fatal(err, f, e, raw)
			}
		})
	}
}

func TestRustAutoSelection(t *testing.T) {
	path := rustWorker(t)
	s, err := StartMiner(t.Context(), path, "auto", 2, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if os.Getenv("GALBEN_TEST_NO_GPU") == "1" && s.Backend() != "cpu" {
		t.Fatal("auto did not fall back to CPU")
	}
	t.Log("auto selected", s.Backend())
	if err := s.Shutdown(); err != nil {
		t.Fatal(err)
	}
	for _, backend := range []string{"auto", "gpu"} {
		s, err := StartMiner(t.Context(), path, backend, 2, "4294967295", nil)
		if s != nil || !errors.Is(err, WorkerError(2)) {
			if s != nil {
				s.Close()
			}
			t.Fatal(backend, err)
		}
	}
}
