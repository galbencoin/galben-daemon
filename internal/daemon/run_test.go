// Exit codes for cancellation, write failures and conflicting log paths.

package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCancelledStartup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dir := filepath.Join(t.TempDir(), "not-created")
	var out, stderr bytes.Buffer
	if code := Run(ctx, []string{"--data-dir", dir}, &out, &stderr); code != ExitSuccess || out.Len() != 0 || stderr.Len() != 0 {
		t.Fatal(code, out.String(), stderr.String())
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("cancelled startup created data", err)
	}
}

func TestCancellationWithCleanupError(t *testing.T) {
	cancelled := context.Canceled
	if !onlyCancellation(fmt.Errorf("startup: %w", errors.Join(cancelled, nil)), cancelled) {
		t.Fatal("clean cancellation rejected")
	}
	if onlyCancellation(errors.Join(cancelled, errors.New("close failed")), cancelled) {
		t.Fatal("cleanup error ignored")
	}
}

type failedOutput struct{}

func (failedOutput) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestHelpWriteFailure(t *testing.T) {
	var stderr bytes.Buffer
	if code := Run(t.Context(), []string{"--help"}, failedOutput{}, &stderr); code != ExitOperational || !strings.Contains(stderr.String(), "Write help failed") {
		t.Fatal(code, stderr.String())
	}
}

func TestRPCShutdownCause(t *testing.T) {
	done := make(chan struct{})
	close(done)
	ctx, cancel := context.WithCancelCause(t.Context())
	watchRPC(ctx, done, cancel)
	if !errors.Is(context.Cause(ctx), errRPCStopped) {
		t.Fatal(context.Cause(ctx))
	}
	ctx, cancel = context.WithCancelCause(t.Context())
	cancel(nil)
	watchRPC(ctx, done, cancel)
	if !errors.Is(context.Cause(ctx), context.Canceled) {
		t.Fatal(context.Cause(ctx))
	}
}

func TestNodeLogConflict(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "testnet")
	if err := os.MkdirAll(filepath.Join(root, "database"), 0700); err != nil {
		t.Fatal(err)
	}
	if nodeLogConflict(dir, filepath.Join(dir, "daemon.log")) {
		t.Fatal("unrelated log rejected")
	}
	for _, name := range []string{"mining.seed", "peer.key", "node.lock", "peers.json", "database/MANIFEST"} {
		path := filepath.Join(root, name)
		data := bytes.Repeat([]byte{42}, 32)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if code := Run(t.Context(), []string{"--data-dir", dir, "--log-file", path}, io.Discard, io.Discard); code != ExitUsage {
			t.Fatal(name, code)
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(data, got) {
			t.Fatal(name, err)
		}
	}
	alias := filepath.Join(dir, "alias")
	if err := os.Symlink(root, alias); err == nil && !nodeLogConflict(dir, filepath.Join(alias, "mining.seed")) {
		t.Fatal("directory alias accepted")
	}
}
