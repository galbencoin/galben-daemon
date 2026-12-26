package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
