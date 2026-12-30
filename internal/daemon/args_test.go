// Command-line parsing, usage errors and informational actions.

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"galben.org/node"
)

func TestMissingDefaultDirectory(t *testing.T) {
	for _, name := range []string{"HOME", "USERPROFILE", "LOCALAPPDATA"} {
		t.Setenv(name, "")
	}
	dir := filepath.Join(t.TempDir(), "not-created")
	for _, args := range [][]string{{"--help"}, {"--version"}, {"--print-config", "--data-dir", dir}} {
		var out, stderr bytes.Buffer
		if code := Run(t.Context(), args, &out, &stderr); code != ExitSuccess || out.Len() == 0 || stderr.Len() != 0 {
			t.Fatal(args, code, stderr.String())
		}
	}
	for _, args := range [][]string{nil, {"--print-config"}} {
		var out, stderr bytes.Buffer
		if code := Run(t.Context(), args, &out, &stderr); code != ExitUsage || out.Len() != 0 || !strings.Contains(stderr.String(), "--data-dir") {
			t.Fatal(args, code, stderr.String())
		}
	}
}

func TestAllOperationalFlags(t *testing.T) {
	defaults, err := node.DefaultConfig()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "data with spaces")
	args := []string{
		"--data-dir", dir, "--prune-gib=5", "--min-free-disk-gib=0", "--db-cache-mib=32",
		"--tx-index", "--address-index", "--mempool-mib=128", "--max-concurrent-validations=3",
		"--max-pending-blocks=64", "--max-pending-memory-mib=256", "--signature-workers=4",
		"--p2p-port=28445", "--p2p-memory-mib=900", "--p2p-upload-mib-per-second=8",
		"--p2p-download-mib-per-second=16", "--p2p-max-peers=90", "--p2p-max-inbound=51",
		"--p2p-max-outbound=23", "--p2p-min-outbound=11", "--p2p-max-peers-per-ip=3",
		"--p2p-max-outbound-peers-per-ipv4-subnet=4", "--p2p-max-outbound-peers-per-ipv6-subnet=5",
		"--p2p-max-known-peers=800", "--p2p-max-sync-peers=6", "--p2p-max-concurrent-block-downloads=7",
		"--p2p-max-pending-headers=900", "--p2p-max-request-retries=9", "--p2p-headers-timeout-seconds=20",
		"--p2p-block-download-idle-timeout-seconds=40", "--p2p-block-download-timeout-seconds=800",
		"--p2p-mempool-sync=false", "--p2p-mempool-sync-peers=12", "--p2p-mempool-sync-interval-seconds=660",
		"--p2p-max-concurrent-tx-requests=13", "--p2p-transaction-timeout-seconds=15",
	}
	a, _, err := parse(args, defaults, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	want := defaults
	want.DataDir, want.PruneGiB, want.MinFreeDiskGiB, want.DBCacheMiB, want.MempoolMiB = dir, 5, 0, 32, 128
	want.TxIndex, want.AddressIndex = true, true
	want.Validation = node.ValidationConfig{MaxConcurrentBlockValidations: 3, MaxPendingBlocks: 64, MaxPendingMemoryMiB: 256, SignatureWorkers: 4}
	want.P2P = node.P2PConfig{
		Port: 28445, MemoryMiB: 900, UploadMiBPerSecond: 8, DownloadMiBPerSecond: 16,
		MaxPeers: 90, MaxInbound: 51, MaxOutbound: 23, MinOutbound: 11, MaxPeersPerIP: 3,
		MaxOutboundPeersPerIPv4Subnet: 4, MaxOutboundPeersPerIPv6Subnet: 5, MaxKnownPeers: 800,
		MaxSyncPeers: 6, MaxConcurrentBlockDownloads: 7, MaxPendingHeaders: 900, MaxRequestRetries: 9,
		HeadersTimeoutSeconds: 20, BlockDownloadIdleTimeoutSeconds: 40, BlockDownloadTimeoutSeconds: 800,
		MempoolSync: false, MempoolSyncPeers: 12, MempoolSyncIntervalSeconds: 660,
		MaxConcurrentTxRequests: 13, TransactionTimeoutSeconds: 15,
	}
	if a.config != want {
		t.Fatal(a.config, want)
	}
	a, _, err = parse(nil, defaults, &bytes.Buffer{})
	if err != nil || a.config != defaults {
		t.Fatal(a, err)
	}
}

func TestInformationalActions(t *testing.T) {
	t.Setenv("GALBEN_P2P_PORT", "invalid")
	t.Setenv("GALBEN_DATA_DIR", "ignored")
	t.Setenv("GALBEN_PASSWORD", "never-print-this-secret")
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	dir := filepath.Join(t.TempDir(), "not-created")
	port := l.Addr().(*net.TCPAddr).Port
	for _, action := range []string{"--help", "-h", "--version", "--print-config"} {
		t.Run(action, func(t *testing.T) {
			var out, stderr bytes.Buffer
			args := []string{action, "--data-dir", dir, fmt.Sprintf("--p2p-port=%d", port)}
			if code := Run(context.Background(), args, &out, &stderr); code != ExitSuccess || stderr.Len() != 0 {
				t.Fatal(code, out.String(), stderr.String())
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatal("informational command created data", err)
			}
			if strings.Contains(out.String(), "never-print-this-secret") {
				t.Fatal("secret disclosed")
			}
			switch action {
			case "--help", "-h":
				if !strings.Contains(out.String(), "p2p-port") || !strings.Contains(out.String(), node.CompiledNetwork()) ||
					!strings.Contains(out.String(), "mining-refresh-seconds") || !strings.Contains(out.String(), "log-level") || !strings.Contains(out.String(), "log-format") || !strings.Contains(out.String(), "p2p-listen-address") || !strings.Contains(out.String(), "p2p-local-only") || !strings.Contains(out.String(), "p2p-bootstrap") {
					t.Fatal(out.String())
				}
			case "--version":
				if !strings.Contains(out.String(), fmt.Sprintf("network=%s protocol=%d", node.CompiledNetwork(), node.ProtocolVersion)) {
					t.Fatal(out.String())
				}
			case "--print-config":
				var d effectiveConfig
				if err := json.Unmarshal(out.Bytes(), &d); err != nil || d.Network != node.CompiledNetwork() ||
					d.ProtocolVersion != node.ProtocolVersion || d.Config.P2P.Port != port || d.Config.DataDir != dir || d.LogLevel != "warn" || d.LogFormat != "text" {
					t.Fatal(d, err)
				}
			}
		})
	}
}

func TestUsageErrors(t *testing.T) {
	tests := [][]string{
		{"--unknown"}, {"unexpected"}, {"--p2p-port"}, {"--p2p-port=0"}, {"--p2p-port=65536"},
		{"--p2p-port=-1"}, {"--prune-gib=4"}, {"--db-cache-mib=0"}, {"--mempool-mib=18446744073709551615"},
		{"--max-pending-memory-mib=18446744073709551616"}, {"--signature-workers=-1"},
		{"--p2p-max-peers=5"}, {"--p2p-block-download-timeout-seconds=1"}, {"--p2p-mempool-sync=bad"},
		{"--help", "--version"}, {"--version", "--print-config"}, {"--print-config", "--p2p-port=0"},
		{"--mining-refresh-seconds=15"}, {"--p2p-local-only=true", "--p2p-listen-address=0.0.0.0"}, {"--p2p-listen-address=localhost"}, {"--p2p-listen-address=127.0.0.1:28445"}, {"--p2p-local-only=invalid"}, {"--p2p-bootstrap=x"}, {"--log-level=verbose"}, {"--log-format=yaml"},
		{"--wallet"}, {"--mining"}, {"--rpc"}, {"--test-base-difficulty=1"}, {"--test-difficulty-growth-interval=0"},
	}
	if node.CompiledNetwork() == "mainnet" {
		tests = append(tests, []string{"--p2p-local-only"})
	}
	for _, args := range tests {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "not-created")
			var out, stderr bytes.Buffer
			code := Run(context.Background(), append([]string{"--data-dir", dir}, args...), &out, &stderr)
			if code != ExitUsage || out.Len() != 0 || stderr.Len() == 0 {
				t.Fatal(code, out.String(), stderr.String())
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatal("usage error created data", err)
			}
		})
	}
}

func TestListenFlags(t *testing.T) {
	t.Setenv("GALBEN_P2P_LISTEN_ADDRESS", "invalid")
	t.Setenv("GALBEN_P2P_LOCAL_ONLY", "invalid")
	defaults, err := node.DefaultConfig()
	if err != nil || defaults.P2P.ListenAddress != "" || defaults.P2P.LocalOnly {
		t.Fatal(defaults, err)
	}
	for _, address := range []string{"127.0.0.1", "::1", "0.0.0.0", "::"} {
		var out, stderr bytes.Buffer
		if code := Run(context.Background(), []string{"--print-config", "--p2p-listen-address=" + address}, &out, &stderr); code != ExitSuccess || stderr.Len() != 0 {
			t.Fatal(code, stderr.String())
		}
		var d effectiveConfig
		if err := json.Unmarshal(out.Bytes(), &d); err != nil || d.Config.P2P.ListenAddress != address || d.Config.P2P.LocalOnly {
			t.Fatal(d, err)
		}
	}
	if node.CompiledNetwork() == "testnet" {
		for _, address := range []string{"", "127.0.0.1", "::1"} {
			a, _, err := parse([]string{"--p2p-local-only", "--p2p-listen-address=" + address}, defaults, &bytes.Buffer{})
			if err != nil || !a.config.P2P.LocalOnly || a.config.P2P.ListenAddress != address {
				t.Fatal(a, err)
			}
		}
	}
}

func TestBootstrapFlags(t *testing.T) {
	// A fixed public peer ID; no identity or socket is created by parsing.
	const id = "12D3KooWFbabE7LFoNgsFH3xYbc7pGncKMMWrsn1cpEYP1k7LWyG"
	tcp := "/ip4/127.0.0.1/tcp/28444/p2p/" + id
	quic := "/ip6/::1/udp/28444/quic-v1/p2p/" + id
	t.Setenv("GALBEN_P2P_BOOTSTRAP", "invalid")
	dir := filepath.Join(t.TempDir(), "not-created")
	args := []string{"--data-dir", dir, "--print-config", "--p2p-bootstrap", tcp, "--p2p-bootstrap=" + quic, "--p2p-bootstrap=" + tcp}
	var out, stderr bytes.Buffer
	code := Run(context.Background(), args, &out, &stderr)
	if node.CompiledNetwork() == "mainnet" {
		if code != ExitUsage || out.Len() != 0 || !strings.Contains(stderr.String(), "only in testnet") {
			t.Fatal(code, out.String(), stderr.String())
		}
	} else {
		var d effectiveConfig
		if err := json.Unmarshal(out.Bytes(), &d); code != ExitSuccess || stderr.Len() != 0 || err != nil ||
			len(d.P2PBootstrap) != 2 || d.P2PBootstrap[0] != tcp || d.P2PBootstrap[1] != quic {
			t.Fatal(code, d, err, stderr.String())
		}
	}
	for _, value := range []string{"", "credential-secret-marker", "/ip4/127.0.0.1/tcp/28444", "/ip4/192.0.2.1/tcp/28444/p2p/" + id} {
		out.Reset()
		stderr.Reset()
		code := Run(context.Background(), []string{"--data-dir", dir, "--p2p-local-only", "--p2p-bootstrap=" + value}, &out, &stderr)
		if code != ExitUsage || out.Len() != 0 || stderr.Len() == 0 || strings.Contains(stderr.String(), "credential-secret-marker") {
			t.Fatal(code, out.String(), stderr.String())
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("bootstrap validation created data", err)
	}
}

func TestMDNSFlags(t *testing.T) {
	t.Setenv("GALBEN_P2P_MDNS", "true")
	dir := filepath.Join(t.TempDir(), "not-created")
	for _, tc := range []struct {
		args             []string
		enabled, invalid bool
	}{
		{nil, false, false},
		{[]string{"--p2p-mdns=false"}, false, false},
		{[]string{"--p2p-mdns"}, true, node.CompiledNetwork() != "testnet"},
		{[]string{"--p2p-mdns", "--p2p-local-only"}, true, true},
		{[]string{"--p2p-mdns", "--p2p-listen-address", "127.0.0.1"}, true, true},
		{[]string{"--p2p-mdns=invalid"}, false, true},
	} {
		var out, stderr bytes.Buffer
		args := append([]string{"--data-dir", dir, "--print-config"}, tc.args...)
		code := Run(context.Background(), args, &out, &stderr)
		if tc.invalid {
			if code != ExitUsage || out.Len() != 0 || stderr.Len() == 0 {
				t.Fatal(args, code, out.String(), stderr.String())
			}
			continue
		}
		var d effectiveConfig
		if err := json.Unmarshal(out.Bytes(), &d); code != ExitSuccess || stderr.Len() != 0 || err != nil || d.P2PMDNS != tc.enabled {
			t.Fatal(args, code, d, err, stderr.String())
		}
	}
	var out, stderr bytes.Buffer
	if code := Run(context.Background(), []string{"--help"}, &out, &stderr); code != ExitSuccess || !strings.Contains(out.String(), "-p2p-mdns") {
		t.Fatal(code, out.String(), stderr.String())
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("mDNS arguments created data", err)
	}
}
