package daemon

import (
	"flag"
	"galben.org/node"
	"strconv"
)

type services struct {
	Node   bool
	Wallet bool
	Mining bool
	RPC    bool
}

type modeOptions struct {
	services
	offline            bool
	remoteNode         string
	walletFile         string
	walletPasswordFile string
	walletAction       string
	walletRecoveryFile string
	miningAddress      string
	minerPath          string
	minerBackend       string
	minerDevice        string
	minerThreads       uint64
	miningAllowOffline bool
	bootstrapOnly      bool
}

func (m *modeOptions) register(f *flag.FlagSet) {
	f.BoolVar(&m.Node, "node", true, "Run the full node (ledger and P2P)")
	f.BoolVar(&m.Wallet, "wallet", false, "Enable the local wallet")
	f.StringVar(&m.walletFile, "wallet-file", "", "Encrypted wallet file")
	f.StringVar(&m.walletPasswordFile, "wallet-password-file", "", "Private file containing the wallet password (raw bytes)")
	f.StringVar(&m.walletAction, "wallet-action", "open", "Local wallet action: open, create or restore")
	f.StringVar(&m.walletRecoveryFile, "wallet-recovery-file", "", "Private recovery phrase file (new for create, existing for restore)")
	f.BoolVar(&m.Mining, "mining", false, "Enable mining with a trusted local worker")
	f.BoolVar(&m.RPC, "rpc", false, "RPC service (unavailable)")
	f.BoolVar(&m.offline, "offline", false, "Offline wallet mode (unavailable)")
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

func (e modeError) Error() string { return string(e) }

func (m modeOptions) validate(f *flag.FlagSet) error {
	var walletOption, walletFileOption, recoveryOption, miningOption, nodeOption, deviceOption bool
	f.Visit(func(option *flag.Flag) {
		switch option.Name {
		case "offline", "remote-node":
			walletOption = true
		case "wallet-recovery-file":
			walletFileOption, recoveryOption = true, true
		case "wallet-file", "wallet-password-file", "wallet-action":
			walletFileOption = true
		case "miner-device":
			miningOption, deviceOption = true, true
		case "mining-address", "miner-path", "mining-allow-offline", "mining-refresh-seconds", "miner-backend", "miner-threads":
			miningOption = true
		case "help", "h", "version", "print-config", "node", "wallet", "mining", "rpc", "bootstrap-only",
			"data-dir", "log-level", "log-format", "log-components", "log-file", "log-max-size-mib", "log-max-files":
			// Shared options do not require a node.
		default:
			nodeOption = true
		}
	})
	_, deviceErr := strconv.ParseUint(m.minerDevice, 10, 32)
	for _, c := range m.minerDevice {
		if c < '0' || c > '9' {
			deviceErr = modeError("Invalid GPU device index")
		}
	}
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
	case m.Wallet && !m.Node:
		return modeError("Wallet service is unavailable without a local node")
	case m.Wallet && (m.walletFile == "" || m.walletPasswordFile == ""):
		return modeError("Local wallet requires --wallet-file and --wallet-password-file")
	case m.Wallet && m.walletAction != "open" && m.walletAction != "create" && m.walletAction != "restore":
		return modeError("Wallet action must be open, create or restore")
	case recoveryOption && m.walletAction == "open":
		return modeError("Recovery file requires wallet action create or restore")
	case m.Wallet && m.walletAction != "open" && m.walletRecoveryFile == "":
		return modeError("Wallet creation and restoration require --wallet-recovery-file")
	case m.Wallet && m.walletAction != "open" && m.Mining:
		return modeError("Wallet creation and restoration cannot run with mining")
	case m.RPC:
		return modeError("RPC service is unavailable")
	case m.Mining && node.ValidateMiningAddress(m.miningAddress) != nil:
		return modeError("Mining requires a valid --mining-address")
	case m.Mining && m.minerBackend != "auto" && m.minerBackend != "cpu" && m.minerBackend != "gpu":
		return modeError("Mining backend must be auto, cpu or gpu")
	case deviceOption && (deviceErr != nil || m.minerBackend == "cpu"):
		return modeError("GPU device requires auto or gpu and a nonnegative uint32 index")
	case m.Mining && m.minerThreads > 256:
		return modeError("Mining threads must be between 0 and 256")
	case m.Mining && m.minerPath == "":
		return modeError("Mining requires --miner-path")
	}
	return nil
}
