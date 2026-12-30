package mineripc

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"time"
)

// timeout limits the handshake, each request and the shutdown.
const timeout = 5 * time.Second

// WorkerError is an error code sent by the worker.
type WorkerError byte

// Error returns the fixed description of the code.
func (e WorkerError) Error() string {
	switch e {
	case 1:
		return "miner rejected protocol"
	case 2:
		return "miner backend or device unavailable"
	default:
		return "miner internal failure"
	}
}

// Session has a single owner. Call Close even if the parent context expires.
type Session struct {
	cmd          *exec.Cmd
	in           io.WriteCloser
	out          io.ReadCloser
	ctx          context.Context
	limit        time.Duration
	last, active uint64
	closed       bool
	backend      byte
}

// StartMiner sends only public preferences and checks the selected capability.
func StartMiner(ctx context.Context, path, backend string, threads uint64, device string, diagnostics *os.File) (*Session, error) {
	args := []string{"--backend", backend, "--threads", strconv.FormatUint(threads, 10)}
	if device != "" {
		args = append(args, "--device", device)
	}
	s, err := start(ctx, path, args, diagnostics, timeout)
	if err != nil {
		return nil, err
	}
	if backend == "cpu" && s.backend != 1 || (backend == "gpu" || device != "") && s.backend != 2 {
		s.Close()
		return nil, WorkerError(2)
	}
	return s, nil
}

// Backend returns the name of the backend that the worker selected.
func (s *Session) Backend() string {
	if s.backend == 2 {
		return "gpu"
	}
	return "cpu"
}

// start launches the process and completes the handshake.
func start(ctx context.Context, path string, args []string, diagnostics *os.File, limit time.Duration) (*Session, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	// The worker does not inherit any environment variable.
	cmd.Env = []string{}
	isolateWorker(cmd)
	if diagnostics != nil {
		cmd.Stderr = diagnostics
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		in.Close()
		out.Close()
		return nil, err
	}
	s := &Session{cmd: cmd, in: in, out: out, ctx: ctx, limit: limit}
	err = s.bounded(func() error {
		if err := writeFrame(in, frame{kind: hello}); err != nil {
			return err
		}
		f, err := s.receive()
		if err != nil {
			return err
		}
		if f.kind != capabilities {
			return ErrOrder
		}
		s.backend = f.data[0]
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s, nil
}

// A timeout may leave a partial frame. Never reuse that stream.
func (s *Session) bounded(op func() error) error {
	if s.closed {
		return ErrClosed
	}
	ctx, cancel := context.WithTimeout(s.ctx, s.limit)
	defer cancel()
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		s.in.Close()
		s.out.Close()
		s.cmd.Process.Kill()
		close(done)
	})
	err := op()
	if !stop() {
		<-done
		err = ctx.Err()
	}
	if err != nil {
		s.Close()
	}
	return err
}

// receive reads one frame and converts a worker error into a Go error.
func (s *Session) receive() (frame, error) {
	f, err := readFrame(s.out)
	if errors.Is(err, io.EOF) {
		return frame{}, io.ErrUnexpectedEOF
	}
	if err == nil && f.kind == workerError {
		return frame{}, WorkerError(f.data[0])
	}
	return f, err
}

// NewJob sends a challenge. Identifiers must increase, and the previous job
// must have ended.
func (s *Session) NewJob(id uint64, challenge [challengeSize]byte) error {
	if id <= s.last || s.active != 0 {
		return ErrOrder
	}
	err := s.bounded(func() error {
		return writeFrame(s.in, frame{newJob, id, challenge[:]})
	})
	if err == nil {
		s.last, s.active = id, id
	}
	return err
}

// Cancel stops the active job. The worker does not confirm it.
func (s *Session) Cancel(id uint64) error {
	if id == 0 || id != s.active {
		return ErrOrder
	}
	err := s.bounded(func() error {
		return writeFrame(s.in, frame{kind: cancelJob, id: id})
	})
	if err == nil {
		s.active = 0
	}
	return err
}

// Event carries either a cumulative counter or an unverified nonce.
type Event struct {
	JobID  uint64
	Hashes uint64
	Nonce  *[nonceSize]byte
}

// Next waits for the next event of the active job.
func (s *Session) Next() (Event, error) {
	if s.active == 0 {
		return Event{}, ErrOrder
	}
	var event Event
	err := s.bounded(func() error {
		for {
			f, err := s.receive()
			if err != nil {
				return err
			}
			if (f.kind != stats && f.kind != solution) || f.id > s.active {
				return ErrOrder
			}
			// This event belongs to a job that was cancelled earlier.
			if f.id < s.active {
				continue
			}
			event.JobID = f.id
			if f.kind == stats {
				event.Hashes = binary.BigEndian.Uint64(f.data)
			} else {
				event.Nonce = (*[nonceSize]byte)(f.data)
				s.active = 0
			}
			return nil
		}
	})
	if err != nil {
		return Event{}, err
	}
	return event, nil
}

// Shutdown permits in-flight events before the worker closes stdout.
func (s *Session) Shutdown() error {
	return s.bounded(func() error {
		if err := writeFrame(s.in, frame{kind: shutdown}); err != nil {
			return err
		}
		s.in.Close()
		for {
			f, err := readFrame(s.out)
			if err == io.EOF {
				s.closed = true
				return s.cmd.Wait()
			}
			if err != nil {
				return err
			}
			if f.kind == workerError {
				return WorkerError(f.data[0])
			}
			if (f.kind != stats && f.kind != solution) || f.id > s.last {
				return ErrOrder
			}
		}
	})
}

// Close aborts the session and reaps the direct child.
func (s *Session) Close() {
	if !s.closed {
		s.closed = true
		s.in.Close()
		s.out.Close()
		s.cmd.Process.Kill()
		s.cmd.Wait()
	}
}
