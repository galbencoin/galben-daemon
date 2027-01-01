// Experimental block rule flags in both build profiles.

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"galben.org/node"
)

func TestRuleFlags(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "absent")
	run := func(want int, args ...string) string {
		t.Helper()
		var out, stderr bytes.Buffer
		code := Run(context.Background(), append([]string{"--data-dir", dir}, args...), &out, &stderr)
		if code != want || (want == ExitSuccess) != (stderr.Len() == 0) || want != ExitSuccess && out.Len() != 0 {
			t.Fatal(args, code, stderr.String())
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatal("unexpected side effect", err)
		}
		return out.String()
	}
	testnet := node.CompiledNetwork() == "testnet"
	help := run(ExitSuccess, "--help")
	args := []string{"--print-config"}
	for _, tc := range []struct{ name, value, invalid string }{
		{"minimum-block-interval", "1", "0"},
		{"asr-window", "1", "1001"},
		{"stake-activation-height", "2", "1"},
		{"stake-lock-blocks", "4", "0"},
		{"block-reconstruction-timeout-seconds", "3", "9223372037"},
		{"max-block-size", "32768", "285212673"},
		{"max-transactions-per-block", "3", "20001"},
		{"max-recipients-per-transaction", "2", "101"},
	} {
		flag := "--test-" + tc.name
		if strings.Contains(help, flag[1:]) != testnet {
			t.Fatal("wrong network registration", flag)
		}
		for _, bad := range []string{"0", "-1", tc.invalid, "18446744073709551616"} {
			run(ExitUsage, "--print-config", flag+"="+bad)
		}
		if !testnet {
			run(ExitUsage, flag, tc.value)
			run(ExitUsage, "--print-config", flag+"="+tc.value)
		} else {
			run(ExitSuccess, "--print-config", flag, tc.value)
		}
		args = append(args, flag+"="+tc.value)
	}
	data := run(ExitSuccess, "--print-config")
	if !testnet {
		if strings.Contains(data, "TestnetRules") {
			t.Fatal("mainnet exposed testnet rules")
		}
		return
	}
	var c effectiveConfig
	defaults, err := node.DefaultTestnetRules()
	if err != nil || json.Unmarshal([]byte(data), &c) != nil || c.TestnetRules == nil || *c.TestnetRules != defaults {
		t.Fatal(data, err)
	}
	data = run(ExitSuccess, args...)
	if err := json.Unmarshal([]byte(data), &c); err != nil {
		t.Fatal(err)
	}
	r := c.TestnetRules
	if r == nil || r.MinimumBlockInterval != 1 || r.ASRWindow != 1 || r.StakeActivationHeight != 2 || r.StakeLockBlocks != 4 ||
		r.BlockReconstructionTimeoutSeconds != 3 || r.MaxBlockSize != 32768 || r.MaxTransactionsPerBlock != 3 || r.MaxRecipientsPerTransaction != 2 {
		t.Fatal(data)
	}
}

func TestPruneMiBFlag(t *testing.T) {
	testnet := node.CompiledNetwork() == "testnet"
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"--test-prune-mib=8"}, ExitSuccess},
		{[]string{"--test-prune-mib=8", "--prune-gib=5"}, ExitUsage},
		{[]string{"--test-prune-mib=-1"}, ExitUsage},
		{[]string{"--test-prune-mib=8", "--node=false", "--wallet", "--offline"}, ExitUsage},
	} {
		var out, stderr bytes.Buffer
		code := Run(context.Background(), append([]string{"--data-dir=absent", "--print-config"}, tc.args...), &out, &stderr)
		want := tc.code
		if !testnet {
			want = ExitUsage
		}
		if code != want || code == ExitSuccess && !strings.Contains(out.String(), `"PruneMiB": 8`) {
			t.Fatal(tc.args, code, out.String(), stderr.String())
		}
	}
}
