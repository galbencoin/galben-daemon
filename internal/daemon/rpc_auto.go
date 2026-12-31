package daemon

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	api "galben.org/node/walletapi"
	"galben.org/rpc"
	"github.com/gofrs/flock"
)

// Names used by --rpc-auto. The socket and the lock are in the same directory as
// the connection file.
const (
	rpcLockFile     = "rpc.lock"
	rpcSocketFile   = "galbend.sock"
	rpcSocketPrefix = "galbend-rpc-"
)

// errDirectoryLocked reports another daemon with the same data directory.
var errDirectoryLocked = errors.New("RPC directory in use")

// rpcEndpoint is the private directory where a daemon with --rpc-auto publishes
// how to reach it. The lock makes this process its only owner.
type rpcEndpoint struct {
	lock       *flock.Flock
	file       string
	temporary  string
	connection rpc.Connection
}

// openRPCEndpoint prepares the directory, removes what an earlier process left
// after a crash and generates new credentials. It does not publish them yet.
func openRPCEndpoint(dir string) (*rpcEndpoint, error) {
	if err := createPrivateDir(dir); err != nil {
		return nil, err
	}
	if err := protectDir(dir); err != nil {
		return nil, err
	}
	name := filepath.Join(dir, rpcLockFile)
	if err := createWalletLock(name); err != nil {
		return nil, err
	}
	e := &rpcEndpoint{lock: flock.New(name), file: filepath.Join(dir, rpc.ConnectionFile)}
	locked, err := e.lock.TryLock()
	if err != nil {
		return nil, err
	}
	if !locked {
		return nil, errDirectoryLocked
	}
	if err := e.prepare(dir); err != nil {
		return nil, errors.Join(err, e.close())
	}
	return e, nil
}

// prepare selects the socket after removing the previous one.
func (e *rpcEndpoint) prepare(dir string) error {
	if raw, _, err := api.ReadPrivateFile(e.file, 1, rpc.MaxConnectionBytes); err == nil {
		if previous, err := rpc.DecodeConnection(raw); err == nil {
			removeTemporarySocket(previous.Endpoint)
		}
		clear(raw)
	}
	if err := removeFile(e.file); err != nil {
		return err
	}
	socket := pipeName()
	if rpc.SocketIsFile {
		socket = filepath.Join(dir, rpcSocketFile)
		if err := removeFile(socket); err != nil {
			return err
		}
		if len(socket) > rpc.MaxSocketPath {
			var err error
			if e.temporary, err = temporarySocketDir(); err != nil {
				return err
			}
			socket = filepath.Join(e.temporary, rpcSocketFile)
		}
	}
	e.connection = rpc.NewConnection(socket, os.Getpid())
	return nil
}

// temporarySocketDir creates a private directory with a short path.
func temporarySocketDir() (string, error) {
	parent := os.TempDir()
	// The system adds at most ten digits to the prefix.
	if len(filepath.Join(parent, rpcSocketPrefix+"0123456789", rpcSocketFile)) > rpc.MaxSocketPath {
		parent = "/tmp"
	}
	return os.MkdirTemp(parent, rpcSocketPrefix)
}

// removeTemporarySocket cleans up after a process that ended without closing its
// endpoint. It only touches the directories that temporarySocketDir creates.
func removeTemporarySocket(socket string) {
	dir := filepath.Dir(socket)
	if !rpc.SocketIsFile || filepath.Base(socket) != rpcSocketFile || !strings.HasPrefix(filepath.Base(dir), rpcSocketPrefix) {
		return
	}
	// Neither call follows a link or removes a directory with other files.
	_ = os.Remove(socket)
	_ = os.Remove(dir)
}

// publish writes the connection file once the server accepts requests.
func (e *rpcEndpoint) publish() error {
	raw, err := e.connection.Encode()
	if err != nil {
		return err
	}
	defer clear(raw)
	published, err := api.PublishFile(e.file, ".galbend-rpc-", raw, true)
	if published {
		// Its durability does not matter: the file is useless after a crash.
		return nil
	}
	return err
}

// withdraw removes the connection file, so that no new client finds it.
func (e *rpcEndpoint) withdraw() error { return removeFile(e.file) }

// close releases the directory. The server must have removed its socket.
func (e *rpcEndpoint) close() error {
	var err error
	if e.temporary != "" {
		err = removeFile(e.temporary)
	}
	return errors.Join(err, e.lock.Unlock())
}

// removeFile accepts a file that does not exist.
func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// rpcServer is the running server with its optional endpoint.
type rpcServer struct {
	*rpc.Server
	endpoint *rpcEndpoint
}

// Close stops the server and then releases the endpoint.
func (s *rpcServer) Close() error {
	if s.endpoint == nil {
		return s.Server.Close()
	}
	return errors.Join(s.endpoint.withdraw(), s.Server.Close(), s.endpoint.close())
}

// startRPC starts the server with the operations of the service.
func startRPC(a arguments, handler rpc.RequestHandler, stop func(), logger *slog.Logger) (*rpcServer, error) {
	cfg := rpc.Config{Socket: a.modes.rpcSocket, Credentials: a.rpcCredentials, Timeout: rpcTimeout, Stop: stop, RequestHandler: handler, Logger: logger}
	if a.modes.Wallet {
		cfg.Timeout = rpcWalletTimeout
	}
	if !a.modes.rpcAuto {
		server, err := rpc.Start(cfg)
		if err != nil {
			return nil, err
		}
		return &rpcServer{Server: server}, nil
	}
	endpoint, err := openRPCEndpoint(rpcDir(a.config))
	if err != nil {
		return nil, err
	}
	cfg.Socket = endpoint.connection.Endpoint
	if cfg.Credentials, err = endpoint.connection.Credentials(); err != nil {
		return nil, errors.Join(err, endpoint.close())
	}
	server, err := rpc.Start(cfg)
	if err != nil {
		return nil, errors.Join(err, endpoint.close())
	}
	s := &rpcServer{server, endpoint}
	if err := endpoint.publish(); err != nil {
		return nil, errors.Join(err, s.Close())
	}
	return s, nil
}
