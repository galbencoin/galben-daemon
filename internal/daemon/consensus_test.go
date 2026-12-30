// Experimental difficulty flags in both build profiles.

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"galben.org/node"
)

func TestConsensusFlags(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "not-created")
	run := func(want int, args ...string) string {
		t.Helper()
		var out, stderr bytes.Buffer
		code := Run(context.Background(), append([]string{"--data-dir", dir}, args...), &out, &stderr)
		if code != want || (code == ExitSuccess) != (stderr.Len() == 0) || code != ExitSuccess && out.Len() != 0 {
			t.Fatal(args, code, out.String(), stderr.String())
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatal("unexpected data directory", err)
		}
		return out.String()
	}
	help := run(ExitSuccess, "--help")
	testnet := node.CompiledNetwork() == "testnet"
	for _, flag := range []string{"--test-base-difficulty", "--test-difficulty-growth-interval"} {
		if strings.Contains(help, flag[1:]) != testnet {
			t.Fatal("incorrect flag registration", flag)
		}
		if !testnet {
			run(ExitUsage, flag, "2")
			run(ExitUsage, "--print-config", flag+"=2")
		}
		for _, bad := range []string{"-1", "0", "18446744073709551616", "abc", ""} {
			run(ExitUsage, "--print-config", flag+"="+bad)
		}
	}
	if !testnet {
		if strings.Contains(run(ExitSuccess, "--print-config"), "TestnetConsensus") {
			t.Fatal("mainnet exposed testnet settings")
		}
		return
	}
	t.Setenv("GALBEN_TEST_BASE_DIFFICULTY", "7")
	t.Setenv("GALBEN_TEST_DIFFICULTY_GROWTH_INTERVAL", "9")
	check := func(base, interval uint64, flags ...string) {
		t.Helper()
		data := run(ExitSuccess, append([]string{"--print-config"}, flags...)...)
		var c effectiveConfig
		if err := json.Unmarshal([]byte(data), &c); err != nil || c.TestnetConsensus == nil || c.TestnetConsensus.BaseDifficulty != base || c.TestnetConsensus.DifficultyGrowthInterval != interval {
			t.Fatal(data, err)
		}
	}
	check(10, 105120)
	check(2, 105120, "--test-base-difficulty=2")
	check(10, 1, "--test-difficulty-growth-interval", "1")
	check(math.MaxUint64, math.MaxUint64, "--test-base-difficulty=18446744073709551615", "--test-difficulty-growth-interval=18446744073709551615")
	run(ExitUsage, "--test-base-difficulty=1")
	check(10, 105120)
}
