package daemon

import (
	"flag"
	"fmt"
	"io"

	"galben.org/daemon/internal/logging"
	"galben.org/node"
	"galben.org/rpc"
)

// arguments is the result of parsing the command line.
type arguments struct {
	modes                      modeOptions
	rpcCredentials             rpc.Credentials
	config                     node.Config
	bootstrap                  []string
	mdns                       bool
	consensus                  *node.TestnetConsensus
	rules                      *node.TestnetRules
	logLevel, logFormat        string
	logs                       logging.Options
	help, version, printConfig bool
}

// parse reads and validates the command line. It returns the flag set too,
// which prints the help text.
func parse(args []string, defaults node.Config, stderr io.Writer) (arguments, *flag.FlagSet, error) {
	a := arguments{config: defaults, logLevel: "warn", logFormat: "text", logs: logging.Options{LogMaxSizeMiB: 100, LogMaxFiles: 5}}
	f := flag.NewFlagSet("galbend", flag.ContinueOnError)
	// The flag package would print the arguments in its errors, so silence it
	// while parsing.
	f.SetOutput(io.Discard)
	defer f.SetOutput(stderr)
	f.Usage = func() {
		fmt.Fprintf(f.Output(), "Usage: galbend [options]\n\nCompiled network: %s; protocol: %d\n\nOptions:\n", node.CompiledNetwork(), node.ProtocolVersion)
		f.PrintDefaults()
	}
	a.modes.register(f)
	f.BoolVar(&a.help, "help", false, "Show command-line help")
	f.BoolVar(&a.help, "h", false, "Show command-line help")
	f.BoolVar(&a.version, "version", false, "Show build, network and protocol version")
	f.BoolVar(&a.printConfig, "print-config", false, "Print effective configuration as JSON without starting the node")

	f.StringVar(&a.logLevel, "log-level", a.logLevel, "Diagnostic level: error, warn, info, debug or trace")
	f.StringVar(&a.logFormat, "log-format", a.logFormat, "Diagnostic format: text or json")
	f.StringVar(&a.logs.LogComponents, "log-components", "", "Comma-separated components: daemon,node,p2p,discovery,sync,storage,ledger,validation,mempool,gossip,p2p-dependency,mining,wallet,rpc (empty selects all)")
	f.StringVar(&a.logs.LogFile, "log-file", "", "Also write diagnostics to this file (disabled by default)")
	f.Int64Var(&a.logs.LogMaxSizeMiB, "log-max-size-mib", a.logs.LogMaxSizeMiB, "Maximum log file size in MiB")
	f.IntVar(&a.logs.LogMaxFiles, "log-max-files", a.logs.LogMaxFiles, "Maximum log files including the active file")

	// Only testnet builds add options here.
	if err := registerConsensus(f, &a); err != nil {
		return a, f, err
	}

	c := &a.config
	f.StringVar(&c.DataDir, "data-dir", c.DataDir, "Base data directory")
	f.Uint64Var(&c.PruneGiB, "prune-gib", c.PruneGiB, "Historical storage budget in GiB (0 or at least 5)")
	f.Uint64Var(&c.MinFreeDiskGiB, "min-free-disk-gib", c.MinFreeDiskGiB, "Minimum free disk space in GiB (0 disables the check)")
	f.Uint64Var(&c.DBCacheMiB, "db-cache-mib", c.DBCacheMiB, "Database cache in MiB")
	f.BoolVar(&c.TxIndex, "tx-index", c.TxIndex, "Enable transaction index")
	f.BoolVar(&c.AddressIndex, "address-index", c.AddressIndex, "Enable address index")
	f.Uint64Var(&c.MiningRefreshSeconds, "mining-refresh-seconds", c.MiningRefreshSeconds, "Minimum interval for mining candidate refresh on mempool updates")
	f.Uint64Var(&c.MempoolMiB, "mempool-mib", c.MempoolMiB, "Mempool memory budget in MiB")
	f.IntVar(&c.Validation.MaxConcurrentBlockValidations, "max-concurrent-validations", c.Validation.MaxConcurrentBlockValidations, "Concurrent block validations")
	f.IntVar(&c.Validation.MaxPendingBlocks, "max-pending-blocks", c.Validation.MaxPendingBlocks, "Pending blocks")
	f.Uint64Var(&c.Validation.MaxPendingMemoryMiB, "max-pending-memory-mib", c.Validation.MaxPendingMemoryMiB, "Pending block memory budget in MiB")
	f.IntVar(&c.Validation.SignatureWorkers, "signature-workers", c.Validation.SignatureWorkers, "Signature workers (0 selects automatically)")

	p := &c.P2P
	f.StringVar(&p.ListenAddress, "p2p-listen-address", p.ListenAddress, "IPv4 or IPv6 listen address (empty selects both families)")
	f.BoolVar(&p.LocalOnly, "p2p-local-only", p.LocalOnly, "Restrict listening and peer connections to loopback (testnet only)")
	f.BoolVar(&a.mdns, "p2p-mdns", false, "Enable LAN multicast DNS discovery (testnet only, incompatible with local-only)")
	f.Func("p2p-bootstrap", "Seed multiaddress with peer ID (repeatable, testnet only)", func(value string) error {
		a.bootstrap = append(a.bootstrap, value)
		return nil
	})
	f.IntVar(&p.Port, "p2p-port", p.Port, "P2P TCP and UDP port")
	f.IntVar(&p.MemoryMiB, "p2p-memory-mib", p.MemoryMiB, "P2P memory budget in MiB including full block buffers, snapshots and decoded data")
	f.IntVar(&p.UploadMiBPerSecond, "p2p-upload-mib-per-second", p.UploadMiBPerSecond, "Upload limit in MiB/s for direct requests and responses only, excluding gossip, DHT and ping (0 disables the limit)")
	f.IntVar(&p.DownloadMiBPerSecond, "p2p-download-mib-per-second", p.DownloadMiBPerSecond, "Download limit in MiB/s for direct requests and responses only, excluding gossip, DHT and ping (0 disables the limit)")
	f.IntVar(&p.MaxPeers, "p2p-max-peers", p.MaxPeers, "Total peer limit")
	f.IntVar(&p.MaxInbound, "p2p-max-inbound", p.MaxInbound, "Inbound peer limit")
	f.IntVar(&p.MaxOutbound, "p2p-max-outbound", p.MaxOutbound, "Outbound peer limit")
	f.IntVar(&p.MinOutbound, "p2p-min-outbound", p.MinOutbound, "Minimum outbound peer target")
	f.IntVar(&p.MaxPeersPerIP, "p2p-max-peers-per-ip", p.MaxPeersPerIP, "Peer limit per IP")
	f.IntVar(&p.MaxOutboundPeersPerIPv4Subnet, "p2p-max-outbound-peers-per-ipv4-subnet", p.MaxOutboundPeersPerIPv4Subnet, "Outbound peer limit per IPv4 subnet")
	f.IntVar(&p.MaxOutboundPeersPerIPv6Subnet, "p2p-max-outbound-peers-per-ipv6-subnet", p.MaxOutboundPeersPerIPv6Subnet, "Outbound peer limit per IPv6 subnet")
	f.IntVar(&p.MaxKnownPeers, "p2p-max-known-peers", p.MaxKnownPeers, "Known peer limit")
	f.IntVar(&p.MaxSyncPeers, "p2p-max-sync-peers", p.MaxSyncPeers, "Synchronization sources")
	f.IntVar(&p.MaxConcurrentBlockDownloads, "p2p-max-concurrent-block-downloads", p.MaxConcurrentBlockDownloads, "Concurrent block downloads")
	f.IntVar(&p.MaxPendingHeaders, "p2p-max-pending-headers", p.MaxPendingHeaders, "Pending headers")
	f.IntVar(&p.MaxRequestRetries, "p2p-max-request-retries", p.MaxRequestRetries, "Request retries")
	f.IntVar(&p.HeadersTimeoutSeconds, "p2p-headers-timeout-seconds", p.HeadersTimeoutSeconds, "Header request timeout in seconds")
	f.IntVar(&p.BlockDownloadIdleTimeoutSeconds, "p2p-block-download-idle-timeout-seconds", p.BlockDownloadIdleTimeoutSeconds, "Full block progress window in seconds (8 KiB/s download, per-chunk write timeout)")
	f.IntVar(&p.BlockDownloadTimeoutSeconds, "p2p-block-download-timeout-seconds", p.BlockDownloadTimeoutSeconds, "Block download timeout in seconds")
	f.BoolVar(&p.MempoolSync, "p2p-mempool-sync", p.MempoolSync, "Enable mempool synchronization")
	f.IntVar(&p.MempoolSyncPeers, "p2p-mempool-sync-peers", p.MempoolSyncPeers, "Mempool synchronization peers")
	f.IntVar(&p.MempoolSyncIntervalSeconds, "p2p-mempool-sync-interval-seconds", p.MempoolSyncIntervalSeconds, "Mempool synchronization interval in seconds")
	f.IntVar(&p.MaxConcurrentTxRequests, "p2p-max-concurrent-tx-requests", p.MaxConcurrentTxRequests, "Concurrent transaction requests")
	f.IntVar(&p.TransactionTimeoutSeconds, "p2p-transaction-timeout-seconds", p.TransactionTimeoutSeconds, "Transaction request timeout in seconds")

	if err := f.Parse(args); err != nil {
		return a, f, flagError(f, &a, err)
	}
	if f.NArg() != 0 {
		return a, f, fmt.Errorf("unexpected argument %q", f.Arg(0))
	}
	if a.help && (a.version || a.printConfig) || a.version && a.printConfig {
		return a, f, fmt.Errorf("help, version and print-config are mutually exclusive")
	}
	if a.modes.rpcAuto {
		a.modes.RPC = true
	}
	if err := a.modes.validate(f); err != nil {
		return a, f, err
	}
	if a.modes.managesWallets() {
		// A wallet needs both indexes for its history. Respect an explicit choice.
		chosen := make(map[string]bool)
		f.Visit(func(option *flag.Flag) { chosen[option.Name] = true })
		a.config.TxIndex = a.config.TxIndex || !chosen["tx-index"]
		a.config.AddressIndex = a.config.AddressIndex || !chosen["address-index"]
	}
	if a.modes.Node && a.modes.Wallet && a.modes.requiresWalletIndexes() && (!a.config.TxIndex || !a.config.AddressIndex) {
		return a, f, modeError("Wallet synchronization requires --tx-index and --address-index")
	}
	if a.modes.miningAllowOffline && (node.CompiledNetwork() != "testnet" || !a.config.P2P.LocalOnly) {
		return a, f, modeError("Offline genesis mining requires isolated testnet")
	}
	// Node settings are only validated if a node will run.
	if a.modes.Node {
		checked := a.config
		if checked.DataDir == "" {
			if !a.help && !a.version {
				return a, f, invalidSetting("DataDir", node.CodeRequired, "", "Data directory required: set --data-dir")
			}
			// Informational actions do not use the directory.
			checked.DataDir = "."
		}
		if err := checked.Validate(); err != nil {
			return a, f, fmt.Errorf("invalid configuration: %w", err)
		}
		seeds, err := node.NormalizeBootstrap(a.config.P2P, a.bootstrap)
		if err != nil {
			return a, f, err
		}
		a.bootstrap = seeds
		if err := node.ValidateMDNS(a.config.P2P, a.mdns); err != nil {
			return a, f, err
		}
	}
	if err := logging.Validate(a.logLevel, a.logFormat); err != nil {
		return a, f, err
	}
	if a.consensus != nil {
		if err := a.consensus.Validate(); err != nil {
			return a, f, err
		}
	}
	if a.rules != nil {
		if err := a.rules.Validate(); err != nil {
			return a, f, err
		}
	}
	return a, f, a.logs.Validate()
}
