// The private endpoint of --rpc-auto.

package daemon

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	api "galben.org/node/walletapi"
	"galben.org/rpc"
)

// readConnection returns the published file, which must be private.
func readConnection(t *testing.T, dir string) rpc.Connection {
	t.Helper()
	raw, _, err := api.ReadPrivateFile(filepath.Join(dir, rpc.ConnectionFile), 1, rpc.MaxConnectionBytes)
	if err != nil {
		t.Fatal(err)
	}
	c, err := rpc.DecodeConnection(raw)
	if err != nil || c.PID != os.Getpid() {
		t.Fatal(c.PID, err)
	}
	return c
}

func TestRPCEndpoint(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data", "network", "rpc")
	first, err := openRPCEndpoint(dir)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0700 {
		t.Fatal(info, err)
	}
	if err := first.publish(); err != nil {
		t.Fatal(err)
	}
	published := readConnection(t, dir)
	if _, err := openRPCEndpoint(dir); !errors.Is(err, errDirectoryLocked) {
		t.Fatal("shared directory", err)
	}
	if again := readConnection(t, dir); again.Endpoint != published.Endpoint || again.Tokens[rpc.Read] != published.Tokens[rpc.Read] {
		t.Fatal("the second process changed the file")
	}
	// Simulate a crash: the lock disappears and the files stay.
	if err := first.lock.Unlock(); err != nil {
		t.Fatal(err)
	}
	if rpc.SocketIsFile {
		if err := os.WriteFile(published.Endpoint, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	second, err := openRPCEndpoint(dir)
	if err != nil {
		t.Fatal(err)
	}
	if second.connection.Tokens[rpc.Read] == published.Tokens[rpc.Read] {
		t.Fatal("tokens used again")
	}
	if _, err := os.Lstat(second.file); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("old connection file kept", err)
	}
	if err := rpc.ValidateSocket(second.connection.Endpoint); err != nil {
		t.Fatal("old socket kept", err)
	}
	if err := second.close(); err != nil {
		t.Fatal(err)
	}
}

func TestLongSocketPath(t *testing.T) {
	if !rpc.SocketIsFile {
		t.Skip("the name of a pipe does not depend on the directory")
	}
	dir := filepath.Join(t.TempDir(), strings.Repeat("x", rpc.MaxSocketPath), "rpc")
	first, err := openRPCEndpoint(dir)
	if err != nil {
		t.Fatal(err)
	}
	socket := first.connection.Endpoint
	if len(socket) > rpc.MaxSocketPath || first.temporary == "" || rpc.ValidateSocket(socket) != nil {
		t.Fatal(socket)
	}
	if err := first.publish(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(socket, nil, 0600); err != nil {
		t.Fatal(err)
	}
	// The next process also removes the temporary directory after a crash.
	if err := first.lock.Unlock(); err != nil {
		t.Fatal(err)
	}
	second, err := openRPCEndpoint(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(first.temporary); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("temporary directory kept", err)
	}
	if err := second.close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(second.temporary); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("temporary directory kept after closing", err)
	}
	// An endpoint with another name is not a directory of the daemon.
	other := filepath.Join(t.TempDir(), rpcSocketFile)
	if err := os.WriteFile(other, nil, 0600); err != nil {
		t.Fatal(err)
	}
	removeTemporarySocket(other)
	if _, err := os.Lstat(other); err != nil {
		t.Fatal("unrelated file removed", err)
	}
}

func TestServiceWithoutWallet(t *testing.T) {
	s := newLocalService(arguments{}, slog.New(slog.DiscardHandler))
	s.open(nil, nil)
	for _, method := range []string{rpc.MethodWalletMnemonic, rpc.MethodWalletList, rpc.MethodWalletLock} {
		if _, err := s.handle(t.Context(), rpc.Request{Method: method}); !errors.Is(err, rpc.ErrUnavailable) {
			t.Fatal(method, err)
		}
	}
}
