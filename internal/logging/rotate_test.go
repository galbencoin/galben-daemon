// Component filter, log rotation and its failures.

package logging

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestComponentSelection(t *testing.T) {
	for _, format := range []string{"json", "text"} {
		var output bytes.Buffer
		o := Options{LogComponents: "p2p,discovery,sync", LogFile: filepath.Join(t.TempDir(), "node.log"), LogMaxSizeMiB: 1, LogMaxFiles: 2}
		logger, closeLogs, err := Open(&output, "trace", format, o)
		if err != nil {
			t.Fatal(err)
		}
		logger.With("component", "p2p").Info("accepted")
		logger.With("component", "discovery").WithGroup("details").Debug("retry")
		logger.Log(t.Context(), levelTrace, "announcement", "component", "sync")
		logger.With("component", "p2p-dependency").Warn("excluded")
		logger.With("component", "daemon").Info("excluded")
		logger.With("component", "daemon").Error("operational failure")
		closeLogs()
		logger.With("component", "sync").Info("excluded")
		data, err := os.ReadFile(o.LogFile)
		if err != nil || !bytes.Equal(data, output.Bytes()) || strings.Contains(output.String(), "excluded") {
			t.Fatal(err, output.String())
		}
		for _, want := range []string{"accepted", "retry", "TRACE", "announcement", "operational failure"} {
			if !strings.Contains(output.String(), want) {
				t.Fatal(want, output.String())
			}
		}
		output.Reset()
		New(&output, "debug", format).Log(t.Context(), levelTrace, "hidden")
		if output.Len() != 0 {
			t.Fatal(output.String())
		}
	}
}

func TestComponentNames(t *testing.T) {
	names := "daemon,node,p2p,discovery,sync,storage,ledger,validation,mempool,gossip,p2p-dependency,mining,wallet,rpc"
	if err := (Options{LogComponents: names, LogMaxSizeMiB: 1, LogMaxFiles: 1}).Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestLogRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "node.log")
	open := func(count int) *rotatingFile {
		t.Helper()
		r, err := openRotating(path, 4, count)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	check := func(name, want string) {
		t.Helper()
		data, err := os.ReadFile(name)
		if err != nil || string(data) != want {
			t.Fatal(name, string(data), err)
		}
		info, err := os.Stat(name)
		if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
			t.Fatal(info, err)
		}
	}
	r := open(3)
	for _, record := range []string{"a\n", "b\n", "c\n", "d\n", "e\n", "f\n", "g\n"} {
		if err := r.write([]byte(record)); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.close(); err != nil {
		t.Fatal(err)
	}
	check(path, "g\n")
	check(path+".galbend.1", "e\nf\n")
	check(path+".galbend.2", "c\nd\n")
	if files, err := os.ReadDir(dir); err != nil || len(files) != 3 {
		t.Fatal(files, err)
	}
	r = open(1)
	if err := r.write([]byte("h\n")); err != nil {
		t.Fatal(err)
	}
	check(path, "g\nh\n")
	if err := r.write([]byte("i\n")); err != nil {
		t.Fatal(err)
	}
	if err := r.close(); err != nil {
		t.Fatal(err)
	}
	check(path, "i\n")
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
}

func TestConcurrentRotation(t *testing.T) {
	dir := t.TempDir()
	o := Options{LogFile: filepath.Join(dir, "test.log"), LogMaxSizeMiB: 1, LogMaxFiles: 3}
	var output bytes.Buffer
	logger, closeLogs, err := Open(&output, "info", "json", o)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			child := logger.With("component", "p2p", "worker", i)
			for range 5 {
				child.Info(strings.Repeat("x", 256<<10))
			}
		})
	}
	wg.Wait()
	logger.Info(strings.Repeat("y", 1<<20))
	logger.Info("still active")
	closeLogs()
	if !strings.Contains(output.String(), "record exceeds") || !strings.Contains(output.String(), "still active") {
		t.Fatal("oversized record not reported")
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 3 {
		t.Fatal(files, err)
	}
	for _, file := range files {
		data, err := os.ReadFile(filepath.Join(dir, file.Name()))
		if err != nil || len(data) > 1<<20 || !bytes.HasSuffix(data, []byte("\n")) {
			t.Fatal(err, len(data))
		}
		for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
			if !json.Valid(line) {
				t.Fatal("split JSON record")
			}
		}
		if file.Name() == "test.log" && !bytes.Contains(data, []byte("still active")) {
			t.Fatal("file disabled after oversized record")
		}
	}
}

func TestRotationFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.log")
	r, err := openRotating(path, 3, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path+".galbend.1", 0700); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	w := fileOutput{log: r, stderr: &output, diagnostic: New(&output, "error", "text")}
	for _, s := range []string{"one", "two", "end"} {
		w.Write([]byte(s))
	}
	if w.log != nil || !strings.Contains(output.String(), "Log file write failed") || !strings.HasSuffix(output.String(), "end") {
		t.Fatal(output.String())
	}
}

func TestRotationPreservesReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.log")
	r, err := openRotating(path, 3, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	if err := r.write([]byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.write([]byte("two")); err != errUnsafeFile {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "replacement" {
		t.Fatal(err, string(data))
	}
}
