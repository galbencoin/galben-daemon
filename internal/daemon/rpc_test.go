// Checks of the RPC paths and credentials before the node starts.

package daemon

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func rpcTestFiles(t *testing.T) (string, string, map[string]string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "galben-rpc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	tokens := map[string]string{"read": strings.Repeat("a", 64), "stop": strings.Repeat("b", 64), "mining": strings.Repeat("c", 64), "wallet": strings.Repeat("d", 64)}
	raw := `{"read":"` + tokens["read"] + `","stop":"` + tokens["stop"] + `","mining":"` + tokens["mining"] + `","wallet":"` + tokens["wallet"] + `"}`
	file := filepath.Join(dir, "credentials")
	if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		// The name of the directory is unique, so the pipe reuses it.
		return `\\.\pipe\` + filepath.Base(dir), file, tokens
	}
	return filepath.Join(dir, "rpc.sock"), file, tokens
}

func TestRPCConfiguration(t *testing.T) {
	socket, file, tokens := rpcTestFiles(t)
	args := []string{"--rpc", "--rpc-socket", socket, "--rpc-credentials-file", file}
	var out, log bytes.Buffer
	if code := Run(context.Background(), append(args, "--print-config"), &out, &log); code != ExitSuccess {
		t.Fatal(code, log.String())
	}
	if !strings.Contains(out.String(), `"RPC": true`) || !strings.Contains(out.String(), `"RPCCredentialsFileSet": true`) ||
		strings.Contains(out.String(), file) || strings.Contains(out.String(), socket) {
		t.Fatal("unexpected public configuration")
	}
	for _, token := range tokens {
		if strings.Contains(out.String(), token) || strings.Contains(log.String(), token) {
			t.Fatal("credential exposed")
		}
	}
	if _, err := os.Lstat(socket); !os.IsNotExist(err) {
		t.Fatal("print-config created socket")
	}
	for _, invalid := range [][]string{
		{"--rpc-socket", socket}, {"--rpc"}, {"--node=false", "--rpc", "--rpc-socket", socket, "--rpc-credentials-file", file},
	} {
		out.Reset()
		log.Reset()
		if code := Run(context.Background(), invalid, &out, &log); code != ExitUsage {
			t.Fatal(code, log.String())
		}
	}
	// The credential file may never be opened as a log destination.
	log.Reset()
	if code := Run(context.Background(), append(args, "--log-file", file), &out, &log); code != ExitOperational {
		t.Fatal(code, log.String())
	}
	if err := chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	log.Reset()
	if code := Run(context.Background(), args, &out, &log); code != ExitOperational {
		t.Fatal(code, log.String())
	}
	if strings.Contains(log.String(), "Starting node") || strings.Contains(log.String(), tokens["read"]) {
		t.Fatal("invalid credentials reached node startup or logs")
	}
}
