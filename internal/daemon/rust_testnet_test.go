//go:build testnet && unix

// Mining with the real Rust worker. Requires GALBEN_TEST_MINER_PATH.

package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"galben.org/node"
)

func TestRustMiningNetwork(t *testing.T) {
	path := os.Getenv("GALBEN_TEST_MINER_PATH")
	if path == "" {
		t.Skip("set GALBEN_TEST_MINER_PATH to the release Rust worker")
	}
	testRustMiningNetwork(t, path, "cpu", "")
}

func TestRustOpenCLMiningNetwork(t *testing.T) {
	path := os.Getenv("GALBEN_TEST_MINER_PATH")
	device, ok := os.LookupEnv("GALBEN_TEST_OPENCL_DEVICE")
	if path == "" || !ok {
		t.Skip("requires physical OpenCL GPU and release Rust worker")
	}
	testRustMiningNetwork(t, path, "gpu", device)
}

func testRustMiningNetwork(t *testing.T, path, backend, device string) {
	t.Helper()
	for _, disconnected := range []bool{false, true} {
		t.Run(fmt.Sprintf("disconnected=%t", disconnected), func(t *testing.T) {
			var clock atomic.Uint64
			clock.Store(uint64(time.Now().Unix()))
			params := node.TestnetConsensus{BaseDifficulty: 2, DifficultyGrowthInterval: 100}
			rules, err := node.DefaultTestnetRules()
			if err != nil {
				t.Fatal(err)
			}
			rules.MinimumBlockInterval = 10
			open := func(c node.Config, seeds []string) *node.Node {
				t.Helper()
				n, err := node.OpenWithRules(t.Context(), c, clock.Load, nil, seeds, false, &params, &rules)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := n.Close(); err != nil {
						t.Error(err)
					}
				})
				return n
			}
			ac, bc := miningNodeConfig(t), miningNodeConfig(t)
			for ac.P2P.Port == bc.P2P.Port {
				bc = miningNodeConfig(t)
			}
			a := open(ac, nil)
			seed := fmt.Sprintf("/ip4/127.0.0.1/tcp/%d/p2p/%s", ac.P2P.Port, a.Diagnostics().PeerID)
			b := open(bc, []string{seed})
			peerID := b.Diagnostics().PeerID
			m, err := a.OpenMining(payoutAddress, disconnected)
			if err != nil {
				t.Fatal(err)
			}
			waitMining(t, "nodes synchronized", func() bool {
				return a.Diagnostics().State == "Synced" && b.Diagnostics().State == "Synced"
			})
			if disconnected {
				if err := b.Close(); err != nil {
					t.Fatal(err)
				}
				waitMining(t, "isolated genesis ready", func() bool { return a.Diagnostics().State == "Offline" && m.Ready() })
			}
			ctx, cancel := context.WithCancel(t.Context())
			var logs lockedBuffer
			log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			done := make(chan error, 1)
			go func() { done <- runMining(ctx, nodeMiningSource{m}, path, backend, 2, device, log) }()
			defer func() {
				cancel()
				select {
				case err := <-done:
					if err != nil {
						t.Error(err)
					}
				case <-time.After(10 * time.Second):
					t.Error("Rust worker shutdown timeout")
				}
			}()
			waitMining(t, "Rust proof accepted before activation", func() bool {
				return strings.Contains(logs.String(), "status=PendingActivation")
			})
			if a.Diagnostics().Height != 0 || b.Diagnostics().Height != 0 {
				t.Fatal("early activation")
			}
			// Stop after exactly one accepted candidate.
			cancel()
			select {
			case err := <-done:
				done <- err
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("worker did not stop")
			}
			if strings.Contains(logs.String(), "without a clean shutdown") {
				t.Fatal(logs.String())
			}
			clock.Add(10)
			waitMining(t, "A activated the Rust block", func() bool { return a.Diagnostics().Height == 1 })
			if disconnected {
				// Reopen B with its original data and identity on a free port.
				bc.P2P.Port = miningNodeConfig(t).P2P.Port
				b = open(bc, []string{seed})
				if b.Diagnostics().PeerID != peerID {
					t.Fatal("B identity changed on restart")
				}
			}
			waitMining(t, "B validated the same block", func() bool {
				ad, bd := a.Diagnostics(), b.Diagnostics()
				return ad.Height == 1 && bd.Height == 1 && ad.Tip == bd.Tip
			})
			t.Logf("height=%d tip=%s", a.Diagnostics().Height, a.Diagnostics().Tip)
		})
	}
}

func TestRustMiningCLI(t *testing.T) {
	path := os.Getenv("GALBEN_TEST_MINER_PATH")
	if path == "" {
		t.Skip("set GALBEN_TEST_MINER_PATH to the release Rust worker")
	}
	c := miningNodeConfig(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var out, logs lockedBuffer
	args := []string{"--data-dir", c.DataDir, "--min-free-disk-gib=0", "--db-cache-mib=4",
		"--p2p-local-only", "--p2p-listen-address=127.0.0.1", fmt.Sprintf("--p2p-port=%d", c.P2P.Port),
		"--mining", "--mining-allow-offline", "--miner-path", path, "--mining-address", payoutAddress,
		"--miner-backend=auto", "--miner-threads=2", "--log-level=debug",
		"--test-base-difficulty=2", "--test-difficulty-growth-interval=100"}
	done := make(chan int, 1)
	go func() { done <- Run(ctx, args, &out, &logs) }()
	defer func() {
		cancel()
		select {
		case code := <-done:
			if code != ExitSuccess {
				t.Error(code, logs.String())
			}
		case <-time.After(10 * time.Second):
			t.Error("CLI shutdown timeout")
		}
	}()
	waitMining(t, "CLI Rust worker accepted proof", func() bool {
		return strings.Contains(logs.String(), "status=PendingActivation")
	})
	cancel()
	select {
	case code := <-done:
		done <- code
		if code != ExitSuccess || out.String() != "" || !strings.Contains(logs.String(), "Node closed") ||
			strings.Contains(logs.String(), "without a clean shutdown") {
			t.Fatal(code, out.String(), logs.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("CLI worker shutdown timeout")
	}
}

func TestRustMissingDeviceCLI(t *testing.T) {
	path := os.Getenv("GALBEN_TEST_MINER_PATH")
	if path == "" {
		t.Skip("set GALBEN_TEST_MINER_PATH to the release Rust worker")
	}
	c := miningNodeConfig(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var out, logs lockedBuffer
	args := []string{"--data-dir", c.DataDir, "--min-free-disk-gib=0", "--db-cache-mib=4",
		"--p2p-local-only", "--p2p-listen-address=127.0.0.1", fmt.Sprintf("--p2p-port=%d", c.P2P.Port),
		"--mining", "--mining-allow-offline", "--miner-path", path, "--mining-address", payoutAddress,
		"--miner-backend=gpu", "--miner-device=4294967295", "--log-level=info"}
	if code := Run(ctx, args, &out, &logs); code != ExitOperational || out.String() != "" ||
		!strings.Contains(logs.String(), "Requested miner backend or device unavailable") ||
		!strings.Contains(logs.String(), "Node closed") {
		t.Fatal(code, out.String(), logs.String())
	}
}
