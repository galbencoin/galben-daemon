// Valid and invalid combinations of services.

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestServiceModes(t *testing.T) {
	const remote = "https://private-marker@example.invalid"
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"full node", nil, ""},
		{"node with wallet missing files", []string{"--wallet"}, "Local wallet requires"},
		{"mining node", []string{"--mining", "--mining-address", "private-marker"}, "valid --mining-address"},
		{"wallet and mining missing files", []string{"--wallet", "--mining", "--mining-address", "private-marker"}, "Local wallet requires"},
		{"offline wallet missing files", []string{"--node=false", "--wallet", "--offline"}, "Local wallet requires"},
		{"remote wallet", []string{"--node=false", "--wallet", "--remote-node", remote}, "Wallet service is unavailable"},
		{"node with RPC", []string{"--rpc"}, "RPC requires --rpc-socket"},
		{"dedicated bootstrap", []string{"--bootstrap-only"}, "separate bootstrap project"},
		{"explicit defaults", []string{"--node=true", "--wallet=false", "--mining=false", "--rpc=false"}, ""},
		{"empty", []string{"--node=false"}, "At least one service"},
		{"no provider", []string{"--node=false", "--mining", "--mining-address=private-marker"}, "job provider"},
		{"conflicting backends", []string{"--node=false", "--wallet", "--offline", "--remote-node=" + remote}, "mutually exclusive"},
		{"missing backend", []string{"--node=false", "--wallet"}, "requires --offline or --remote-node"},
		{"local and remote", []string{"--wallet", "--remote-node", remote}, "require --node=false"},
		{"local and offline", []string{"--wallet", "--offline"}, "require --node=false"},
		{"orphan wallet file", []string{"--wallet-file=private-marker"}, "Wallet file options require"},
		{"orphan password file", []string{"--wallet-password-file=private-marker"}, "Wallet file options require"},
		{"missing password file", []string{"--wallet", "--wallet-file=private-marker"}, "Local wallet requires"},
		{"orphan offline", []string{"--offline"}, "require --wallet"},
		{"orphan endpoint", []string{"--remote-node="}, "require --wallet"},
		{"orphan payout", []string{"--mining-address=private-marker"}, "requires --mining"},
		{"orphan P2P", []string{"--node=false", "--wallet", "--offline", "--p2p-port=28444"}, "Node options require"},
		{"orphan index", []string{"--node=false", "--wallet", "--offline", "--tx-index=false"}, "Node options require"},
		{"configuration", []string{"--print-config", "--rpc"}, "RPC requires --rpc-socket"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			args := append([]string{"--data-dir", filepath.Join(dir, "data"), "--log-file", filepath.Join(dir, "daemon.log")}, tc.args...)
			if tc.want == "" {
				args = append(args, "--print-config")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var out, stderr bytes.Buffer
			code := Run(ctx, args, &out, &stderr)
			if tc.want == "" {
				var cfg struct{ Services map[string]bool }
				if code != ExitSuccess || stderr.Len() != 0 || json.Unmarshal(out.Bytes(), &cfg) != nil || len(cfg.Services) != 4 {
					t.Fatal(code, out.String(), stderr.String())
				}
				for _, name := range []string{"Node", "Wallet", "Mining", "RPC"} {
					if enabled, ok := cfg.Services[name]; !ok || enabled != (name == "Node") {
						t.Fatal(cfg.Services)
					}
				}
			} else if code != ExitUsage || out.Len() != 0 || !strings.Contains(stderr.String(), tc.want) || strings.Contains(stderr.String(), "private-marker") {
				t.Fatal(code, out.String(), stderr.String())
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatal("unexpected startup side effects", entries, err)
			}
		})
	}
}

func TestServiceSwitches(t *testing.T) {
	for mask := 0; mask < 16; mask++ {
		args := []string{"--print-config"}
		for bit, name := range []string{"node", "wallet", "mining", "rpc"} {
			args = append(args, fmt.Sprintf("--%s=%t", name, mask&(1<<bit) != 0))
		}
		want := ExitUsage
		if mask == 1 {
			want = ExitSuccess
		}
		var out, stderr bytes.Buffer
		if code := Run(context.Background(), args, &out, &stderr); code != want {
			t.Fatal(args, code, stderr.String())
		}
	}
}
