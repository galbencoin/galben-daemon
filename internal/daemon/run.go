// Package daemon provides command-line parsing and foreground lifecycle.
package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"galben.org/daemon/internal/logging"
	"galben.org/daemon/internal/oserr"
	"galben.org/node"
	"galben.org/rpc"
	"galben.org/wallet"
)

// Exit codes documented in the README.
const (
	ExitSuccess     = 0
	ExitOperational = 1
	ExitUsage       = 2
)

// effectiveConfig is the JSON output of --print-config. Private paths appear
// only as a boolean.
//
// RPCRevision increases with every extension of the RPC. RPCFile and WalletDir
// are the places that --rpc-auto uses, whether or not it is enabled.
type effectiveConfig struct {
	Version                   string
	Services                  services
	Network                   string
	ProtocolVersion           int
	RPCRevision               int
	RPCAuto                   bool
	RPCFile                   string
	WalletDir                 string
	StopOnStdinEOF            bool
	Config                    node.Config
	P2PBootstrap              []string
	P2PMDNS                   bool
	WalletFile                string
	WalletPasswordFileSet     bool
	WalletAction              string
	WalletOffline             bool
	RPCSocketSet              bool
	RPCCredentialsFileSet     bool
	WalletRecoveryFileSet     bool
	WalletAddressesFileSet    bool
	WalletUnlockSeconds       uint64
	WalletControlSignals      bool
	WalletAddressSet          bool
	WalletHistoryOffset       int
	WalletHistoryLimit        int
	WalletStakeRequestFileSet bool
	WalletStakeOutputFileSet  bool
	WalletStakePolicyFileSet  bool
	MinerPath, MiningAddress  string
	MinerBackend              string
	MinerDevice               string
	MinerThreads              uint64
	MiningAllowOffline        bool
	LogLevel, LogFormat       string
	TestnetConsensus          *node.TestnetConsensus `json:",omitempty"`
	TestnetRules              *node.TestnetRules     `json:",omitempty"`
	logging.Options
}

// buildVersion returns the version recorded by the Go toolchain.
func buildVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(devel)"
}

// Run handles informational actions without opening a node. A running node
// remains in the foreground until ctx is cancelled, then closes synchronously.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	defaults, err := node.DefaultConfig()
	if err != nil && !errors.Is(err, node.ErrDefaultDir) {
		logging.New(stderr, "warn", "text").With("component", "daemon").Error("[daemon] Configuration defaults failed")
		return ExitOperational
	}
	a, flags, err := parse(args, defaults, stderr)
	if err != nil {
		message, attrs := usageError(a, err)
		logging.New(stderr, "error", a.logFormat).With("component", "daemon").Error("[daemon] "+message, attrs...)
		return ExitUsage
	}
	diagnostic := logging.New(stderr, "error", a.logFormat).With("component", "daemon")
	// Informational actions end here without opening files.
	switch {
	case a.help:
		out := bufio.NewWriter(stdout)
		flags.SetOutput(out)
		flags.Usage()
		if err := out.Flush(); err != nil {
			diagnostic.Error("[daemon] Write help failed")
			return ExitOperational
		}
		return ExitSuccess
	case a.version:
		if _, err := fmt.Fprintf(stdout, "galbend %s network=%s protocol=%d\n", buildVersion(), node.CompiledNetwork(), node.ProtocolVersion); err != nil {
			diagnostic.Error("[daemon] Write version failed")
			return ExitOperational
		}
		return ExitSuccess
	case a.printConfig:
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(effectiveConfig{Version: buildVersion(), RPCRevision: rpc.Revision, RPCAuto: a.modes.rpcAuto, RPCFile: rpcFile(a.config), WalletDir: managedWalletDir(a), StopOnStdinEOF: a.modes.stopOnStdinEOF, Services: a.modes.services, Network: node.CompiledNetwork(), ProtocolVersion: node.ProtocolVersion, Config: a.config, P2PBootstrap: a.bootstrap, P2PMDNS: a.mdns, WalletFile: a.modes.walletFile, WalletPasswordFileSet: a.modes.walletPasswordFile != "", WalletAction: a.modes.walletAction, WalletOffline: a.modes.offline, RPCSocketSet: a.modes.rpcSocket != "", RPCCredentialsFileSet: a.modes.rpcCredentialsFile != "", WalletRecoveryFileSet: a.modes.walletRecoveryFile != "", WalletAddressesFileSet: a.modes.walletAddressesFile != "", WalletUnlockSeconds: a.modes.walletUnlockSeconds, WalletControlSignals: a.modes.walletControlSignals, WalletAddressSet: a.modes.walletAddress != "", WalletHistoryOffset: a.modes.walletHistoryOffset, WalletHistoryLimit: a.modes.walletHistoryLimit, WalletStakeRequestFileSet: a.modes.walletStakeRequestFile != "", WalletStakeOutputFileSet: a.modes.walletStakeOutputFile != "", WalletStakePolicyFileSet: a.modes.walletStakePolicyFile != "", MinerPath: a.modes.minerPath, MinerBackend: a.modes.minerBackend, MinerDevice: a.modes.minerDevice, MinerThreads: a.modes.minerThreads, MiningAddress: a.modes.miningAddress, MiningAllowOffline: a.modes.miningAllowOffline, LogLevel: a.logLevel, LogFormat: a.logFormat, Options: a.logs, TestnetConsensus: a.consensus, TestnetRules: a.rules}); err != nil {
			diagnostic.Error("[daemon] Write configuration failed")
			return ExitOperational
		}
		return ExitSuccess
	}
	if ctx.Err() != nil {
		if a.modes.Wallet && a.modes.walletAction != "open" {
			diagnostic.Error(walletCancellationMessage(a.modes))
			return ExitOperational
		}
		return ExitSuccess
	}
	// Check the paths before the logger creates or rotates any file.
	if a.config.DataDir != "" && nodeLogConflict(a.config.DataDir, a.logs.LogFile) {
		diagnostic.Error("[daemon] Log files must be outside node network directories", "field", "LogFile", "code", node.CodeInvalid)
		return ExitUsage
	}
	if a.modes.Wallet && walletLogConflict(a.modes, a.logs.LogFile) || a.modes.managesWallets() && insideDir(managedWalletDir(a), a.logs.LogFile) {
		diagnostic.Error("[daemon] Wallet files must not be log files or log archives", "field", "LogFile", "code", node.CodeInvalid)
		return ExitUsage
	}
	// Check the files of one-shot actions before starting the node, which is
	// slow.
	if a.modes.Wallet && a.modes.provisionsWallet() {
		if err := checkWalletProvisioning(a.modes); err != nil {
			diagnostic.Error("[daemon] Invalid wallet provisioning files", "reason", walletReason(err))
			return ExitOperational
		}
	}
	if a.modes.Wallet && a.modes.walletAction == "stake-authorize" {
		if err := checkWalletStakeFiles(a.modes); err != nil {
			diagnostic.Error("[daemon] Invalid stake authorization files", "reason", walletReason(err))
			return ExitOperational
		}
	}
	if a.modes.RPC && !a.modes.rpcAuto {
		a.rpcCredentials, err = readRPCConfiguration(a)
		if err != nil {
			diagnostic.Error("[daemon] Invalid RPC configuration", "code", failureCode(err, "invalid_rpc_configuration"))
			return ExitOperational
		}
	}
	var offlineNetwork wallet.Network
	if a.modes.offline {
		offlineNetwork, err = node.CompiledWalletNetwork()
		if err != nil {
			diagnostic.Error("[daemon] Offline wallet network or genesis is not configured")
			return ExitOperational
		}
	}
	logger, closeLogs, err := logging.Open(stderr, a.logLevel, a.logFormat, a.logs)
	if err != nil {
		diagnostic.Error("[daemon] Open log file failed", "reason", logging.FileReason(err), "code", failureCode(err, "log_file_unavailable"))
		return ExitOperational
	}
	defer closeLogs()
	// Offline actions never open a node.
	if a.modes.offline {
		return runOfflineWallet(ctx, a.modes, offlineNetwork, logger, stdout)
	}
	restore := logging.Dependencies(logger, a.logLevel)
	defer restore()
	if a.modes.Node {
		return runNode(ctx, a, logger, stdout)
	}
	return ExitUsage
}

// errNodeStopped is the cause of a shutdown that the node started by itself.
var errNodeStopped = errors.New("node stopped unexpectedly")

// These are variables so that tests can simulate a storage failure and a long
// opening.
var (
	nodeStopped = (*node.Node).Stopped
	openNode    = node.OpenWithOptions
)

// watchNode cancels the daemon if the node stops working.
func watchNode(ctx context.Context, stopped <-chan struct{}, cancel context.CancelCauseFunc) {
	select {
	case <-stopped:
		cancel(errNodeStopped)
	case <-ctx.Done():
	}
}

// runNode owns the node, the wallet, the RPC server and the miner. It closes
// them in reverse order of dependency.
func runNode(ctx context.Context, a arguments, logger *slog.Logger, stdout io.Writer) int {
	log := logger.With("component", "daemon")
	started := time.Now()
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	if a.modes.stopOnStdinEOF {
		survivePipe()
		watchStdin(func() { stop(nil) })
	}
	log.Info("[daemon] Starting node", "version", buildVersion(), "network", node.CompiledNetwork(), "protocol", node.ProtocolVersion)
	logSettings(log, a)
	if a.consensus != nil {
		log.Info("[daemon] Testnet consensus", "base_difficulty", a.consensus.BaseDifficulty, "difficulty_growth_interval", a.consensus.DifficultyGrowthInterval)
	}
	if a.rules != nil {
		log.Info("[daemon] Testnet rules", "rules", *a.rules)
	}
	// Wallet ownership requires closing it before the node ledger. Propagate
	// cancellation while opening the node, then let this owner close both.
	nodeCtx := ctx
	var stopStartup func() bool
	if a.modes.Wallet || a.modes.RPC {
		var cancel context.CancelFunc
		nodeCtx, cancel = context.WithCancel(context.WithoutCancel(ctx))
		defer cancel()
		stopStartup = context.AfterFunc(ctx, cancel)
		defer stopStartup()
	}
	service := newLocalService(a, logger)
	var server *rpcServer
	if a.modes.rpcAuto {
		// Open RPC before the node, so that a client can follow the opening and
		// stop it.
		var err error
		if server, err = openRPC(ctx, a, service, stop, logger); err != nil {
			return ExitOperational
		}
	}
	n, err := openNode(nodeCtx, a.config, node.Options{Logger: logger, Bootstrap: a.bootstrap, MDNS: a.mdns, Consensus: a.consensus, Rules: a.rules, Progress: service.progress})
	if stopStartup != nil {
		stopStartup()
	}
	if err != nil {
		// The reason of the failure must be the last error.
		closed := server == nil || closeRPC(server, log)
		if errors.Is(context.Cause(ctx), errRPCStopped) {
			log.Error("[daemon] Local RPC stopped unexpectedly", "code", "rpc_stopped")
			closed = false
		}
		if ctx.Err() != nil && onlyCancellation(err, nodeCtx.Err()) {
			if a.modes.Wallet && a.modes.walletAction != "open" {
				log.Error(walletCancellationMessage(a.modes))
				return ExitOperational
			}
			if !closed {
				return ExitOperational
			}
			return ExitSuccess
		}
		log.Error("[daemon] Open node failed", "reason", startupReason(err), "code", failureCode(err, "initialization_failed"))
		return ExitOperational
	}
	go watchNode(ctx, nodeStopped(n), stop)
	d := n.Diagnostics()
	startup := log
	if a.config.P2P.LocalOnly {
		startup = log.With("chain_id", d.ChainID, "genesis", d.Genesis, "tip", d.Tip)
	}
	startup.Info("[daemon] Node started", "network", d.Network, "peer_id", d.PeerID, "addresses", d.ListenAddresses, "height", d.Height, "state", d.State, "duration", time.Since(started).Round(time.Millisecond))
	code := ExitSuccess
	var localWallet *wallet.Wallet
	var wallets *walletManager
	var stopWalletSession func()
	walletCancelled := ctx.Err() != nil
	if a.modes.Wallet && a.modes.walletAction != "open" && walletCancelled {
		log.Error(walletCancellationMessage(a.modes))
		code = ExitOperational
	}
	if a.modes.Wallet && a.modes.walletAction == "open" {
		wallets = newWalletManager(a, n, logger)
	}
	// Open or create the wallet, and run its one-shot action if there is one. RPC
	// opens the managed ones later.
	if a.modes.Wallet && !a.modes.managesWallets() && !walletCancelled {
		if !a.modes.provisionsWallet() {
			localWallet, err = openLocalWallet(n, a.modes, logger)
		} else {
			var recoverySaved bool
			localWallet, recoverySaved, err = provisionLocalWallet(n, a.modes, logger)
			if recoverySaved {
				logger.With("component", "wallet").Info("[daemon] Recovery file published")
				if err != nil {
					log.Error("[daemon] Recovery file retained; wallet creation did not complete")
				}
			}
		}
		if err != nil {
			if !a.modes.provisionsWallet() {
				log.Error("[daemon] Open wallet failed", "reason", walletReason(err), "code", walletFailureCode(err))
			} else {
				log.Error("[daemon] Wallet provisioning failed", "reason", walletReason(err), "code", walletFailureCode(err))
			}
			code = ExitOperational
		} else {
			message := "[daemon] Wallet opened"
			switch a.modes.walletAction {
			case "create":
				message = "[daemon] Wallet created"
			case "restore":
				message = "[daemon] Wallet restored"
			case "create-watch-only":
				message = "[daemon] Watch-only wallet created"
			}
			walletLog := logger.With("component", "wallet")
			walletLog.Info(message, "mode", walletMode(localWallet.Mode()))
			switch a.modes.walletAction {
			case "open":
				// From here on, the manager closes the wallet.
				wallets.start(wallets.adopt(localWallet))
				stopWalletSession, err = startWalletSession(localWallet, a.modes, logger)
				if err != nil {
					log.Error("[daemon] Wallet session failed", "reason", walletReason(err))
					code = ExitOperational
				}
			case "balance", "history", "pending", "stake-authorize":
				backend, err := n.WalletBackend()
				if err == nil {
					if a.modes.walletAction == "stake-authorize" {
						var saved bool
						saved, err = authorizeWalletStake(ctx, localWallet, backend, a.modes)
						if saved {
							walletLog.Info("[daemon] Signed stake file published")
						}
					} else {
						err = queryWallet(ctx, localWallet, backend, a.modes, stdout)
					}
				}
				if err != nil {
					log.Error("[daemon] Wallet action failed", "reason", walletReason(err))
					code = ExitOperational
				} else {
					walletLog.Info("[daemon] Wallet action completed", "action", a.modes.walletAction)
				}
			case "inspect":
				if err := inspectWallet(localWallet, stdout); err != nil {
					log.Error("[daemon] Write wallet information failed")
					code = ExitOperational
				}
			}
		}
	}
	// Mining and RPC only start if everything before them worked. The signer goes
	// first, because RPC can authorize its stake deposits.
	var miner *node.Mining
	if code == ExitSuccess && a.modes.Mining && ctx.Err() == nil {
		miner, err = n.OpenMining(a.modes.miningAddress, a.modes.miningAllowOffline)
		if err != nil {
			log.Error("[daemon] Open block signer failed", "code", failureCode(err, "signer_unavailable"))
			code = ExitOperational
		} else if wallets != nil {
			wallets.mining.Store(miner)
		}
	}
	if code == ExitSuccess && ctx.Err() == nil {
		service.open(n, wallets)
		if a.modes.RPC && server == nil {
			if server, err = openRPC(ctx, a, service, stop, logger); err != nil {
				code = ExitOperational
			}
		}
	}
	if code == ExitSuccess && ctx.Err() == nil && (!a.modes.Wallet || a.modes.walletAction == "open") {
		log.Info("[daemon] Daemon ready", "wallet", a.modes.Wallet, "rpc", a.modes.RPC, "mining", a.modes.Mining, "duration", time.Since(started).Round(time.Millisecond))
	}
	if code == ExitSuccess && miner != nil && ctx.Err() == nil {
		// Mining runs in the foreground until the daemon stops.
		source := &stakingSource{nodeMiningSource: nodeMiningSource{miner}, wallets: wallets, service: service}
		if path, err := filepath.Abs(a.modes.minerPath); err != nil {
			log.Error("[daemon] Resolve miner executable failed", "code", "miner_unavailable")
			code = ExitOperational
		} else if err := runMining(ctx, source, path, a.modes.minerBackend, a.modes.minerThreads, a.modes.minerDevice, logger); err != nil {
			if a.modes.rpcAuto {
				// An interface is using the node and the wallet. It shows the
				// failure, and the rest continues until the shutdown. This is
				// not an ERROR, because the last one explains the exit.
				log.Warn("[daemon] Mining stopped after worker failures", "code", "miner_failed")
				if wallets != nil {
					wallets.endMining()
				}
				service.failMining("miner_failed")
				<-ctx.Done()
			} else {
				log.Error("[daemon] Mining stopped after worker failures", "code", "miner_failed")
				code = ExitOperational
			}
		}
	} else if code == ExitSuccess && !a.modes.Mining && (!a.modes.Wallet || a.modes.walletAction == "open") {
		// Without mining, wait for the shutdown.
		<-ctx.Done()
	}
	if errors.Is(context.Cause(ctx), errNodeStopped) {
		// A supervisor must see the failure and open the storage again.
		log.Error("[daemon] Node stopped after a storage failure", "code", "node_stopped")
		code = ExitOperational
	}
	log.Info("[daemon] Shutting down", "cause", shutdownCause(ctx, code), "uptime", time.Since(started).Round(time.Second))
	// Close RPC first, so that no request uses the wallet or the node.
	if server != nil {
		if errors.Is(context.Cause(ctx), errRPCStopped) {
			log.Error("[daemon] Local RPC stopped unexpectedly", "code", "rpc_stopped")
			code = ExitOperational
		}
		if !closeRPC(server, log) {
			code = ExitOperational
		}
	}
	// Then lock and close the wallet, which depends on the ledger of the
	// node.
	if stopWalletSession != nil {
		stopWalletSession()
	}
	if wallets != nil {
		if wallets.close() != nil {
			code = ExitOperational
		}
	} else if localWallet != nil {
		if err := localWallet.Close(); err != nil {
			log.Error("[daemon] Close wallet failed")
			code = ExitOperational
		} else {
			logger.With("component", "wallet").Info("[daemon] Wallet closed")
		}
	}
	log.Info("[daemon] Closing node")
	closing := time.Now()
	if err := n.Close(); err != nil {
		log.Error("[daemon] Close node failed", "code", failureCode(err, "close_failed"))
		return ExitOperational
	}
	log.Info("[daemon] Node closed", "duration", time.Since(closing).Round(time.Millisecond))
	return code
}

// openRPC starts the server and watches it.
func openRPC(ctx context.Context, a arguments, service *localService, stop context.CancelCauseFunc, logger *slog.Logger) (*rpcServer, error) {
	log := logger.With("component", "daemon")
	server, err := startRPC(a, service.handle, func() { stop(nil) }, logger)
	if err != nil {
		log.Error("[daemon] Start RPC failed", "code", failureCode(err, "rpc_unavailable"))
		return nil, err
	}
	log.Info("[daemon] Local RPC started")
	go watchRPC(ctx, server.Done(), stop)
	return server, nil
}

// closeRPC waits for the requests in progress. It reports whether the server
// closed without errors.
func closeRPC(server *rpcServer, log *slog.Logger) bool {
	if err := server.Close(); err != nil {
		log.Error("[daemon] Close RPC failed", "code", "rpc_close_failed")
		return false
	}
	log.Info("[daemon] Local RPC closed")
	return true
}

// logSettings records the limits that explain the behavior of a run. It leaves
// out paths, addresses and any other private option.
func logSettings(log *slog.Logger, a arguments) {
	c, p := a.config, a.config.P2P
	log.Debug("[daemon] Node settings", "prune_gib", c.PruneGiB, "min_free_disk_gib", c.MinFreeDiskGiB, "db_cache_mib", c.DBCacheMiB, "mempool_mib", c.MempoolMiB,
		"tx_index", c.TxIndex, "address_index", c.AddressIndex, "signature_workers", c.Validation.SignatureWorkers, "max_pending_blocks", c.Validation.MaxPendingBlocks)
	log.Debug("[daemon] P2P settings", "port", p.Port, "local_only", p.LocalOnly, "mdns", a.mdns, "seeds", len(a.bootstrap), "max_peers", p.MaxPeers, "max_inbound", p.MaxInbound,
		"max_outbound", p.MaxOutbound, "memory_mib", p.MemoryMiB, "mempool_sync", p.MempoolSync)
	log.Debug("[daemon] Service settings", "wallet", a.modes.Wallet, "rpc", a.modes.RPC, "mining", a.modes.Mining, "log_level", a.logLevel, "log_file", a.logs.LogFile != "")
}

// shutdownCause returns a stable category for the end of a run.
func shutdownCause(ctx context.Context, code int) string {
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, errNodeStopped):
		return "node_stopped"
	case errors.Is(cause, errRPCStopped):
		return "rpc_stopped"
	case cause != nil:
		return "requested"
	case code != ExitSuccess:
		return "failed"
	default:
		return "completed"
	}
}

// A cancelled startup is clean only if no independent cleanup error was joined.
func onlyCancellation(err, cause error) bool {
	if err == cause {
		return true
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		parts := joined.Unwrap()
		if len(parts) == 0 {
			return false
		}
		for _, part := range parts {
			if !onlyCancellation(part, cause) {
				return false
			}
		}
		return true
	}
	if inner := errors.Unwrap(err); inner != nil {
		return onlyCancellation(inner, cause)
	}
	return false
}

// Do not emit arbitrary errors: they may include supplied paths or secrets.
// startupReason returns a fixed description that is safe to log.
func startupReason(err error) string {
	switch {
	case oserr.AddressInUse(err):
		return "address already in use"
	case oserr.Permission(err):
		return "permission denied"
	case oserr.NoSpace(err):
		return "no space left on device"
	case errors.Is(err, node.ErrSpace):
		return node.ErrSpace.Error()
	}
	if strings.HasPrefix(err.Error(), "lock node directory ") {
		return "node directory lock failed"
	}
	switch err.Error() {
	case "P2P mDNS requires a usable multicast interface and a LAN listen address",
		"P2P mDNS could not start multicast discovery",
		"mainnet genesis block hash is not configured", "invalid mainnet genesis block hash length",
		"mainnet startup requires an approved genesis and calibrated difficulty":
		return err.Error()
	}
	return "node initialization failed"
}

// failureCode returns the stable code of a startup failure. A client reads it
// from the last error line, so the possible values are part of the contract in
// the README. The other failures use the given code.
func failureCode(err error, other string) string {
	var path *fs.PathError
	switch {
	case oserr.AddressInUse(err):
		return "address_in_use"
	case errors.Is(err, errDirectoryLocked):
		return "directory_locked"
	case strings.HasPrefix(err.Error(), "lock node directory ") && !errors.As(err, &path):
		// An error with a path comes from the creation of the lock file.
		return "directory_locked"
	case oserr.Permission(err):
		return "permission_denied"
	case oserr.NoSpace(err), errors.Is(err, node.ErrSpace):
		return "no_space"
	}
	return other
}

// walletFailureCode uses the codes of RPC for the errors that both have.
func walletFailureCode(err error) string {
	if code := walletErrorCode(err); code != rpc.CodeUnavailable {
		return code
	}
	return "wallet_unavailable"
}
