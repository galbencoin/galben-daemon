// Session life cycle with a simulated worker process.

package mineripc

import (
	"bytes"
	"context"
	"crypto/sha3"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func fixture() *[2925]byte {
	var p [2925]byte
	p[0], p[8], p[80], p[88], p[2860] = 1, 7, 100, 110, 2
	for i := 2861; i < len(p); i++ {
		p[i] = 0xff
	}
	return &p
}

// The subprocess uses literal wire vectors instead of the codec under test.
func TestMinerWorker(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "--" {
		t.Skip("subprocess only")
	}
	if os.Getenv("GALBEN_PRIVATE_MARKER") != "" {
		os.Exit(10)
	}
	expect := func(data []byte) {
		got := make([]byte, len(data))
		if _, err := io.ReadFull(os.Stdin, got); err != nil || !bytes.Equal(got, data) {
			os.Exit(11)
		}
	}
	send := func(s string) {
		for _, b := range wire(s) {
			if _, err := os.Stdout.Write([]byte{b}); err != nil {
				os.Exit(12)
			}
		}
	}
	expect(wire("0000000a01010000000000000000"))
	mode := os.Args[len(os.Args)-1]
	switch mode {
	case "version":
		send("0000000b0202000000000000000001")
	case "oversize":
		send("ffffffff")
	case "truncated":
		send("0000000b01020000000000000000")
	case "partial length":
		send("0000")
	case "early solution":
		send("0000001a01050000000000000001000102030405060708090a0b0c0d0e0f")
	case "backend":
		send("0000000b0107000000000000000002")
	case "stall":
		time.Sleep(time.Minute)
	case "exit":
		os.Exit(13)
	default:
		os.Stderr.WriteString("worker ready\n")
		if mode == "gpu" {
			send("0000000b0102000000000000000002")
		} else {
			send("0000000b0102000000000000000001")
		}
		expect(append(wire("00000b7701030000000000000001"), fixture()[:]...))
		switch mode {
		case "crash":
			os.Exit(14)
		case "future":
			send("00000012010600000000000000020000000000000001")
		case "silent":
			time.Sleep(time.Minute)
		case "hang shutdown":
			expect(wire("0000000a01080000000000000000"))
			os.Stdout.Close()
			time.Sleep(time.Minute)
		case "normal", "gpu":
			expect(wire("0000000a01040000000000000001"))
			expect(append(wire("00000b7701030102030405060708"), fixture()[:]...))
			send("0000001a01050000000000000001000102030405060708090a0b0c0d0e0f")
			send("00000012010601020304050607080000000000000102")
			send("0000001a01050102030405060708000102030405060708090a0b0c0d0e0f")
			expect(wire("0000000a01080000000000000000"))
		default:
			os.Exit(15)
		}
	}
	os.Exit(0)
}

func mock(t *testing.T, mode string, log *os.File) (*Session, error) {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	limit := timeout
	if mode == "stall" {
		limit = 250 * time.Millisecond
	}
	s, err := start(t.Context(), path, []string{"-test.run=^TestMinerWorker$", "--", mode}, log, limit)
	if s != nil {
		t.Cleanup(s.Close)
	}
	return s, err
}

func TestWorkerSession(t *testing.T) {
	t.Setenv("GALBEN_PRIVATE_MARKER", "not-for-worker")
	log, err := os.Create(filepath.Join(t.TempDir(), "diagnostics"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	s, err := mock(t, "normal", log)
	if err != nil {
		t.Fatal(err)
	}
	p := fixture()
	const id = 0x0102030405060708
	if s.NewJob(0, *p) != ErrOrder || s.NewJob(1, *p) != nil || s.NewJob(2, *p) != ErrOrder ||
		s.Cancel(2) != ErrOrder || s.Cancel(1) != nil || s.NewJob(1, *p) != ErrOrder || s.NewJob(id, *p) != nil {
		t.Fatal("job sequencing failed")
	}
	stat, err := s.Next()
	if err != nil || stat.JobID != id || stat.Hashes != 258 || stat.Nonce != nil {
		t.Fatal(stat, err)
	}
	event, err := s.Next()
	if err != nil || event.JobID != id || event.Nonce == nil || !bytes.Equal(event.Nonce[:], wire("000102030405060708090a0b0c0d0e0f")) {
		t.Fatal(event, err)
	}
	hash := sha3.Sum512(append(p[:], event.Nonce[:]...))
	if hex.EncodeToString(hash[:]) != "7f7bd59c1207951e7acb03edbcef81f52d3d93e1f2edb582024eddcee8ee1f8c4f69bfe5f490988a863ac9bce804687154d04c1e5cc39bcbc1877409dab47db1" {
		t.Fatal("unexpected header digest")
	}
	if _, err := s.Next(); err != ErrOrder {
		t.Fatal(err)
	}
	if err := s.Shutdown(); err != nil || !s.cmd.ProcessState.Success() {
		t.Fatal(err)
	}
	data, err := os.ReadFile(log.Name())
	// The instrumented subprocess intentionally has an empty environment.
	data = bytes.TrimSuffix(data, []byte("warning: GOCOVERDIR not set, no coverage data emitted\n"))
	if err != nil || string(data) != "worker ready\n" {
		t.Fatal(err, string(data))
	}
}

func TestSimulatedGPUCapability(t *testing.T) {
	s, err := mock(t, "gpu", nil)
	if err != nil || s.Backend() != "gpu" {
		t.Fatal(err)
	}
	p := fixture()
	const id = 0x0102030405060708
	if s.NewJob(1, *p) != nil || s.Cancel(1) != nil || s.NewJob(id, *p) != nil {
		t.Fatal("job sequencing failed")
	}
	stat, err := s.Next()
	if err != nil || stat.JobID != id || stat.Hashes != 258 || stat.Nonce != nil {
		t.Fatal(stat, err)
	}
	event, err := s.Next()
	if err != nil || event.JobID != id || event.Nonce == nil {
		t.Fatal(event, err)
	}
	digest := sha3.Sum512(append(p[:], event.Nonce[:]...))
	if hex.EncodeToString(digest[:]) != "7f7bd59c1207951e7acb03edbcef81f52d3d93e1f2edb582024eddcee8ee1f8c4f69bfe5f490988a863ac9bce804687154d04c1e5cc39bcbc1877409dab47db1" {
		t.Fatal("unexpected simulated GPU digest")
	}
	if err := s.Shutdown(); err != nil {
		t.Fatal(err)
	}
}

func TestHandshakeFailures(t *testing.T) {
	for mode, want := range map[string]error{
		"version": ErrVersion, "oversize": ErrFrame, "truncated": io.ErrUnexpectedEOF,
		"partial length": io.ErrUnexpectedEOF, "exit": io.ErrUnexpectedEOF,
		"early solution": ErrOrder, "backend": WorkerError(2), "stall": context.DeadlineExceeded,
	} {
		t.Run(mode, func(t *testing.T) {
			if s, err := mock(t, mode, nil); s != nil || !errors.Is(err, want) {
				t.Fatal(err)
			}
		})
	}
}

func TestSessionFailures(t *testing.T) {
	for mode, want := range map[string]error{
		"crash": io.ErrUnexpectedEOF, "future": ErrOrder, "silent": context.DeadlineExceeded,
		"hang shutdown": context.DeadlineExceeded,
	} {
		t.Run(mode, func(t *testing.T) {
			s, err := mock(t, mode, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.NewJob(1, *fixture()); err != nil {
				t.Fatal(err)
			}
			if mode == "silent" || mode == "hang shutdown" {
				s.limit = 250 * time.Millisecond
			}
			if mode == "hang shutdown" {
				err = s.Shutdown()
			} else {
				_, err = s.Next()
			}
			if !errors.Is(err, want) || s.cmd.ProcessState == nil || !s.closed {
				t.Fatal(err)
			}
		})
	}
}
