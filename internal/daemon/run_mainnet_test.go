//go:build !testnet

// Mainnet startup must fail while its genesis is not configured.

package daemon

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMainnetStartupFailure(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "not-created")
	var out, stderr bytes.Buffer
	code := Run(context.Background(), []string{"--data-dir", dir}, &out, &stderr)
	if code != ExitOperational || out.Len() != 0 || !strings.Contains(stderr.String(), "mainnet genesis") {
		t.Fatal(code, out.String(), stderr.String())
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("mainnet failure created data", err)
	}
}
