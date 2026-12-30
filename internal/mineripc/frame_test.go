// Vectors of the miner protocol and rejection of invalid frames.

package mineripc

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"testing"
	"testing/iotest"
)

func wire(s string) []byte {
	p, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return p
}

func TestFrames(t *testing.T) {
	for _, f := range []frame{
		{hello, 0, nil}, {capabilities, 0, []byte{1}}, {capabilities, 0, []byte{2}}, {newJob, 1, fixture()[:]},
		{cancelJob, 1, nil}, {solution, 2, make([]byte, 16)}, {stats, 2, make([]byte, 8)},
		{workerError, 0, []byte{3}}, {shutdown, 0, nil},
	} {
		var buf bytes.Buffer
		if err := writeFrame(&buf, f); err != nil {
			t.Fatal(err)
		}
		raw := buf.Bytes()
		got, err := readFrame(iotest.OneByteReader(&buf))
		if err != nil || got.kind != f.kind || got.id != f.id || !bytes.Equal(got.data, f.data) {
			t.Fatal(f.kind, err)
		}
		for i := 1; i < len(raw); i++ {
			if _, err := readFrame(bytes.NewReader(raw[:i])); !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatal(f.kind, i, err)
			}
		}
	}
}

func TestInvalidFrames(t *testing.T) {
	for _, s := range []string{
		"00000009", "00000b78", "ffffffff", "0000000a01ff0000000000000000",
		"0000000a01010000000000000001", "0000000a01040000000000000000",
		"0000000b0102000000000000000000", "0000000b0102000000000000000003", "0000000b0107000000000000000004",
		"0000001b01050000000000000001",
	} {
		if _, err := readFrame(bytes.NewReader(wire(s))); !errors.Is(err, ErrFrame) {
			t.Fatal(s, err)
		}
	}
	for _, f := range []frame{{newJob, 0, fixture()[:]}, {stats, 1, nil}, {capabilities, 0, []byte{0}}, {shutdown, 0, []byte{1}}} {
		if err := writeFrame(io.Discard, f); !errors.Is(err, ErrFrame) {
			t.Fatal(err)
		}
	}
	if err := writeFrame(shortWriter{}, frame{kind: hello}); err != io.ErrShortWrite {
		t.Fatal(err)
	}
}

type shortWriter struct{}

func (shortWriter) Write([]byte) (int, error) { return 3, nil }
