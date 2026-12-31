//go:build testnet && unix

// Two daemon processes that connect, restart and connect again.

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"

	"galben.org/node"
)

type daemonEvent struct {
	Rules                                        *node.TestnetRules
	Msg, Network, Genesis, Tip, State, Transport string
	PeerID                                       string `json:"peer_id"`
	ChainID                                      string `json:"chain_id"`
	Addresses                                    []string
	Height                                       *uint64
	BaseDifficulty                               uint64 `json:"base_difficulty"`
	GrowthInterval                               uint64 `json:"difficulty_growth_interval"`
}

type daemonProcess struct {
	cmd     *exec.Cmd
	lines   chan string
	done    chan struct{}
	err     error
	started daemonEvent
}

func localPort(t *testing.T) int {
	t.Helper()
	for range 20 {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := l.Addr().(*net.TCPAddr).Port
		u, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
		l.Close()
		if err == nil {
			u.Close()
			return port
		}
	}
	t.Fatal("no free TCP/UDP port")
	return 0
}

func startDaemon(t *testing.T, binary, dir string, port int, seed string, extra ...string) *daemonProcess {
	t.Helper()
	args := []string{"--data-dir", dir, "--p2p-port", strconv.Itoa(port), "--p2p-local-only",
		"--p2p-listen-address", "127.0.0.1", "--min-free-disk-gib=0", "--db-cache-mib=4",
		"--log-level", "info", "--log-format", "json"}
	args = append(args, extra...)
	if seed != "" {
		args = append(args, "--p2p-bootstrap", seed)
	}
	p := &daemonProcess{cmd: exec.Command(binary, args...), lines: make(chan string, 64), done: make(chan struct{})}
	stderr, err := p.cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	cancel := make(chan struct{})
	go func() {
		defer close(p.done)
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			select {
			case p.lines <- scanner.Text():
			case <-cancel:
			}
		}
		if err := scanner.Err(); err != nil {
			p.cmd.Process.Kill()
			p.err = err
		}
		if err := p.cmd.Wait(); p.err == nil {
			p.err = err
		}
		close(p.lines)
	}()
	t.Cleanup(func() {
		close(cancel)
		p.cmd.Process.Kill()
		select {
		case <-p.done:
		case <-time.After(5 * time.Second):
			t.Error("daemon cleanup timed out")
		}
	})
	return p
}

func (p *daemonProcess) wait(t *testing.T, description string, match func(daemonEvent) bool) {
	t.Helper()
	timer := time.NewTimer(45 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
			t.Fatalf("pid %d timed out waiting for %s", p.cmd.Process.Pid, description)
		case line, ok := <-p.lines:
			if !ok {
				t.Fatalf("daemon exited before %s: %v", description, p.err)
			}
			var e daemonEvent
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				t.Fatal(err, line)
			}
			t.Log(p.cmd.Process.Pid, line)
			if e.Msg == "[daemon] Node started" {
				if e.Network != "testnet" || e.PeerID == "" || e.Height == nil || *e.Height != 0 ||
					len(e.ChainID) != 64 || len(e.Genesis) != 128 || e.Tip != e.Genesis {
					t.Fatal("invalid initial testnet diagnostics", line)
				}
				p.started = e
			}
			if e.Msg == "[p2p-service] Chain tip changed" {
				t.Fatal("unexpected chain change", line)
			}
			if match(e) {
				return
			}
		}
	}
}

func (p *daemonProcess) stop(t *testing.T) {
	t.Helper()
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	p.wait(t, "clean shutdown", func(e daemonEvent) bool { return e.Msg == "[daemon] Node closed" })
	select {
	case <-p.done:
		if p.err != nil {
			t.Fatal(p.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("daemon did not exit after shutdown")
	}
}

func (p *daemonProcess) synced(t *testing.T, peerID, transport string) {
	t.Helper()
	var connected, accepted, synced bool
	p.wait(t, "mutual synchronization", func(e daemonEvent) bool {
		switch e.Msg {
		case "[p2p-service] Transport connected":
			if e.PeerID != peerID || transport != "" && e.Transport != transport {
				t.Fatal("unexpected connection", e)
			}
			connected = true
		case "[p2p-service] Peer accepted":
			if e.PeerID != peerID {
				t.Fatal("unexpected peer", e)
			}
			accepted = true
		case "[p2p-service] State changed":
			synced = e.State == "Synced"
			if e.State == "Offline" {
				connected, accepted = false, false
			}
		}
		return connected && accepted && synced && p.started.PeerID != ""
	})
}

func TestTwoProcesses(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "galbend-testnet")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", "-tags", "testnet", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	t.Run("consensus", func(t *testing.T) {
		checkConsensusProcesses(t, binary)
	})
	for _, transport := range []string{"tcp", "quic-v1"} {
		t.Run(transport, func(t *testing.T) {
			dirA, dirB := t.TempDir(), t.TempDir()
			portA := localPort(t)
			a := startDaemon(t, binary, dirA, portA, "")
			started := func(e daemonEvent) bool { return e.Msg == "[daemon] Node started" }
			a.wait(t, "A startup", started)
			first := a.started
			endpoint := fmt.Sprintf("/ip4/127.0.0.1/tcp/%d", portA)
			if transport == "quic-v1" {
				endpoint = fmt.Sprintf("/ip4/127.0.0.1/udp/%d/quic-v1", portA)
			}
			if !slices.Contains(first.Addresses, endpoint) {
				t.Fatal("missing seed listener", first.Addresses)
			}
			seed := endpoint + "/p2p/" + first.PeerID
			portB := localPort(t)
			b := startDaemon(t, binary, dirB, portB, seed)
			b.synced(t, first.PeerID, transport)
			idB := b.started.PeerID
			if idB == first.PeerID || b.started.ChainID != first.ChainID || b.started.Genesis != first.Genesis {
				t.Fatal("invalid peer identities or different chains")
			}
			a.synced(t, idB, transport)
			b.stop(t)
			a.wait(t, "B disconnect", func(e daemonEvent) bool { return e.Msg == "[p2p-service] State changed" && e.State == "Offline" })

			// Remembered endpoints can use either transport after the first session.
			b = startDaemon(t, binary, dirB, portB, seed)
			b.synced(t, first.PeerID, "")
			if b.started.PeerID != idB || b.started.ChainID != first.ChainID || b.started.Tip != first.Tip {
				t.Fatal("B identity or chain changed")
			}
			a.synced(t, idB, "")
			b.stop(t)
			a.stop(t)

			a = startDaemon(t, binary, dirA, portA, "")
			b = startDaemon(t, binary, dirB, portB, seed)
			a.synced(t, idB, "")
			b.synced(t, first.PeerID, "")
			if a.started.PeerID != first.PeerID || b.started.PeerID != idB ||
				a.started.ChainID != first.ChainID || b.started.ChainID != first.ChainID ||
				a.started.Tip != first.Tip || b.started.Tip != first.Tip {
				t.Fatal("identity or chain changed after reopening")
			}
			b.stop(t)
			a.stop(t)
		})
	}
}

func checkConsensusProcesses(t *testing.T, binary string) {
	started := func(e daemonEvent) bool { return e.Msg == "[daemon] Node started" }
	standard := startDaemon(t, binary, t.TempDir(), localPort(t), "")
	standard.wait(t, "default network", started)
	original := standard.started
	standard.stop(t)

	start := func(dir string, port int, seed string) *daemonProcess {
		p := startDaemon(t, binary, dir, port, seed, "--test-base-difficulty=2", "--test-difficulty-growth-interval", "1",
			"--test-minimum-block-interval=2", "--test-asr-window=3", "--test-stake-activation-height=12", "--test-stake-lock-blocks=4",
			"--test-block-reconstruction-timeout-seconds=5", "--test-max-block-size=32768", "--test-max-transactions-per-block=8", "--test-max-recipients-per-transaction=2")
		p.wait(t, "testnet consensus", func(e daemonEvent) bool {
			return e.Msg == "[daemon] Testnet consensus" && e.BaseDifficulty == 2 && e.GrowthInterval == 1
		})
		p.wait(t, "testnet rules", func(e daemonEvent) bool {
			r := e.Rules
			return e.Msg == "[daemon] Testnet rules" && r != nil && r.MinimumBlockInterval == 2 && r.ASRWindow == 3 &&
				r.StakeActivationHeight == 12 && r.StakeLockBlocks == 4 && r.BlockReconstructionTimeoutSeconds == 5 &&
				r.MaxBlockSize == 32768 && r.MaxTransactionsPerBlock == 8 && r.MaxRecipientsPerTransaction == 2
		})
		return p
	}
	port := localPort(t)
	a := start(t.TempDir(), port, "")
	a.wait(t, "A startup", started)
	if a.started.Genesis != original.Genesis || a.started.ChainID != original.ChainID {
		t.Fatal("A changed network identity")
	}
	seed := fmt.Sprintf("/ip4/127.0.0.1/tcp/%d/p2p/%s", port, a.started.PeerID)
	dirB, portB := t.TempDir(), localPort(t)
	var idB string
	for i := range 2 {
		b := start(dirB, portB, seed)
		transport := "tcp"
		if i == 1 {
			transport = ""
		}
		b.synced(t, a.started.PeerID, transport)
		if b.started.Genesis != original.Genesis || b.started.ChainID != original.ChainID ||
			b.started.PeerID == a.started.PeerID || i == 1 && b.started.PeerID != idB {
			t.Fatal("B changed network or peer identity")
		}
		idB = b.started.PeerID
		a.synced(t, idB, transport)
		b.stop(t)
		a.wait(t, "B disconnect", func(e daemonEvent) bool { return e.Msg == "[p2p-service] State changed" && e.State == "Offline" })
	}
	a.stop(t)
}
