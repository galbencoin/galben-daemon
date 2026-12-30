// Package mineripc implements the local binary protocol for a mining worker.
package mineripc

import (
	"encoding/binary"
	"errors"
	"io"
)

// Sizes of the protocol in bytes. The header excludes the length field.
const (
	version       = 1
	headerSize    = 10
	challengeSize = 2925
	nonceSize     = 16
	maxSize       = headerSize + challengeSize
)

// kind is the message type.
type kind byte

// Message types. MINER-PROTOCOL.md describes their direction and content.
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

// Errors that end the session.
var (
	ErrFrame   = errors.New("invalid miner frame")
	ErrVersion = errors.New("unsupported miner protocol version")
	ErrOrder   = errors.New("unexpected miner message or job ID")
	ErrClosed  = errors.New("miner session closed")
)

// frame is one message in either direction.
type frame struct {
	kind kind
	id   uint64
	data []byte
}

// validHeader checks the job ID and the payload size required by each type.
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

// validPayload checks the values that a payload can contain.
func (f frame) validPayload() bool {
	switch f.kind {
	case capabilities:
		return f.data[0] == 1 || f.data[0] == 2
	case workerError:
		return f.data[0] >= 1 && f.data[0] <= 3
	}
	return true
}

// writeFrame sends a complete frame in a single write.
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

// readFrame reads one frame. It returns io.EOF only if the stream ends
// between frames.
func readFrame(r io.Reader) (frame, error) {
	var header [4 + headerSize]byte
	if _, err := io.ReadFull(r, header[:4]); err != nil {
		return frame{}, err
	}
	// Check the length before allocating memory.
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

// readRest reads the rest of a frame, where an end of file is always an
// error.
func readRest(r io.Reader, dst []byte) error {
	_, err := io.ReadFull(r, dst)
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}
