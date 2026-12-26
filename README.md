# galben-daemon

The foreground executable for a Galben node. It uses only the public
`galben.org/node` API.

## Build

Go 1.27.4 is required. Build the appropriate network at compile time:

```sh
go build -o galbend ./cmd/galbend
go build -tags testnet -o galbend-testnet ./cmd/galbend
```

Mainnet startup is disabled until the genesis and consensus calibration are
approved; informational commands are still available. When building from an
archive without valid VCS metadata, use `-buildvcs=false`.

The attached node and P2P service snapshots do not identify published
versions. Their provisional dependencies are `v0.0.0`. In a temporary
workspace that contains all Galben modules, from the common repository root:

```sh
go work use ./galben-daemon
go work edit -replace=galben.org/node@v0.0.0=./galben-node
go work edit -replace=galben.org/node/internal/p2p/service@v0.0.0=./galben-p2p-service
```

Replace these provisional module versions with the published revisions when
available. Do not commit local replacements or the development workspace.

## Usage

```sh
./galbend-testnet --help
./galbend-testnet --version
./galbend-testnet --print-config --data-dir ./data --p2p-port 28445
./galbend-testnet --data-dir ./data --p2p-port 28445
```

Help, version and configuration are written to stdout without opening the
node. Errors are written to stderr. All settings are explicit CLI arguments
or platform defaults; GALBEN_* options in the environment are ignored.
Boolean options accept `--name` or `--name=false`. The configuration command
prints JSON containing the compiled network, protocol version and public
node settings, with no key or credential data.

Diagnostics use stderr, with `--log-level warn` and `--log-format text`
by default. Levels are `error`, `warn`, `info` and `debug`; formats are
`text` and `json`. JSON emits one object per line with UTC timestamps and
a component. Use `--log-level info` for startup, identity, listen addresses,
height, state, accepted peers and shutdown; debug adds disconnect and retry
diagnostics. Dependency payloads and arbitrary errors are not exported to
avoid leaking credentials or local data. Effective configuration includes
both logging options.

The node runs in the foreground. SIGINT and SIGTERM initiate shutdown and
the process waits for the node to close. Exit codes:

- 0: successful informational command or clean shutdown.
- 1: operational error, such as an occupied port or incomplete mainnet.
- 2: invalid arguments or configuration.

The P2P service currently listens on the existing default interfaces.
Local-only mode, bootstrap arguments, discovery options
and mining (including mining refresh arguments) are not implemented here.

## License

Released into the public domain under the Unlicense. See [LICENSE](LICENSE) for details.
