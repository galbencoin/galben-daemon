// Package mineripc implements the local binary protocol for a mining worker.
package mineripc

import (
	"encoding/binary"
	"errors"
	"io"
)

const (
	version       = 1
	headerSize    = 10
	challengeSize = 2925
	nonceSize     = 16
	maxSize       = headerSize + challengeSize
)

type kind byte

const (
	hello kind = 1 + iota
	capabilities
	newJob
	cancelJob
	solution
	stats
	workerError
	shutdown
)

var (
	ErrFrame   = errors.New("invalid miner frame")
	ErrVersion = errors.New("unsupported miner protocol version")
	ErrOrder   = errors.New("unexpected miner message or job ID")
	ErrClosed  = errors.New("miner session closed")
)

type frame struct {
	kind kind
	id   uint64
	data []byte
}

func validHeader(k kind, id uint64, size int) bool {
	switch k {
	case hello, shutdown:
		return id == 0 && size == 0
	case capabilities:
		return id == 0 && size == 1
	case newJob:
		return id != 0 && size == challengeSize
	case cancelJob:
		return id != 0 && size == 0
	case solution:
		return id != 0 && size == nonceSize
	case stats:
		return id != 0 && size == 8
	case workerError:
		return id == 0 && size == 1
	}
	return false
}

func (f frame) validPayload() bool {
	switch f.kind {
	case capabilities:
		return f.data[0] == 1 || f.data[0] == 2
	case workerError:
		return f.data[0] >= 1 && f.data[0] <= 3
	}
	return true
}

func writeFrame(w io.Writer, f frame) error {
	if !validHeader(f.kind, f.id, len(f.data)) || !f.validPayload() {
		return ErrFrame
	}
	buf := make([]byte, 4+headerSize+len(f.data))
	binary.BigEndian.PutUint32(buf, uint32(len(buf)-4))
	buf[4], buf[5] = version, byte(f.kind)
	binary.BigEndian.PutUint64(buf[6:], f.id)
	copy(buf[14:], f.data)
	n, err := w.Write(buf)
	if err == nil && n != len(buf) {
		return io.ErrShortWrite
	}
	return err
}

func readFrame(r io.Reader) (frame, error) {
	var header [4 + headerSize]byte
	if _, err := io.ReadFull(r, header[:4]); err != nil {
		return frame{}, err
	}
	n := binary.BigEndian.Uint32(header[:4])
	if n < headerSize || n > maxSize {
		return frame{}, ErrFrame
	}
	if err := readRest(r, header[4:]); err != nil {
		return frame{}, err
	}
	if header[4] != version {
		return frame{}, ErrVersion
	}
	k, id, size := kind(header[5]), binary.BigEndian.Uint64(header[6:]), int(n)-headerSize
	if !validHeader(k, id, size) {
		return frame{}, ErrFrame
	}
	f := frame{k, id, make([]byte, size)}
	if err := readRest(r, f.data); err != nil {
		return frame{}, err
	}
	if !f.validPayload() {
		return frame{}, ErrFrame
	}
	return f, nil
}

func readRest(r io.Reader, dst []byte) error {
	_, err := io.ReadFull(r, dst)
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}
