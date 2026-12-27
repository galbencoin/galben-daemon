package daemon

import (
	"context"
	"errors"
	"time"

	"galben.org/node"
	"galben.org/rpc"
	"galben.org/wallet"
)

func readRPCConfiguration(a arguments) (rpc.Credentials, error) {
	m := a.modes
	if err := rpc.ValidateSocket(m.rpcSocket); err != nil {
		return rpc.Credentials{}, err
	}
	paths := []string{m.rpcSocket, m.rpcCredentialsFile}
	if m.Wallet {
		paths = append(paths, m.walletFile, m.walletFile+".lock", m.walletPasswordFile)
	}
	if err := checkDistinctWalletFiles(paths); err != nil {
		return rpc.Credentials{}, err
	}
	if walletLogConflict(modeOptions{walletFile: m.rpcCredentialsFile, walletPasswordFile: m.rpcSocket}, a.logs.LogFile) {
		return rpc.Credentials{}, errors.New("RPC paths conflict with logging")
	}
	raw, err := readWalletInput(m.rpcCredentialsFile, nil, 4096)
	if err != nil {
		return rpc.Credentials{}, err
	}
	defer clear(raw)
	return rpc.DecodeCredentials(raw)
}

func startRPC(a arguments, n *node.Node, w *wallet.Wallet, stop func()) (*rpc.Server, error) {
	return rpc.Start(rpc.Config{
		Socket: a.modes.rpcSocket, Credentials: a.rpcCredentials, Timeout: 3 * time.Second, Stop: stop,
		Handler: rpcHandler(a, n, w),
	})
}

func rpcHandler(a arguments, n *node.Node, w *wallet.Wallet) rpc.Handler {
	return func(ctx context.Context, method string) (any, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		switch method {
		case "mining.status":
			return struct{ Enabled bool }{a.modes.Mining}, nil
		case "wallet.status":
			if w == nil {
				return struct{ Enabled bool }{false}, nil
			}
			return struct {
				Enabled bool
				Mode    string
			}{true, walletMode(w.Mode())}, nil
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
		case "status":
			return d, nil
		case "peers":
			return d.Peers, nil
		case "sync":
			return d.Progress, nil
		case "blockchain.info":
			return struct {
				Network, ChainID, Genesis, Tip string
				Height                         uint64
			}{d.Network, d.ChainID, d.Genesis, d.Tip, d.Height}, nil
		case "mempool.info":
			return d.Mempool, nil
		default:
			return nil, rpc.ErrUnavailable
		}
	}
}
