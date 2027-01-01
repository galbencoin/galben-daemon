package daemon

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"galben.org/node"
	"galben.org/rpc"
	"galben.org/wallet"
)

// Limits of a request. The ones that open, search or sign with a wallet can
// need several seconds.
const (
	rpcTimeout       = 3 * time.Second
	rpcWalletTimeout = 30 * time.Second
)

// readRPCConfiguration checks the paths and reads the credentials before the
// node starts.
func readRPCConfiguration(a arguments) (rpc.Credentials, error) {
	m := a.modes
	if err := rpc.ValidateSocket(m.rpcSocket); err != nil {
		return rpc.Credentials{}, err
	}
	paths := []string{m.rpcCredentialsFile}
	reserved := modeOptions{walletFile: m.rpcCredentialsFile}
	// A named pipe is not a file, and inspecting it would open a connection.
	if rpc.SocketIsFile {
		paths = append(paths, m.rpcSocket)
		reserved.walletPasswordFile = m.rpcSocket
	}
	if m.Wallet {
		paths = append(paths, m.walletFile, m.walletFile+".lock", m.walletPasswordFile)
	}
	if err := checkDistinctWalletFiles(paths); err != nil {
		return rpc.Credentials{}, err
	}
	if walletLogConflict(reserved, a.logs.LogFile) {
		return rpc.Credentials{}, errors.New("RPC paths conflict with logging")
	}
	raw, err := readWalletInput(m.rpcCredentialsFile, nil, 4096)
	if err != nil {
		return rpc.Credentials{}, err
	}
	defer clear(raw)
	return rpc.DecodeCredentials(raw)
}

// errRPCStopped is the cause of a shutdown after an RPC failure.
var errRPCStopped = errors.New("local RPC stopped unexpectedly")

// watchRPC cancels the daemon if the server stops by itself.
func watchRPC(ctx context.Context, done <-chan struct{}, cancel context.CancelCauseFunc) {
	select {
	case <-done:
		cancel(errRPCStopped)
	case <-ctx.Done():
	}
}

// startupView describes the opening of the node. Percent is nil while the total
// is unknown.
type startupView struct {
	Stage       string
	Done, Total uint64
	Percent     *float64
}

// statusResult is the result of status. Startup is nil once the node is open.
type statusResult struct {
	node.Diagnostics
	Startup *startupView
}

// miningStatusResult is the result of mining.status. Waiting is the reason why
// there is no job, and it is empty while the miner works. HashesPerSecond is the
// last speed, absent until it is known. Error is the code of a failure that ended
// the mining until the next start.
type miningStatusResult struct {
	Enabled         bool
	Waiting         string   `json:",omitempty"`
	HashesPerSecond *float64 `json:",omitempty"`
	Error           string   `json:",omitempty"`
}

// localService connects the RPC methods with the node and the wallets. It exists
// before the node, so that a client can follow the opening and stop it.
type localService struct {
	arguments arguments
	log       *slog.Logger
	startup   atomic.Pointer[startupView]
	running   atomic.Pointer[runningNode]
	waiting   atomic.Pointer[string]
	speed     atomic.Pointer[float64]
	failure   atomic.Pointer[string]
}

// runningNode contains what is available after the opening. The wallets are nil
// if the service is disabled.
type runningNode struct {
	node    *node.Node
	wallets *walletManager
}

// newLocalService returns a service whose node has not started to open.
func newLocalService(a arguments, logger *slog.Logger) *localService {
	s := &localService{arguments: a, log: logger}
	s.progress(node.StageOpeningStorage, 0, 0)
	return s
}

// progress publishes the advance of the opening.
func (s *localService) progress(stage string, done, total uint64) {
	v := &startupView{Stage: stage, Done: done, Total: total}
	if total != 0 {
		percent := 100 * float64(min(done, total)) / float64(total)
		v.Percent = &percent
	}
	s.startup.Store(v)
}

// open makes every method available.
func (s *localService) open(n *node.Node, wallets *walletManager) {
	s.running.Store(&runningNode{n, wallets})
}

// observeMining records why the miner waits, or an empty text if it works.
func (s *localService) observeMining(cause string) { s.waiting.Store(&cause) }

// observeSpeed records the last speed of the miner.
func (s *localService) observeSpeed(speed float64) { s.speed.Store(&speed) }

// failMining records that the mining has ended while the node continues.
func (s *localService) failMining(code string) { s.failure.Store(&code) }

// miningStatus describes the mining.
func (s *localService) miningStatus() miningStatusResult {
	result := miningStatusResult{Enabled: s.arguments.modes.Mining}
	if !result.Enabled {
		return result
	}
	if code := s.failure.Load(); code != nil {
		result.Error = *code
		return result
	}
	result.HashesPerSecond = s.speed.Load()
	if cause := s.waiting.Load(); cause != nil {
		result.Waiting = *cause
	}
	return result
}

// rpcRequestHandler answers the requests about a node that is already open, with
// a wallet that the daemon opened. A nil wallet disables its methods.
func rpcRequestHandler(a arguments, n *node.Node, w *wallet.Wallet) rpc.RequestHandler {
	logger := slog.New(slog.DiscardHandler)
	s := newLocalService(a, logger)
	var wallets *walletManager
	if w != nil {
		wallets = newWalletManager(a, n, logger)
		wallets.adopt(w)
	}
	s.open(n, wallets)
	return s.handle
}

// handle runs one request.
func (s *localService) handle(ctx context.Context, req rpc.Request) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := s.running.Load()
	if r == nil {
		if req.Method == rpc.MethodStatus {
			return s.starting(), nil
		}
		return nil, rpc.NewError(rpc.CodeStarting)
	}
	switch rpc.RequiredPermission(req.Method) {
	case rpc.Wallet, rpc.Spend:
		if err := rpc.ValidateParams(req.Method, req.Params); err != nil {
			return nil, err
		}
		if r.wallets == nil {
			if req.Method == rpc.MethodWalletStatus {
				return struct{ Enabled bool }{false}, nil
			}
			return nil, rpc.ErrUnavailable
		}
		return r.wallets.handle(ctx, req)
	}
	switch req.Method {
	case rpc.MethodMiningStatus:
		return s.miningStatus(), nil
	case rpc.MethodGenesisStatus:
		return genesisStatus(ctx, r.node)
	}
	d := r.node.Diagnostics()
	// Do not expose arbitrary dependency diagnostics.
	if d.MaintenanceError != "" {
		d.MaintenanceError = "maintenance error"
	}
	if d.Progress.Error != "" {
		d.Progress.Error = "synchronization error"
	}
	switch req.Method {
	case rpc.MethodStatus:
		return statusResult{Diagnostics: d}, nil
	case rpc.MethodPeers:
		return d.Peers, nil
	case rpc.MethodSync:
		return d.Progress, nil
	case rpc.MethodBlockchainInfo:
		return struct {
			Network, ChainID, Genesis, Tip string
			Height                         uint64
		}{d.Network, d.ChainID, d.Genesis, d.Tip, d.Height}, nil
	case rpc.MethodMempoolInfo:
		return d.Mempool, nil
	default:
		return nil, rpc.ErrUnavailable
	}
}

// starting is the status before the node has any data. Its state does not exist
// in the node, which cannot report anything yet.
func (s *localService) starting() statusResult {
	const state = "Starting"
	return statusResult{Startup: s.startup.Load(), Diagnostics: node.Diagnostics{
		Network: node.CompiledNetwork(), ProtocolVersion: node.ProtocolVersion, State: state,
		ListenAddresses: []string{}, Peers: []node.PeerInfo{},
		Progress: node.SyncProgress{State: state, Sources: []string{}},
		Storage:  node.StorageInfo{PruneGiB: s.arguments.config.PruneGiB},
	}}
}
