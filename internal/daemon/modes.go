package daemon

import (
	"flag"
	"fmt"
	"galben.org/node"
	"galben.org/rpc"
	"strconv"
)

// services selects the parts of the daemon that run.
type services struct {
	Node   bool
	Wallet bool
	Mining bool
	RPC    bool
}

// modeOptions contains the options that do not belong to the node itself:
// services, wallet, RPC and mining.
type modeOptions struct {
	services
	offline                bool
	remoteNode             string
	rpcSocket              string
	rpcCredentialsFile     string
	rpcAuto                bool
	stopOnStdinEOF         bool
	walletDir              string
	walletFile             string
	walletPasswordFile     string
	walletAction           string
	walletRecoveryFile     string
	walletAddressesFile    string
	walletUnlockSeconds    uint64
	walletControlSignals   bool
	walletAddress          string
	walletHistoryOffset    int
	walletHistoryLimit     int
	walletStakeRequestFile string
	walletStakeOutputFile  string
	walletStakePolicyFile  string
	miningAddress          string
	minerPath              string
	minerBackend           string
	minerDevice            string
	minerThreads           uint64
	miningAllowOffline     bool
	bootstrapOnly          bool
}

// register defines the flags of these options with their defaults.
func (m *modeOptions) register(f *flag.FlagSet) {
	f.BoolVar(&m.Node, "node", true, "Run the full node (ledger and P2P)")
	f.BoolVar(&m.Wallet, "wallet", false, "Enable the local wallet")
	f.StringVar(&m.walletFile, "wallet-file", "", "Encrypted wallet file")
	f.StringVar(&m.walletPasswordFile, "wallet-password-file", "", "Private file containing the wallet password (raw bytes)")
	f.StringVar(&m.walletAction, "wallet-action", "open", "Local wallet action: open, create, restore, create-watch-only, inspect, balance, history, pending, stake-authorize or new-address")
	f.StringVar(&m.walletRecoveryFile, "wallet-recovery-file", "", "Private recovery phrase file (new for create, existing for restore)")
	f.StringVar(&m.walletAddressesFile, "wallet-addresses-file", "", "Private list of public addresses for create-watch-only")
	f.Uint64Var(&m.walletUnlockSeconds, "wallet-unlock-seconds", 0, "Unlock on open for 1-3600 seconds (0 stays locked)")
	f.BoolVar(&m.walletControlSignals, "wallet-control-signals", false, "Enable local lock and authenticated temporary unlock requests (SIGUSR1 and SIGUSR2, or named events on Windows)")
	f.StringVar(&m.walletAddress, "wallet-address", "", "Owned address for balance (empty means all)")
	f.IntVar(&m.walletHistoryOffset, "wallet-history-offset", 0, "History or pending page offset")
	f.IntVar(&m.walletHistoryLimit, "wallet-history-limit", rpc.DefaultPageLimit, fmt.Sprintf("History or pending page size (1-%d)", rpc.MaxPageLimit))
	f.StringVar(&m.walletStakeRequestFile, "wallet-stake-request-file", "", "Private stake authorization request JSON")
	f.StringVar(&m.walletStakeOutputFile, "wallet-stake-output-file", "", "New private signed stake transaction file")
	f.StringVar(&m.walletStakePolicyFile, "wallet-stake-policy-file", "", "Optional private staking-only policy JSON")
	f.BoolVar(&m.Mining, "mining", false, "Enable mining with a trusted local worker")
	f.BoolVar(&m.RPC, "rpc", false, "Enable local RPC service")
	f.StringVar(&m.rpcSocket, "rpc-socket", "", "Absolute Unix socket path in a private directory, or named pipe on Windows")
	f.StringVar(&m.rpcCredentialsFile, "rpc-credentials-file", "", "Private JSON RPC credentials file")
	f.BoolVar(&m.rpcAuto, "rpc-auto", false, "Enable local RPC with a socket, credentials and connection file managed by the daemon")
	f.BoolVar(&m.stopOnStdinEOF, "stop-on-stdin-eof", false, "Shut down when the standard input closes")
	f.StringVar(&m.walletDir, "wallet-dir", "", "Directory of the wallets managed by RPC (empty selects the one inside the network data directory)")
	f.BoolVar(&m.offline, "offline", false, "Offline one-shot wallet operations")
	f.StringVar(&m.remoteNode, "remote-node", "", "Remote wallet endpoint (unavailable)")
	f.StringVar(&m.miningAddress, "mining-address", "", "Canonical Galben mining payout address")
	f.StringVar(&m.minerPath, "miner-path", "", "Path to the trusted mining executable (required when mining)")
	f.StringVar(&m.minerBackend, "miner-backend", "auto", "Mining backend: auto, cpu or gpu")
	f.StringVar(&m.minerDevice, "miner-device", "", "Zero-based OpenCL GPU device index (auto requires this GPU when specified)")
	f.Uint64Var(&m.minerThreads, "miner-threads", 0, "CPU threads (0 selects available parallelism, maximum 256)")
	f.BoolVar(&m.miningAllowOffline, "mining-allow-offline", false, "Allow the first block without peers in isolated testnet")
	f.BoolVar(&m.bootstrapOnly, "bootstrap-only", false, "Dedicated discovery belongs to the separate bootstrap project")
}

// Only fixed diagnostics may reach the log. Arguments can contain credentials.
type modeError string

// Error returns the fixed text of the diagnostic.
func (e modeError) Error() string { return string(e) }

// validate checks that the options form a supported combination. It only
// reads the arguments, without opening files.
func (m modeOptions) validate(f *flag.FlagSet) error {
	// Record which groups of options the user has written explicitly.
	var addressQuery, historyQuery, stakeOption, rpcOption bool
	var walletOption, walletFileOption, recoveryOption, addressesOption, controlOption, miningOption, nodeOption, deviceOption bool
	var walletDirOption bool
	f.Visit(func(option *flag.Flag) {
		switch option.Name {
		case "rpc-socket", "rpc-credentials-file":
			rpcOption = true
		case "wallet-dir":
			walletDirOption = true
		case "offline", "remote-node":
			walletOption = true
		case "wallet-recovery-file":
			walletFileOption, recoveryOption = true, true
		case "wallet-addresses-file":
			walletFileOption, addressesOption = true, true
		case "wallet-unlock-seconds", "wallet-control-signals":
			walletFileOption, controlOption = true, true
		case "wallet-address":
			walletFileOption, addressQuery = true, true
		case "wallet-history-offset", "wallet-history-limit":
			walletFileOption, historyQuery = true, true
		case "wallet-stake-request-file", "wallet-stake-output-file", "wallet-stake-policy-file":
			walletFileOption, stakeOption = true, true
		case "wallet-file", "wallet-password-file", "wallet-action":
			walletFileOption = true
		case "miner-device":
			miningOption, deviceOption = true, true
		case "mining-address", "miner-path", "mining-allow-offline", "mining-refresh-seconds", "miner-backend", "miner-threads":
			miningOption = true
		case "help", "h", "version", "print-config", "node", "wallet", "mining", "rpc", "bootstrap-only", "rpc-auto", "stop-on-stdin-eof",
			"data-dir", "log-level", "log-format", "log-components", "log-file", "log-max-size-mib", "log-max-files":
			// Shared options do not require a node.
		default:
			nodeOption = true
		}
	})
	// ParseUint accepts a sign or an underscore in some cases, so check that
	// every character is a digit.
	_, deviceErr := strconv.ParseUint(m.minerDevice, 10, 32)
	for _, c := range m.minerDevice {
		if c < '0' || c > '9' {
			deviceErr = modeError("Invalid GPU device index")
		}
	}
	// The order matters: the first case that applies gives the message.
	switch {
	case m.bootstrapOnly:
		return modeError("Dedicated discovery belongs to the separate bootstrap project")
	case m.offline && m.remoteNode != "":
		return modeError("--offline and --remote-node are mutually exclusive")
	case walletOption && !m.Wallet:
		return modeError("--offline and --remote-node require --wallet")
	case walletFileOption && !m.Wallet:
		return modeError("Wallet file options require --wallet")
	case miningOption && !m.Mining:
		return modeError("A mining option requires --mining")
	case m.Mining && !m.Node:
		return modeError("Mining requires a local node as job provider")
	case !m.Node && nodeOption:
		return modeError("Node options require --node")
	case !m.Node && !m.Wallet && !m.Mining && !m.RPC:
		return modeError("At least one service must be enabled")
	case m.Node && (m.offline || m.remoteNode != ""):
		return modeError("Offline and remote wallet modes require --node=false")
	case m.Wallet && !m.Node && !m.offline && m.remoteNode == "":
		return modeError("A wallet without a local node requires --offline or --remote-node")
	case m.Wallet && !m.Node && !m.offline:
		return modeError("Wallet service is unavailable without a local node")
	case walletDirOption && !m.managesWallets():
		return modeError("--wallet-dir requires --wallet and --rpc-auto without --wallet-file")
	case m.managesWallets() && controlOption:
		return modeError("Wallet session options require --wallet-file; managed wallets are unlocked by RPC")
	case m.Wallet && !m.managesWallets() && (m.walletFile == "" || m.walletPasswordFile == ""):
		return modeError("Local wallet requires --wallet-file and --wallet-password-file")
	case m.Wallet && m.walletAction != "open" && m.walletAction != "inspect" && !m.provisionsWallet() && !m.requiresWalletIndexes() && m.walletAction != "new-address":
		return modeError("Wallet action must be open, create, restore, create-watch-only, inspect, balance, history, pending, stake-authorize or new-address")
	case m.offline && !m.offlineWalletAction():
		return modeError("Offline wallet requires a supported one-shot action; live balance, pending and stake require a local node")
	case m.walletAction == "new-address" && !m.offline:
		return modeError("Wallet action new-address requires --node=false --wallet --offline")
	case addressQuery && m.walletAction != "balance":
		return modeError("Wallet address requires wallet action balance")
	case historyQuery && m.walletAction != "history" && m.walletAction != "pending":
		return modeError("Wallet pagination requires wallet action history or pending")
	case m.walletHistoryOffset < 0 || m.walletHistoryLimit < 1 || m.walletHistoryLimit > rpc.MaxPageLimit:
		return modeError(fmt.Sprintf("Wallet page offset must be nonnegative and limit must be between 1 and %d", rpc.MaxPageLimit))
	case stakeOption && m.walletAction != "stake-authorize":
		return modeError("Stake files require wallet action stake-authorize")
	case m.Wallet && m.walletAction == "stake-authorize" && (m.walletStakeRequestFile == "" || m.walletStakeOutputFile == ""):
		return modeError("Stake authorization requires request and output files")
	case recoveryOption && m.walletAction != "create" && m.walletAction != "restore":
		return modeError("Recovery file requires wallet action create or restore")
	case m.Wallet && (m.walletAction == "create" || m.walletAction == "restore") && m.walletRecoveryFile == "":
		return modeError("Wallet creation and restoration require --wallet-recovery-file")
	case addressesOption && m.walletAction != "create-watch-only":
		return modeError("Address file requires wallet action create-watch-only")
	case m.Wallet && m.walletAction == "create-watch-only" && m.walletAddressesFile == "":
		return modeError("Watch-only creation requires --wallet-addresses-file")
	case controlOption && m.walletAction != "open":
		return modeError("Wallet session controls require wallet action open")
	case m.walletUnlockSeconds > maxWalletUnlockSeconds:
		return invalidSetting("WalletUnlockSeconds", node.CodeOutOfRange, "0-3600", "Wallet unlock seconds must be between 0 and 3600")
	case m.walletControlSignals && !walletSignalsSupported:
		return modeError("Wallet control signals are unavailable on this platform")
	case m.Wallet && m.walletAction != "open" && m.Mining:
		return modeError("Wallet one-shot actions cannot run with mining")
	case rpcOption && m.rpcAuto:
		return modeError("--rpc-auto manages its own socket and credentials")
	case m.stopOnStdinEOF && !m.Node:
		return modeError("--stop-on-stdin-eof requires a local node")
	case rpcOption && !m.RPC:
		return modeError("RPC options require --rpc")
	case m.RPC && !m.Node:
		return modeError("RPC requires a local node")
	case m.RPC && m.Wallet && m.walletAction != "open":
		return modeError("RPC cannot run with a wallet one-shot action")
	case m.RPC && !m.rpcAuto && (m.rpcSocket == "" || m.rpcCredentialsFile == ""):
		return modeError("RPC requires --rpc-socket and --rpc-credentials-file")
	case m.Mining && node.ValidateMiningAddress(m.miningAddress) != nil:
		return invalidSetting("MiningAddress", node.CodeInvalid, "", "Mining requires a valid --mining-address")
	case m.Mining && m.minerBackend != "auto" && m.minerBackend != "cpu" && m.minerBackend != "gpu":
		return invalidSetting("MinerBackend", node.CodeInvalid, "", "Mining backend must be auto, cpu or gpu")
	case deviceOption && (deviceErr != nil || m.minerBackend == "cpu"):
		return invalidSetting("MinerDevice", node.CodeInvalid, "", "GPU device requires auto or gpu and a nonnegative uint32 index")
	case m.Mining && m.minerThreads > 256:
		return invalidSetting("MinerThreads", node.CodeOutOfRange, "0-256", "Mining threads must be between 0 and 256")
	case m.Mining && m.minerPath == "":
		return invalidSetting("MinerPath", node.CodeRequired, "", "Mining requires --miner-path")
	}
	return nil
}

// managesWallets reports whether RPC creates, opens and closes the wallets,
// instead of using a single file chosen on the command line.
func (m modeOptions) managesWallets() bool {
	return m.Wallet && m.rpcAuto && m.walletFile == "" && m.walletPasswordFile == ""
}

// provisionsWallet reports whether the action creates a wallet file.
func (m modeOptions) provisionsWallet() bool {
	return m.walletAction == "create" || m.walletAction == "restore" || m.walletAction == "create-watch-only"
}

// requiresWalletIndexes reports whether the action reads the chain history.
func (m modeOptions) requiresWalletIndexes() bool {
	return m.walletAction == "balance" || m.walletAction == "history" || m.walletAction == "pending" || m.walletAction == "stake-authorize"
}

// offlineWalletAction reports whether the action works without a node.
func (m modeOptions) offlineWalletAction() bool {
	return m.provisionsWallet() || m.walletAction == "inspect" || m.walletAction == "history" || m.walletAction == "new-address"
}
