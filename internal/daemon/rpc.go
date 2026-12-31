package daemon

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"galben.org/node"
	api "galben.org/node/walletapi"
	"galben.org/rpc"
	"galben.org/wallet"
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

// startRPC starts the server with the operations of this daemon.
func startRPC(a arguments, n *node.Node, w *wallet.Wallet, stop func(), logger *slog.Logger) (*rpc.Server, error) {
	timeout := 3 * time.Second
	if w != nil {
		// Chain-dependent wallet requests synchronize the full history.
		timeout = 15 * time.Second
	}
	return rpc.Start(rpc.Config{
		Socket: a.modes.rpcSocket, Credentials: a.rpcCredentials, Timeout: timeout, Stop: stop,
		RequestHandler: rpcRequestHandler(a, n, w), Logger: logger,
	})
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

// rpcRequestHandler connects the RPC methods with the node and the wallet. It
// is the adapter between both libraries.
func rpcRequestHandler(a arguments, n *node.Node, w *wallet.Wallet) rpc.RequestHandler {
	// Hold the same gate across sync, reading, converting and checking the
	// tip. Waiting RPCs can cancel; Close joins the active request before
	// the daemon closes the wallet or ledger.
	walletCalls := make(chan struct{}, 1)
	return func(ctx context.Context, req rpc.Request) (any, error) {
		method := req.Method
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		switch method {
		case rpc.MethodMiningStatus:
			return struct{ Enabled bool }{a.modes.Mining}, nil
		case rpc.MethodWalletStatus, rpc.MethodWalletAddresses, rpc.MethodWalletBalance, rpc.MethodWalletHistory, rpc.MethodWalletPending:
			if err := rpc.ValidateParams(method, req.Params); err != nil {
				return nil, err
			}
			if w == nil {
				if method == rpc.MethodWalletStatus {
					return struct{ Enabled bool }{false}, nil
				}
				return nil, rpc.ErrUnavailable
			}
			select {
			case walletCalls <- struct{}{}:
				defer func() { <-walletCalls }()
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if method == rpc.MethodWalletStatus {
				return struct {
					Enabled bool
					Mode    string
				}{true, walletMode(w.Mode())}, ctx.Err()
			}
			offset, limit := req.Params.Page()
			if method == rpc.MethodWalletAddresses {
				return walletAddresses(ctx, w, offset, limit)
			}
			if !a.config.TxIndex || !a.config.AddressIndex {
				return nil, rpc.ErrWalletIndexes
			}
			m := modeOptions{walletAction: strings.TrimPrefix(method, "wallet."), walletHistoryOffset: offset, walletHistoryLimit: limit}
			if req.Params != nil && req.Params.Address != nil {
				m.walletAddress = *req.Params.Address
				if _, err := api.Decode(m.walletAddress); err != nil {
					return nil, rpc.ErrInvalidParams
				}
				owned := false
				for _, entry := range w.Addresses() {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
					if entry.Address == m.walletAddress {
						owned = true
						break
					}
				}
				if !owned {
					return nil, rpc.ErrInvalidParams
				}
			}
			backend, err := n.WalletBackend()
			if err != nil {
				return nil, rpc.ErrWalletBackend
			}
			view, err := walletQueryResult(ctx, w, backend, m)
			switch {
			case errors.Is(err, api.ErrHistoryIndex):
				return nil, rpc.ErrWalletIndexes
			case errors.Is(err, wallet.ErrBackend):
				return nil, rpc.ErrWalletBackend
			default:
				return view, err
			}
		}
		d := n.Diagnostics()
		// Do not expose arbitrary dependency diagnostics.
		if d.MaintenanceError != "" {
			d.MaintenanceError = "maintenance error"
		}
		if d.Progress.Error != "" {
			d.Progress.Error = "synchronization error"
		}
		switch method {
		case rpc.MethodStatus:
			return d, nil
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
}
