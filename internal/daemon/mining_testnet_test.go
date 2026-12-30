//go:build testnet && unix

// Mining with real nodes and a worker process written for the tests.

package daemon

import (
	"bytes"
	"context"
	"crypto/sha3"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"galben.org/daemon/internal/mineripc"
	"galben.org/node"
)

// The helper uses the documented wire format rather than mineripc's codec.
// A test-only wrapper execs this test executable without inheriting secrets.
func TestMiningWorkerProcess(t *testing.T) {
	if len(os.Args) < 4 || os.Args[len(os.Args)-3] != "--" {
		t.Skip("subprocess only")
	}
	mode, trace := os.Args[len(os.Args)-2], os.Args[len(os.Args)-1]
	if os.Getenv("GALBEN_PRIVATE_MARKER") != "" {
		os.Exit(10)
	}
	f, err := os.OpenFile(trace, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		os.Exit(11)
	}
	defer f.Close()
	fmt.Fprintln(f, "pid", os.Getpid())
	type message struct {
		kind byte
		id   uint64
		data []byte
	}
	read := func() (message, error) {
		var length [4]byte
		if _, err := io.ReadFull(os.Stdin, length[:]); err != nil {
			return message{}, err
		}
		n := binary.BigEndian.Uint32(length[:])
		if n < 10 || n > 2935 {
			return message{}, errors.New("bad frame length")
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(os.Stdin, b); err != nil || b[0] != 1 {
			return message{}, errors.New("bad frame")
		}
		return message{b[1], binary.BigEndian.Uint64(b[2:10]), b[10:]}, nil
	}
	send := func(kind byte, id uint64, data []byte) {
		b := make([]byte, 14+len(data))
		binary.BigEndian.PutUint32(b[:4], uint32(len(b)-4))
		b[4], b[5] = 1, kind
		binary.BigEndian.PutUint64(b[6:14], id)
		copy(b[14:], data)
		if _, err := os.Stdout.Write(b); err != nil {
			os.Exit(12)
		}
	}
	hello, err := read()
	if err != nil || hello.kind != 1 || hello.id != 0 || len(hello.data) != 0 {
		os.Exit(13)
	}
	send(2, 0, []byte{1})
	messages := make(chan message, 1)
	go func() {
		defer close(messages)
		for {
			m, err := read()
			if err != nil {
				return
			}
			messages <- m
		}
	}()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	var active, last, hashes uint64
	for {
		select {
		case m, ok := <-messages:
			if !ok {
				os.Exit(0)
			}
			switch m.kind {
			case 3:
				if m.id <= last || active != 0 || len(m.data) != 2925 {
					os.Exit(14)
				}
				active, last, hashes = m.id, m.id, 0
				fmt.Fprintln(f, "job", active)
				if mode == "crash" {
					os.Exit(15)
				}
				if mode == "invalid" || mode == "network" && active == 2 {
					if mode == "network" {
						// Delayed solution from job 1 must never complete job 2.
						send(5, 1, make([]byte, 16))
					}
					var nonce [16]byte
					for i := uint64(0); ; i++ {
						if i == 100000 {
							os.Exit(16)
						}
						binary.BigEndian.PutUint64(nonce[8:], i)
						hash := sha3.Sum512(append(m.data, nonce[:]...))
						if (bytes.Compare(hash[:], m.data[2861:]) < 0) == (mode != "invalid") {
							break
						}
					}
					send(5, active, nonce[:])
					active = 0
				}
			case 4:
				if m.id > last || len(m.data) != 0 {
					os.Exit(17)
				}
				fmt.Fprintln(f, "cancel", m.id)
				if active == m.id {
					active = 0
				}
			case 8:
				fmt.Fprintln(f, "shutdown")
				os.Exit(0)
			default:
				os.Exit(18)
			}
		case <-tick.C:
			if active != 0 {
				hashes++
				var b [8]byte
				binary.BigEndian.PutUint64(b[:], hashes)
				send(6, active, b[:])
			}
		}
	}
}

func workerProgram(t *testing.T, mode string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(dir, "trace")
	path := filepath.Join(dir, "worker")
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	script := "#!/bin/sh\nexec " + quote(executable) + " -test.run='^TestMiningWorkerProcess$' -- " + quote(mode) + " " + quote(trace) + "\n"
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return path, trace
}

func waitMining(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatal("timeout:", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func traceHas(path, token string) bool {
	data, _ := os.ReadFile(path)
	return strings.Contains(string(data), token+"\n")
}

func assertMinerReaped(t *testing.T, trace string, count int) {
	t.Helper()
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "pid ") {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimPrefix(line, "pid "))
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatal("worker not reaped", pid, err)
		}
		total++
	}
	if total != count {
		t.Fatal(total, count, string(raw))
	}
}

func miningNodeConfig(t *testing.T) node.Config {
	t.Helper()
	c, err := node.DefaultConfig()
	if err != nil {
		t.Fatal(err)
	}
	c.DataDir, c.MinFreeDiskGiB, c.DBCacheMiB = t.TempDir(), 0, 4
	c.P2P.LocalOnly, c.P2P.ListenAddress = true, "127.0.0.1"
	for range 20 {
		tcp, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := tcp.Addr().(*net.TCPAddr).Port
		udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
		tcp.Close()
		if err == nil {
			udp.Close()
			c.P2P.Port = port
			return c
		}
	}
	t.Fatal("no free TCP/UDP port")
	return c
}

func TestMiningTwoNodes(t *testing.T) {
	t.Setenv("GALBEN_PRIVATE_MARKER", "private-seed-marker")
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
		n, err := node.OpenWithRules(context.Background(), c, clock.Load, nil, seeds, false, &params, &rules)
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
	bc := miningNodeConfig(t)
	b := open(bc, nil)
	bInfo := b.Diagnostics()
	ac := miningNodeConfig(t)
	for ac.P2P.Port == bc.P2P.Port {
		ac = miningNodeConfig(t)
	}
	a := open(ac, []string{fmt.Sprintf("/ip4/127.0.0.1/tcp/%d/p2p/%s", bc.P2P.Port, bInfo.PeerID)})
	m, err := a.OpenMining(payoutAddress, false)
	if err != nil {
		t.Fatal(err)
	}
	waitMining(t, "both nodes synchronized", func() bool { return m.Ready() && b.Diagnostics().State == "Synced" })
	path, trace := workerProgram(t, "network")
	ctx, cancel := context.WithCancel(context.Background())
	var logs lockedBuffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	done := make(chan error, 1)
	go func() { done <- runMining(ctx, nodeMiningSource{m}, path, "cpu", 2, "", log) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("miner did not stop")
		}
	}()
	waitMining(t, "job 1", func() bool { return traceHas(trace, "job 1") })
	clock.Add(10)
	waitMining(t, "expired job cancelled", func() bool { return traceHas(trace, "cancel 1") })
	waitMining(t, "validated job 2", func() bool { return strings.Contains(logs.String(), "status=PendingActivation") })
	if a.Diagnostics().Height != 0 || b.Diagnostics().Height != 0 {
		t.Fatal("early activation")
	}
	clock.Add(10)
	waitMining(t, "same activated block", func() bool {
		ad, bd := a.Diagnostics(), b.Diagnostics()
		return ad.Height == 1 && bd.Height == 1 && ad.Tip == bd.Tip
	})
	waitMining(t, "job 3", func() bool { return traceHas(trace, "job 3") })
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	waitMining(t, "lost synchronization cancellation", func() bool { return traceHas(trace, "cancel 3") })
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err, logs.String())
		}
		done <- nil // permit deferred cleanup to observe completion
	case <-time.After(15 * time.Second):
		t.Fatal("miner shutdown timeout")
	}
	if !traceHas(trace, "shutdown") {
		t.Fatal("worker did not receive shutdown")
	}
	assertMinerReaped(t, trace, 1)
	if strings.Contains(logs.String(), "private-seed-marker") {
		t.Fatal("private marker leaked")
	}
}

func TestMiningRealWorkerRestart(t *testing.T) {
	path, trace := workerProgram(t, "crash")
	s := &coordinatorFixture{ready: true}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	err := coordinateMining(t.Context(), s, func(ctx context.Context) (miningWorker, error) {
		w, err := mineripc.StartMiner(ctx, path, "auto", 0, "", nil)
		if err != nil {
			return nil, err
		}
		return w, nil
	}, log, time.Millisecond, time.Millisecond)
	if err == nil || s.completed != 0 {
		t.Fatal(err, s.completed)
	}
	assertMinerReaped(t, trace, miningAttempts)
}

func TestMiningInvalidWorker(t *testing.T) {
	c := miningNodeConfig(t)
	var clock atomic.Uint64
	clock.Store(uint64(time.Now().Unix()))
	params := node.TestnetConsensus{BaseDifficulty: 2, DifficultyGrowthInterval: 100}
	n, err := node.OpenWithRules(t.Context(), c, clock.Load, nil, nil, false, &params, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	m, err := n.OpenMining(payoutAddress, true)
	if err != nil {
		t.Fatal(err)
	}
	waitMining(t, "isolated node ready", m.Ready)
	path, trace := workerProgram(t, "invalid")
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	err = coordinateMining(t.Context(), nodeMiningSource{m}, func(ctx context.Context) (miningWorker, error) {
		w, err := mineripc.StartMiner(ctx, path, "auto", 0, "", nil)
		if err != nil {
			return nil, err
		}
		return w, nil
	}, log, time.Millisecond, time.Millisecond)
	if err == nil || strings.Count(logs.String(), "Invalid mining solution rejected") != miningAttempts ||
		n.Diagnostics().Height != 0 || !m.Ready() {
		t.Fatal(err, n.Diagnostics(), logs.String())
	}
	assertMinerReaped(t, trace, miningAttempts)
}

func TestMiningDaemonRun(t *testing.T) {
	c := miningNodeConfig(t)
	path, trace := workerProgram(t, "crash")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	args := []string{"--data-dir", c.DataDir, "--min-free-disk-gib=0", "--db-cache-mib=4", "--log-level=info",
		"--p2p-local-only", "--p2p-listen-address=127.0.0.1", fmt.Sprintf("--p2p-port=%d", c.P2P.Port),
		"--mining", "--mining-allow-offline", "--miner-path", path, "--mining-address", payoutAddress,
		"--test-base-difficulty=2", "--test-difficulty-growth-interval=100"}
	var out, logs bytes.Buffer
	if code := Run(ctx, args, &out, &logs); code != ExitOperational || out.Len() != 0 ||
		!strings.Contains(logs.String(), "Mining stopped after worker failures") ||
		!strings.Contains(logs.String(), "Node closed") {
		t.Fatal(code, out.String(), logs.String())
	}
	assertMinerReaped(t, trace, miningAttempts)
	// Reopen the same ledger on a fresh port to verify directory ownership.
	// Process-level socket reuse is covered by TestTwoProcesses.
	c.P2P.Port = miningNodeConfig(t).P2P.Port
	params := node.TestnetConsensus{BaseDifficulty: 2, DifficultyGrowthInterval: 100}
	n, err := node.OpenWithRules(ctx, c, nil, nil, nil, false, &params, nil)
	if err != nil {
		t.Fatal("reopen after worker failure", err)
	}
	defer n.Close()
	if n.Diagnostics().Height != 0 {
		t.Fatal("crashed worker produced a block")
	}
	if _, err := os.Stat(filepath.Join(c.DataDir, "testnet", "mining.seed")); err != nil {
		t.Fatal("missing persistent signer", err)
	}
}
