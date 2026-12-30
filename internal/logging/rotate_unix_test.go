//go:build unix

// Unsafe log files and full disks on Unix.

package logging

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnsafeLogFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "existing")
	if err := os.WriteFile(path, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	reject := func(name string) {
		t.Helper()
		if r, err := openRotating(name, 10, 2); err == nil {
			r.close()
			t.Fatal("accepted unsafe log file", name)
		}
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	reject(path)
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, path+".link"); err != nil {
		t.Fatal(err)
	}
	reject(path + ".link")
	if err := os.Link(path, path+".hard"); err != nil {
		t.Fatal(err)
	}
	reject(path + ".hard")
	if data, err := os.ReadFile(path); err != nil || string(data) != "unchanged" {
		t.Fatal(string(data), err)
	}
}

func TestDiskFull(t *testing.T) {
	// Inject ENOSPC after opening. The CLI rejects device paths.
	f, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if os.IsNotExist(err) {
		t.Skip("/dev/full unavailable")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var output bytes.Buffer
	w := &fileOutput{stderr: &output, diagnostic: New(&output, "error", "json").With("component", "daemon"), log: &rotatingFile{file: f, limit: 1024}}
	logger := New(w, "warn", "json")
	logger.Warn("first")
	logger.Warn("second")
	got := output.String()
	if strings.Count(got, "no space left on device") != 1 || !strings.Contains(got, "first") || !strings.Contains(got, "second") || w.log != nil {
		t.Fatal(got)
	}
}
