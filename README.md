# galben-daemon

The foreground executable (`galbend`) for a Galben node. The module is
`galben.org/daemon`. It uses the public `galben.org/node` API together with
the `galben.org/wallet` and `galben.org/rpc` modules.

## Architecture

`galbend` connects independent modules. It contains no consensus rules.

```text
                 +------------------------ galbend -------------------------+
galben-cli ----> | galben-rpc server -> localService ------+-> galben-node  | <--> other nodes
  Unix socket    |                                         |      |         |      28444 TCP, UDP
                 |                                         +-> galben-wallet|
galben-miner <-> | mineripc session <- mining coordinator <------ |         |
  stdin, stdout  +----------------------------------------------------------+
```

### Flow

| Phase | Steps |
| --- | --- |
| Start | Parse flags -> check modes and paths -> open logs -> open node -> open wallet -> start RPC -> start mining |
| Start with `--rpc-auto` | The same, but RPC starts before the node and reports its progress |
| Run | The node works in the background. The history of the open wallet and the announcement of its payments too. Mining runs in the foreground, or the daemon waits for a signal. |
| One-shot wallet action | Open node -> open wallet -> print the result or write the file -> close |
| Stop | RPC -> wallet session and wallet -> node |

A signal, an authorized `stop` request, an RPC failure or a node that stops by itself all start the same shutdown.

### Ports and adapters

| Port | Adapter | Files |
| --- | --- | --- |
| `rpc.RequestHandler` | `localService`: node diagnostics, and the operations of the wallet manager | `rpc.go`, `wallet_manager.go`, `wallet_query.go` |
| Background tasks of a wallet | Synchronization, announcement of payments and genesis withdrawal | `wallet_sync.go`, `wallet_send.go`, `wallet_withdraw.go` |
| Private endpoint of `--rpc-auto` | Directory, lock, socket or pipe, tokens and `rpc.json` | `rpc_auto.go` |
| `walletapi.Backend` | Supplied by `Node.WalletBackend()` to the wallet | `wallet.go`, `wallet_provision.go` |
| `miningSource`, `miningJob` | `stakingSource`, over `node.Mining` and the stake deposits of the wallet | `mining.go`, `mining_stake.go` |
| `miningWorker` | `mineripc.Session`, over the process of `galben-miner` | `internal/mineripc` |
| `slog.Handler` | Component filter, rotating file and bridge for libp2p logs | `internal/logging` |
| POSIX signals, or Ctrl+C and named events on Windows | Shutdown, and optional wallet lock and unlock | `cmd/galbend`, `wallet_session.go` |

### Endpoints

| Endpoint | Transport | Default | Option |
| --- | --- | --- | --- |
| P2P | TCP and UDP (QUIC v1) | 28444 | `--p2p-port`, `--p2p-listen-address` |
| mDNS | UDP multicast 5353 | Disabled | `--p2p-mdns`, testnet only |
| RPC | Unix socket or Windows named pipe, HTTP | Disabled | `--rpc-auto`, or `--rpc` and `--rpc-socket` |
| Miner | stdin and stdout of the child process | Disabled | `--mining`, `--miner-path` |

Only the P2P port needs a firewall rule, and only to accept inbound peers.

### Modules

Each module is an independent repository with its own README. A module only imports others from its own row or from the rows above it.

| Layer | Modules |
| --- | --- |
| Primitives | `crypto`, `monetary`, `identity`, `storage`, `storage-memory`, `poas-pow`, `poas-pos` |
| Protocol | `protocol`, `poas-asr`, `transaction`, `block`, `chain`, `p2p` |
| State and rules | `state`, `genesis`, `validation`, `config` |
| Local services | `mempool`, `mining`, `storage-blockfile`, `storage-disk`, `p2p-compact`, `p2p-sync`, `p2p-peers` |
| Coordination | `ledger`, `p2p-transport`, `p2p-gossip`, `p2p-discovery` |
| Network | `p2p-service` |
| Public API | `node`, `rpc` |
| Applications | `wallet`, `cli`, `daemon`, `miner` (Rust, no Go dependencies) |

### Quick start

Two isolated testnet nodes on one machine, with mining on the first one. Run each daemon in its own terminal, from this directory:

```sh
go build -tags testnet -o galbend-testnet ./cmd/galbend
(cd ../galben-miner && cargo build --offline --locked --release)

./galbend-testnet --data-dir ./node-a --p2p-local-only --log-level info \
  --mining --mining-allow-offline --miner-backend cpu --miner-threads 2 \
  --miner-path ../galben-miner/target/release/galben-miner --mining-address PAYOUT_ADDRESS

./galbend-testnet --data-dir ./node-b --p2p-port 28445 --p2p-local-only --log-level info \
  --p2p-bootstrap /ip4/127.0.0.1/tcp/28444/p2p/PEER_ID_A
```

Replace `PAYOUT_ADDRESS` with a Galben address and `PEER_ID_A` with the `peer_id` in the `[daemon] Node started` message of the first node. [Create or restore a local wallet](#create-or-restore-a-local-wallet) explains how to obtain an address.

With the default rules, mining stops before height 11 until a wallet supplies the stake deposits; see [Mining with a local worker](#mining-with-a-local-worker). To test without deposits, pass the same `--test-stake-activation-height` value to both nodes.

## Build

Go 1.27.4 or later is required. Build the appropriate network at compile time:

```sh
go build -o galbend ./cmd/galbend
go build -tags testnet -o galbend-testnet ./cmd/galbend
```

The `testnet` tag selects the network. Mainnet startup is disabled until the
genesis and consensus calibration are approved; informational commands are
still available. When building from an
archive without valid VCS metadata, use `-buildvcs=false`.

The module uses the revisions pinned in `go.mod` and verified by `go.sum`.
To test local changes across a full source checkout instead, run the
following from the common parent of the Galben repositories. Skip the
first command if a workspace already exists.

```sh
go work init
for module in ./galben-*/go.mod; do go work use "${module%/go.mod}"; done
```

Keep the development workspace local. Use `GOWORK=off` to check the
pinned dependencies independently. [Windows](#windows) has the equivalent
commands for PowerShell.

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

A program can use `--print-config` to validate settings without starting the
node, and to find the daemon later:

| Field | Content |
| --- | --- |
| `Version` | Version of the executable |
| `RPCRevision` | Integer that increases with every extension of the RPC |
| `RPCFile` | Path of the `rpc.json` that `--rpc-auto` publishes |
| `WalletDir` | Directory of the wallets that RPC manages |

A setting that is not valid returns exit code 2 and an error with its name and a
stable code. [Shutdown and exit codes](#shutdown-and-exit-codes) describes it.

### Service selection

There are two runnable combinations: the full node, with optional mining,
local wallet and local RPC, and one-shot offline wallet actions. The
following command makes all four defaults explicit:

```sh
./galbend-testnet --node=true --wallet=false --mining=false --rpc=false
```

Check the `Services` object in `--print-config` for the effective switches.
Remote wallets remain unavailable. Local RPC is disabled by default.
Requesting an unavailable service returns exit code 2 before opening the
log file, data directory or network. The daemon never falls back to running
a node after rejecting a requested mode.

At least one service is required. Node settings require an active node,
including P2P, storage, validation and experimental consensus options.
Mining requires a local node to supply jobs. Mining options require
`--mining`. The wallet options `--offline` and `--remote-node` require
`--wallet` and are mutually exclusive. Both modes require `--node=false`.
These checks validate requests before starting any services. An existing
local wallet requires `--wallet-file` and `--wallet-password-file`, which
are rejected without `--wallet`. With `--rpc-auto` and without them, RPC manages
the wallets. The daemon does not yet connect to a
remote wallet endpoint.

### Data directory

`--data-dir` sets the base directory. The default is `~/.local/share/galben`
on Linux, `~/Library/Application Support/Galben` on macOS and
`%LOCALAPPDATA%\Galben` on Windows. The node stores its data in the `mainnet`
or `testnet` subdirectory, and only one process can use it at a time. The
option is mandatory if the default cannot be resolved, for example in a
service without `HOME`.

| Path | Content |
| --- | --- |
| `database/`, `blocks/`, `undo/` | Chain database, block files and undo data |
| `peer.key` | P2P identity |
| `peers.json` | Known peers |
| `mining.seed` | Block signer, created only when mining is enabled |
| `node.lock` | Directory lock |
| `rpc/` | Connection file, lock and socket of `--rpc-auto` |
| `wallets/` | Wallets managed by RPC, unless `--wallet-dir` selects another directory |
| `temporary/`, `pending/` | Left by earlier versions, currently unused |

### Node options

These options require an active node, except `--data-dir`. Use `--help` for
the complete list of the compiled binary.

| Option | Default | Meaning |
| --- | ---: | --- |
| `--data-dir` | Platform default | Base data directory |
| `--prune-gib` | 0 | Budget for historical blocks and undo data in GiB. Use 0 for full history or at least 5. |
| `--min-free-disk-gib` | 2 | Free space reserve in GiB. 0 disables the check. |
| `--db-cache-mib` | 128 | Database cache in MiB |
| `--tx-index` | false | Transaction index |
| `--address-index` | false | Address index |
| `--mempool-mib` | 256 | Mempool memory in MiB |
| `--max-concurrent-validations` | 2 | Concurrent block validations |
| `--max-pending-blocks` | 128 | Blocks waiting for activation |
| `--max-pending-memory-mib` | 512 | Memory for pending blocks in MiB |
| `--signature-workers` | 0 | Signature workers. 0 uses `GOMAXPROCS`. |

P2P options:

| Option | Default | Meaning |
| --- | ---: | --- |
| `--p2p-listen-address` | Empty | Literal IPv4 or IPv6 address. Empty selects both families, with optional IPv6. |
| `--p2p-local-only` | false | Restricts P2P to loopback. Testnet only. |
| `--p2p-port` | 28444 | TCP and UDP port |
| `--p2p-memory-mib` | 1024 | Transfer and reconstruction budget in MiB, including block snapshots and decoded data. Minimum 818 on linux/amd64. |
| `--p2p-upload-mib-per-second` | 0 | Direct request and response upload limit in MiB/s. 0 disables it. |
| `--p2p-download-mib-per-second` | 0 | Direct request and response download limit in MiB/s. 0 disables it. |
| `--p2p-max-peers` | 64 | Total connections |
| `--p2p-max-inbound` | 48 | Inbound connections |
| `--p2p-max-outbound` | 16 | Outbound connections |
| `--p2p-min-outbound` | 8 | Outbound connections reserved within the total |
| `--p2p-max-peers-per-ip` | 2 | Connections per IP address |
| `--p2p-max-outbound-peers-per-ipv4-subnet` | 2 | Outbound connections per IPv4 /16 |
| `--p2p-max-outbound-peers-per-ipv6-subnet` | 2 | Outbound connections per IPv6 /48 |
| `--p2p-max-known-peers` | 5000 | Remembered peers |
| `--p2p-max-sync-peers` | 4 | Synchronization sources |
| `--p2p-max-concurrent-block-downloads` | 2 | Concurrent block downloads |
| `--p2p-max-pending-headers` | 5000 | Pending headers |
| `--p2p-max-request-retries` | 3 | Retries after the initial request |
| `--p2p-headers-timeout-seconds` | 15 | Header request timeout |
| `--p2p-block-download-idle-timeout-seconds` | 30 | Full block progress window (8 KiB/s) and per-chunk write timeout |
| `--p2p-block-download-timeout-seconds` | 600 | Complete block timeout. Not lower than the idle timeout. |
| `--p2p-mempool-sync` | true | Mempool synchronization |
| `--p2p-mempool-sync-peers` | 3 | Peers per mempool synchronization |
| `--p2p-mempool-sync-interval-seconds` | 900 | Time between mempool synchronizations |
| `--p2p-max-concurrent-tx-requests` | 32 | Concurrent transaction requests |
| `--p2p-transaction-timeout-seconds` | 10 | Transaction request timeout |
| `--p2p-bootstrap` | None | Seed multiaddress with peer ID. Repeatable, testnet only. |
| `--p2p-mdns` | false | LAN multicast discovery. Testnet only. |

The transfer rate limits exclude GossipSub, DHT, mDNS, ping and transport overhead.
Increase older explicit `--p2p-memory-mib` values below the minimum before starting the node.

The sum of `--p2p-max-inbound` and `--p2p-min-outbound` cannot exceed
`--p2p-max-peers`. `--mining-refresh-seconds` is described with the mining
options.

### Local RPC

There are two ways to enable RPC. `--rpc-auto` is meant for a program that starts
the daemon, such as a graphical interface:

```sh
./galbend-testnet --data-dir ./data --rpc-auto --wallet --stop-on-stdin-eof --log-format json
```

| Option | Default | Meaning |
| --- | --- | --- |
| `--rpc-auto` | false | Enables RPC. The daemon manages its directory, socket, tokens and connection file. |
| `--wallet-dir` | `<data-dir>/<network>/wallets` | Directory of the managed wallets. It is created if it does not exist. Changing it does not move any wallet. |
| `--stop-on-stdin-eof` | false | Shuts down in order when the standard input closes, so the daemon never outlives the program that started it |

With `--rpc-auto` the daemon uses the private directory `<data-dir>/<network>/rpc`:

1. It takes an exclusive lock. Another daemon with the same directory fails with
   the code `directory_locked`.
2. It removes the socket and the connection file that a crash may have left.
3. It generates new tokens for the five permissions.
4. It opens the socket, or a named pipe with a random name on Windows. If the path
   of the socket is too long for the system, it uses a private temporary directory.
5. It publishes `rpc.json`, a private file with the endpoint, the process and the
   tokens. It removes the file on shutdown.

RPC then starts before the node. Until the node is open, `status` reports the
state `Starting` with the stage and its progress, `stop` cancels the opening and
the other methods return `starting`. An interrupted index rebuild continues in the
next start.

To choose the socket and the tokens yourself, use the following options with a
running local node:

```sh
./galbend-testnet --rpc --rpc-socket /private/galben/rpc.sock \
  --rpc-credentials-file /private/galben/rpc-credentials.json
```

Create the private socket directory (mode 0700) and credentials file
(mode 0600) beforehand. The socket path must not exist. On Windows the path
is the name of a pipe, such as `\\.\pipe\galbend-testnet`, and needs no
directory. Use separate random tokens for read, stop, mining, wallet and spend
access. An existing file without `spend` keeps working and allows no changes. RPC
options require
`--rpc`; RPC cannot accompany offline or one-shot wallet actions.
`--print-config` reports only whether RPC paths are set, not their values.
Invalid credential files prevent node startup. The server does not open a
TCP port. The authorized stop operation closes RPC before wallet and node.
See `galben-rpc/README.md` in the sibling repository for the v1 wire
contract, access model, limits and errors. See the sibling
`galben-cli/README.md` for the independent local client. No remote wallet
backend is included.

With an open local wallet and its separate RPC wallet credential, the
client can query public addresses, balances, history and pending records.
Enable `--tx-index --address-index` for the history. No
query unlocks the wallet or authorizes signing. Raw transaction bytes are
excluded.

A background task keeps the history up to date. It reads the chain when the tip or
the mempool changes, at most every 2 seconds, and it waits while the node downloads
old blocks. Without peers it also works, so a payment can be prepared offline. The
queries answer at once with what is stored, and `Current` or `HistoryCurrent`
reports whether it belongs to the active tip. The balance and the addresses need no
indexes.

The server timeout is 3 seconds without a wallet and 30 seconds with a
wallet, for all methods on that socket. The CLI defaults to 8 seconds.
The wallet file limit is 128 MiB.

### Synchronization state

`Synchronized` in `status` reports whether the node has the current chain. Use it to
tell the user whether the node is up to date, and `State` only as a detail. The state
alternates between `Synced` and `SyncingBlocks` in normal operation, because a new
block can arrive before its activation time.

It is true with at least one compatible peer connected, if one of these conditions
holds:

- `State` is `Synced`.
- `State` is `SyncingHeaders` or `SyncingBlocks`, and no peer announces a height more
  than 2 blocks above the local one.
- The only obstacle is a tip that the node cannot verify, and it no longer pauses
  mining because its 2 minutes are over.

While it is true, `Percent` is 100, and `BlocksPerSecond` and `RemainingSeconds` are
null.

### Wallets managed by RPC

With `--wallet --rpc-auto` and without `--wallet-file`, a client with the `spend`
token creates, restores, opens and closes the wallets. Each one is a file
`<name>.glbwallet`, and at most one is open. Both indexes are enabled unless
`--tx-index=false` or `--address-index=false` is explicit.

- A wallet opens locked. Opening the one that is already open only checks the
  password and ends its full session.
- `wallet.lock` ends the normal session and keeps a staking one, so mining
  continues. The mode is then `staking-only`, which cannot pay or create addresses.
  `wallet.lock_staking` ends only the staking session. Closing the wallet or
  changing its password ends both.
- Neither lock waits for another operation. The operations that change the wallet
  run one at a time.
- `wallet.restore` searches the used addresses if the node is synchronized. If not,
  `DiscoveryPending` stays true. Call `wallet.discover` later, which needs the
  password.
- `HistoryComplete` is false if the node had already pruned blocks that the wallet
  still had to read.

With `--wallet-file` RPC cannot replace the wallet, but the other operations also
work with a `spend` token.

#### Payments

1. `wallet.prepare` needs an unlocked wallet and a current history. After a new
   block it waits up to 5 seconds. It returns a plan that stays in memory for 5
   minutes. The payment expires after 288 blocks, and the default fee is 0.00001 GLB.
2. `wallet.send` signs the plan, saves the signatures and submits each part to the
   local mempool. If there is a new block, it prepares the payment again, and
   continues only if the sources, recipients, amounts and fees are the same.
   Otherwise it returns `plan_changed`.
3. A background task announces the payment to the peers.

Repeating `wallet.send` with the same plan returns the same result and does not pay
again. An expired plan, or one from before closing the wallet, returns
`plan_not_found` and does not pay either.

The background task announces every local transaction that is not confirmed: after
sending it, after opening the wallet, which also covers a restart, and with the
first peer. A failed attempt is repeated between 10 seconds and 5 minutes later.
After a success the transaction is not announced again, because a periodic
repetition would show other nodes who owns it. It works with a locked wallet.

#### Genesis withdrawals

`genesis.withdraw` takes an amount and withdraws it to the first address that is not
archived. It chooses the issuances at random, subtracts the pending withdrawals and
avoids remainders below 0.0001 GLB, which nobody could withdraw later. It sends one
transaction per second in the background, because the network accepts only one per
second and recipient. Each one expires after 24 blocks.

It works with a locked wallet, because withdrawals have no signature or fee. The node
must be synchronized. The expiry depends on the local height, so on a node that is
behind, the network could consider the transactions already expired. Otherwise the
method returns `not_synchronized`, also on an isolated node without peers.

`Withdrawal` in `wallet.status` shows the progress, and keeps the result until the
next withdrawal or until the wallet closes:

| `State` | Meaning |
| --- | --- |
| `running` | It is sending transactions. Another withdrawal returns `withdrawal_in_progress`. |
| `finished` | It has sent all of them. Their confirmation is in `wallet.history`. |
| `stopped` | It has given up after 30 consecutive failures, or because nothing else can be withdrawn. `Error` contains the code, such as `not_synchronized` or `insufficient_funds`, and `Submitted` what was sent before. |

The node must also stay synchronized. If it loses its peers, the withdrawal waits and
stops after about 30 seconds. Closing the wallet or the daemon cancels what has not
been sent yet.

### Open and close a local wallet

The wallet, password and adjacent `.lock` must be distinct. Any existing
lock must be a private regular file, both online and offline.

Use an existing encrypted wallet and a private, regular password file
containing exactly the password bytes (1–4096 bytes, including any newline).
On a POSIX system, both files must have no group or other permission bits,
for example mode 0600. On Windows, only the current user, `SYSTEM` and
`Administrators` can have access to them; see
[Private files](#private-files). Keep their directories under your control.
Do not pass a password on the command line or in an environment variable.
Create the password file using a trusted secret-management workflow, not
a shell command containing the password.

```sh
./galbend-testnet --wallet --wallet-file /private/existing.wallet \
  --wallet-password-file /private/wallet-password --log-level info
```

The password is read to open the wallet and again for each unlock. It is
cleared from the daemon's input buffer and is never written to logs or
printed in configuration. The password file is
not modified or removed; the operator is responsible for protecting and
disposing of it. Symlinks, directories, publicly accessible files and
oversized password files are rejected. On Windows the daemon examines the
access control list of each file instead of its mode.
Keep the wallet, password file and their lock outside the daemon log and
its reserved archive namespace; conflicting paths are rejected.

The wallet uses a public adapter to the node's existing ledger, not a
second database. The active ChainID and genesis must match the encrypted
wallet metadata. Regular wallets open locked and watch-only wallets open
watch-only; no seed is unlocked by opening. The wallet is held exclusively
until shutdown, and closed before the node ledger. Failure to open the
wallet stops the node and returns exit code 1. `--print-config` performs
no file reads and reports the wallet path and whether a password file is
configured, not its path or contents. Mining, if enabled, still uses its
separate block signer. The default wallet action is `open`, which holds the
wallet until shutdown. The wallet remains locked unless explicitly unlocked.

### Create or restore a local wallet

Both operations use the running local node's actual ChainID and genesis. They
are one-shot actions: the daemon starts the local node, provisions the wallet
in locked mode, closes the wallet and node, then exits. They cannot be
combined with mining or RPC. Offline provisioning uses the same files and
checks with the compiled identity instead of a live ledger; see below.

Create a wallet at a new path and a new private recovery file:

```sh
./galbend-testnet --wallet --wallet-action create \
  --wallet-file /private/new.wallet \
  --wallet-password-file /private/wallet-password \
  --wallet-recovery-file /private/new.recovery --log-level info
```

The 24-word BIP39 recovery phrase is generated using the wallet library.
It is written to a new 0600 file using no-replace publication, synced
before the encrypted wallet is created. Neither the phrase nor the
password is printed or logged. Keep the file under your exclusive
control and make an offline backup. If the recovery file has already
been published but wallet creation fails, it is retained; use it for a
subsequent restore rather than blindly retrying creation. A crash can
leave a private temporary recovery file in the destination directory.
Never reuse an existing wallet or recovery output path.

Restore to a new wallet path using an existing private recovery file:

```sh
./galbend-testnet --wallet --wallet-action restore \
  --wallet-file /private/restored.wallet \
  --wallet-password-file /private/restored-password \
  --wallet-recovery-file /private/new.recovery --log-level info
```

The recovery input is a private regular file, at most 4096 bytes,
containing the 24 words separated by whitespace. Use the same compiled
network as the original wallet: a mnemonic does not carry network
metadata, and the derivation is network-specific. The new wallet
contains only index zero; additional address discovery, labels, grants,
pending transactions and historical records are not restored by this
action. New wallets record the current tip height; restored wallets use
creation height zero. The password file and recovery file must be
distinct from the wallet, its lock and each other. The existing
permission checks and log/rotation conflict protections apply to all
these files. The recovery input is never modified. Go cannot guarantee
erasure of immutable strings and library copies.

`--print-config` reports the selected wallet action and whether a
recovery file was configured without reading it or printing its path.
To run the newly created or restored wallet later, use the default
`open` action without a recovery file.

### Temporary wallet sessions

An ordinary wallet opens locked by default. An explicit unlock duration
from 1 to 3600 seconds unlocks it after opening:

```sh
./galbend-testnet --wallet --wallet-file /private/existing.wallet \
  --wallet-password-file /private/wallet-password \
  --wallet-unlock-seconds 60 --log-level info
```

The password is re-read from the private file and authenticated by the
wallet library before unlocking. The library clears the signing seed
when the duration expires or Lock/Close is called. An unlock is never
persisted. Shutdown stops and joins the control session before closing
the wallet. A watch-only wallet refuses to unlock.

Optionally enable process-local signal controls with
`--wallet-control-signals`. Wait for the `[daemon] Wallet control ready` event at
info level before using them, and address the PID of the running daemon:

```sh
kill -USR1 GALBEND_PID  # request lock
kill -USR2 GALBEND_PID  # reauthenticate and temporarily unlock
```

Windows has no such signals. There the daemon creates two events that only
the current user, `SYSTEM` and `Administrators` can set:
`Global\galbend-PID-wallet-lock` and `Global\galbend-PID-wallet-unlock`.
[Run on Windows](#run-on-windows) shows how to set them. The rest of this
section applies to both.

When no startup unlock duration was specified, the daemon stays locked
until the unlock signal; that signal uses the library default of 300
seconds. An explicit duration is also used for subsequent unlocks.
A failed reauthentication revokes the existing unlock and logs only a
fixed diagnostic. An unlock does not end a staking session, but the lock request
ends both. These signals are opt-in local operator controls, not
a separate authentication boundary or reliable RPC transport: only
trusted users who can signal the process and control the password file
should operate them. Signals and events may coalesce; send one request at a
time and confirm the resulting log event. Do not signal after shutdown
starts. The wallet control never authorizes mining's independent signer.
The unlock and control options are accepted only with `open`.

### Watch-only wallets and read-only inspection

Create a permanently watch-only wallet from a private regular file
containing one or more canonical public Galben addresses separated by
whitespace. The file must have private permissions (0600 is recommended),
at most 1 MiB and at most 4096 distinct addresses. The destination must
be new. No mnemonic is generated, no signing seed is stored and the
wallet cannot be unlocked. Its creation height is recorded as zero. The
operator must select the intended node network; addresses alone do not
identify a network.

```sh
./galbend-testnet --wallet --wallet-action create-watch-only \
  --wallet-file /private/watch.wallet \
  --wallet-password-file /private/watch-password \
  --wallet-addresses-file /private/public-addresses --log-level info
```

Inspect an existing ordinary or watch-only wallet without changing its
encrypted file:

```sh
./galbend-testnet --wallet --wallet-action inspect \
  --wallet-file /private/watch.wallet \
  --wallet-password-file /private/watch-password
```

Inspection writes JSON to stdout with the mode, ChainID, genesis,
watch-only indicator, creation height, next address index and stored
public addresses (including existing labels and archived flags). It
does not unlock, generate addresses, query balances, read history, or
submit transactions. The output is local data and may contain private
address associations; protect it if redirected. Logs never include
address lists. These are one-shot actions; mining, RPC and session controls
are rejected for them. The wallet and, when present, the node close before
returning. The address input is not modified and cannot alias the password,
destination, lock or log files.
`--print-config` reports only whether an address file is configured,
not its path or contents.

### Local balance, history and pending transactions

Use the same local data directory and network as the wallet. Both
transaction and address indexes must be enabled; a missing index is an
error even for an empty wallet. These actions work with an ordinary
locked wallet or a watch-only wallet and do not unlock signing keys.

```sh
./galbend-testnet --wallet --wallet-action balance --tx-index --address-index \
  --wallet-file /private/existing.wallet \
  --wallet-password-file /private/wallet-password

./galbend-testnet --wallet --wallet-action history --tx-index --address-index \
  --wallet-file /private/existing.wallet \
  --wallet-password-file /private/wallet-password \
  --wallet-history-offset 0 --wallet-history-limit 100

./galbend-testnet --wallet --wallet-action pending --tx-index --address-index \
  --wallet-file /private/existing.wallet \
  --wallet-password-file /private/wallet-password
```

Balance aggregates all stored addresses, including archived ones. Use
`--wallet-address` for a single owned address. Amounts in JSON are exact
decimal GLB strings. Total is confirmed available + locked + immature;
spendable excludes unresolved outgoing reservations.
Queries synchronize the encrypted wallet cache before returning a tip,
balance or paginated records. History includes retained indexed
movements and previously cached records; a pruned node cannot supply
missing historical bodies. Pending includes observed local mempool
transactions and unresolved local plans (prepared, signed, pending,
rejected or orphaned). Prepared plans do not reserve funds. Confirmed,
expired and replaced records are not in the pending view. Pagination
uses offsets (default 0) and limits (default 100, maximum 1000) after
filtering, with unconfirmed records first and newest heights first.
Pages are snapshots, not a cursor across a changing chain or mempool.
Raw signed bytes are omitted. Query output may reveal private address
associations; protect it when redirected. No transfer is created or
broadcast by these actions.

### Local stake authorization

Stake deposits have a block-specific signature. Explicitly prepare a
private JSON request file (0600) with these string fields:

| Field | Value |
| --- | --- |
| `ChainID` | Current network chain ID, 32 bytes in hex |
| `Genesis` | Current genesis, 64 bytes in hex |
| `Parent` | Current active tip hash, 64 bytes in hex |
| `Producer` | Intended block producer's public key in hex |
| `Source` | Canonical owned source address |
| `Amount` | Exact positive decimal GLB string |
| `Fee` | Exact decimal GLB string within protocol fee limits |

```sh
./galbend-testnet --wallet --wallet-action stake-authorize \
  --tx-index --address-index --wallet-file /private/existing.wallet \
  --wallet-password-file /private/wallet-password \
  --wallet-stake-request-file /private/stake-request.json \
  --wallet-stake-output-file /private/signed-stake.bin
```

The request must match the live network and tip. The daemon synchronizes
the cache, authenticates, signs through the wallet, locks again and
publishes the binary transaction to a new private file without
replacement. The same source/parent/producer cannot be authorized with
conflicting terms. A watch-only wallet cannot sign. Cancellation or a
tip change fails the action; a grant already saved by the wallet may
remain, even if no output was published. Identical terms can be retried
with a new destination while the parent remains current. A published
file may remain after a directory synchronization failure. Do not use
a stale authorization for a different parent or producer.

Optionally pass `--wallet-stake-policy-file` pointing to a private JSON
file with `SourceAddress`, `AllowedProducers` (array of 1–16 public keys
in hex), decimal strings `MaximumStake`, `MaximumFee`,
`MinimumRemainingBalance`, and RFC3339 `ExpiresAt` (future, within
3600 seconds). The daemon uses the library's staking-only mode instead
of a general unlock and enforces the policy for this one request.
The policy is not a persistent or unattended mining authorization.
This action does not submit the stake to the mempool or supply it to a
miner. The caller must separately coordinate the
matching block producer and parent. To mine with the local worker, use the RPC
method `wallet.unlock_staking` instead, described in
[Mining with a local worker](#mining-with-a-local-worker). No remote wallet is
provided.

Use trusted directories; request, policy, password, wallet, lock and
output cannot alias each other or the configured log. The new binary
file is published with 0600 permissions. JSON input files are bounded
at 128 KiB and unknown, duplicate or trailing fields/values are rejected.
These actions are one-shot and cannot run together with mining or
session controls; print-config only reports the presence of private
input/output paths and address selection, plus pagination parameters,
without opening those files.

### Offline wallet operations

Use `--node=false --wallet --offline` and select an explicit one-shot
`--wallet-action`. The wallet uses the compiled ChainID and configured
genesis hash, not a user-provided or fabricated chain identity. It has no
backend: no node data directory is opened, no ledger is started, and no
P2P transport is started. Testnet uses the same identity as the online
node. The supplied mainnet has no configured genesis hash and fails
closed; do not override it or invent one. Private file permissions and the
private password/recovery workflow remain required.

```sh
./galbend-testnet --node=false --wallet --offline --wallet-action create \
  --wallet-file /private/new.wallet --wallet-password-file /private/wallet-password \
  --wallet-recovery-file /private/recovery

./galbend-testnet --node=false --wallet --offline --wallet-action restore \
  --wallet-file /private/restored.wallet --wallet-password-file /private/wallet-password \
  --wallet-recovery-file /private/recovery

./galbend-testnet --node=false --wallet --offline --wallet-action new-address \
  --wallet-file /private/restored.wallet --wallet-password-file /private/wallet-password

./galbend-testnet --node=false --wallet --offline --wallet-action history \
  --wallet-file /private/restored.wallet --wallet-password-file /private/wallet-password \
  --wallet-history-offset 0 --wallet-history-limit 100
```

| Action | Offline behavior |
| --- | --- |
| create, restore, create-watch-only | Provision encrypted wallet, return public metadata/addresses, creation height 0 (unknown live height). Restore recovers index 0, not discovery. |
| inspect | Read existing public metadata and addresses without changing the encrypted wallet. |
| new-address | Reauthenticate, derive and persist the next address locally, lock again, return the public entry. Watch-only is denied. |
| history | Read previously cached records, without synchronization or modifying the encrypted wallet. |
| balance, pending, stake-authorize | Rejected: require live ledger/mempool or current parent and producer. |
| open, mining, RPC, remote wallet and session controls | Not supported in offline mode. |

Cached history has `Offline: true`, `Current: false`, `Scope: "cached-only"`
and `CachedHeight` from the stored wallet. Height zero may mean never
synchronized. Record status and confirmations are as of the cached
height and can be stale owing to reorganization, pruning, expiry or
mempool changes. The response has no current tip or confirmed/available
balance and does not attest that pending transactions are still in the
mempool. No indexes are required for offline history. The cache is not
a substitute for a synchronized balance.

There is no offline transfer preparation, signing/import or broadcast
command in this version. A prepared payment would need an authenticated
network/genesis and tip/height, owned source(s), actual spendable funds
including outgoing reservations, recipient addresses and exact amounts
and fee, the source's last transaction timestamp, a fresh timestamp and
valid-until height. A genesis withdrawal additionally needs the issuance
ID and current reserve; stake needs a current parent and producer key.
These facts must be obtained from a trusted live ledger and reviewed;
they cannot be inferred from cached history. Existing wallet plans are
bound to their owner and tip and signing/broadcast rechecks the backend.
Do not emulate a live backend using stale values. No offline plan
exchange format or broadcast service is introduced.

Each offline action opens and closes the wallet, with no foreground
unlock/session. If a creation or derivation is committed and output
subsequently fails or is interrupted, inspect the wallet before retrying;
do not assume the file or address was not created. Protect public
address associations and any redirected JSON. `--print-config` reports
`WalletOffline` without accessing wallet files or opening a node.

### Experimental testnet difficulty

Only testnet builds register `--test-base-difficulty` (default 10, minimum
2) and `--test-difficulty-growth-interval` (default 105120 blocks, minimum
1). Both take unsigned 64-bit integers. Omit either flag to keep its
compiled default. Check `TestnetConsensus` in `--print-config` or the
`[daemon] Testnet consensus` startup event at info level.

Use the same values on every peer and repeat them on restart. The database
records both difficulty values when it is created. Opening the same data
directory with other values fails and returns exit code 1. For changes to
consensus, including the switch from base difficulty 1,000 to 10, build a
separate testnet with a distinct ChainID and a new matching signed genesis.
Use empty data directories and keep earlier directories intact. The flags
leave the embedded network identity unchanged. The daemon does not negotiate
these settings. Peers using different values can connect and disagree about
block validity.

After provisioning an isolated testnet for these values, run the following
in separate terminals. Replace PEER_ID_A
with the first process's PeerID.

```sh
./galbend-testnet --data-dir ./experiment-a --p2p-port 28444 --p2p-local-only --log-level info --test-base-difficulty 2 --test-difficulty-growth-interval 1
./galbend-testnet --data-dir ./experiment-b --p2p-port 28445 --p2p-local-only --log-level info --test-base-difficulty 2 --test-difficulty-growth-interval 1 --p2p-bootstrap /ip4/127.0.0.1/tcp/28444/p2p/PEER_ID_A
```

### Experimental testnet block rules

Use the following flags only in testnet builds. Omitted values keep their
compiled defaults. Inspect `TestnetRules` with `--print-config` before
starting the peers.

| Flag | Default | Accepted values |
|---|---:|---|
| `--test-minimum-block-interval` | 10 | 1 to 9223372036854775807 seconds |
| `--test-asr-window` | 1000 | 1 to 1000 ancestors |
| `--test-stake-activation-height` | 11 | First height requiring stake, at least 2 |
| `--test-stake-lock-blocks` | 1 | At least 1 block |
| `--test-block-reconstruction-timeout-seconds` | 30 | 1 to 9223372036 seconds |
| `--test-max-block-size` | 285212672 | 15017 to 285212672 bytes |
| `--test-max-transactions-per-block` | 20000 | 3 to 20000 transactions |
| `--test-max-recipients-per-transaction` | 100 | 2 to 100 recipients per batch |

A deposit at height H is released at H plus the lock duration. The first
release height must fit in uint64. Reward maturity stays unchanged. The
block limits include both reward payments and any stake deposits. The
minimum limits leave room for both payments and one deposit.

The reconstruction timeout controls local provisional priority from first
receipt. Repeated announcements do not extend it. The other seven settings
govern ordinary block validity. Use matching rules on every peer and on
restart. Peers do not negotiate these values or store them in the database,
so the daemon cannot detect a change on restart. Follow the isolation
requirements above when changing consensus rules. The flags leave the
genesis, ChainID, wire format and transport ceilings unchanged.

### Experimental testnet pruning

`--prune-gib` needs at least 5 GiB, and a short test never reaches that size.
Testnet builds also register `--test-prune-mib` (default 0, disabled), which
sets the same budget in MiB and has no minimum. The two options are mutually
exclusive.

```sh
./galbend-testnet --data-dir ./node-a --p2p-local-only --test-prune-mib 16
```

It is a local setting, so each peer can use a different value. The active tip and
genesis always keep their bodies, whatever the budget. `EarliestHeight` in `status`
shows the first available block. `PruneGiB` stays at 0 there.

### Diagnostics and rotation

Diagnostics go to stderr. Defaults are `--log-level warn`, `--log-format text`,
all components and no log file. Use `--log-format json` for one object per
line with a UTC timestamp and component. Every message starts with the module
that writes it, which is the name of its repository without `galben-`:

```text
time=2026-12-31T12:00:13.320Z level=INFO msg="[p2p-service] P2P service started" component=p2p height=0 duration=17ms
```

Levels in increasing detail are
`error`, `warn`, `info`, `debug` and `trace`. Info covers startup, identity,
listeners, height, state transitions, accepted peers, bans, reorganizations,
progress and shutdown. Debug adds each block, transaction, request, dial,
disconnect and retry. Trace also reports each peer's first accepted
chain announcement and changes to its height, earliest available height
or tip. Dependency logs stay at debug or above and omit raw payloads.
Messages never include paths, network addresses of peers, credentials, keys,
or the addresses and amounts of a wallet.

Long operations report their progress at info:

| Message | Interval | Main fields |
| --- | --- | --- |
| `[p2p-service] Synchronization progress` | 10 s while blocks are missing | `validated_height`, `target_height`, `percent`, `blocks_per_second`, `remaining` |
| `[p2p-service] Node status` | 1 min | `state`, `height`, `percent`, `accepted_peers`, mempool and memory use |
| `[daemon] Mining status` | 1 min with `--mining` | `state`, `cause`, `hashes_per_second`, `expected_hashes`, `effort_percent` |
| `[p2p-transport] Downloading a block` | 10 s for each slow block | `received_bytes`, `total_bytes`, `percent` |
| `[storage-disk]`: opening, state restoration, indexes, pruning and compaction | 10 s | `done`, `total`, `percent`, `elapsed` |
| `[ledger]`: replay, branch and activation recovery | 10 s | `done`, `total`, `percent`, `elapsed` |
| `[wallet]`: history synchronization and address discovery | 10 s | `done`, `total`, `percent`, `elapsed` |

An operation that ends before its interval adds no progress messages.
`percent` is rounded down, so 100 means complete. The target height is a claim
of the peers. `effort_percent` compares the attempts since the last mined
block, or since the worker started, with the average that a block needs, so
it can exceed 100.

`--log-components` accepts a comma-separated list of exact names without
spaces. An empty list selects all:

| Component | Messages |
| --- | --- |
| `daemon` | Life cycle of the process |
| `node`, `ledger`, `validation`, `mempool`, `rpc` | Module with the same name |
| `p2p` | `[p2p-service]`, `[p2p-peers]` and `[p2p-transport]` |
| `sync` | State transitions, chain tip changes, synchronization and peer announcements of `[p2p-service]` |
| `discovery`, `gossip` | `[p2p-discovery]` and `[p2p-gossip]` |
| `p2p-dependency` | Diagnostics of libp2p |
| `storage` | `[storage-disk]` and `[storage-blockfile]` |
| `mining` | `[mining]`, and the coordinator of this module |
| `wallet` | `[wallet]`, and the wallet actions of this module |

Daemon errors remain visible even if the filter excludes `daemon`.

```sh
./galbend-testnet --p2p-local-only --log-level trace --log-format json \
  --log-components p2p,discovery,sync --log-file ./node.log \
  --log-max-size-mib 100 --log-max-files 5
```

Use a dedicated file per process in an existing, trusted directory.
Keep logs outside `<data-dir>/mainnet` and `<data-dir>/testnet`. Both
trees are reserved for node state, including keys and database files.
The daemon checks the log directory before opening or rotating files.

`--log-file` appends a copy of the filtered stream. New files use mode 0600,
or a private access control list on Windows. Existing files must be private
regular files with one link. Symlinks are rejected. The default limit is
100 MiB per file and **five files total**, including the active file. Both
limits are positive integers.
Reserve `<path>.galbend.1` (newest archive), `.galbend.2`, etc. for rotation.
The count is enforced on open and rotation. A count of one keeps only the
active file. Rotation happens before writing a record that would exceed
the size limit. Existing content is never split to meet a smaller size
setting. A single oversized record goes only to stderr with an error.

Opening a requested log file must succeed for startup to continue. A write
or rotation failure reports an error on stderr and disables file output
until restart. Help, version and effective configuration never open the
file. `--print-config` includes the selected logging options.

### Shutdown and exit codes

The node runs in the foreground. SIGINT and SIGTERM initiate shutdown and
the process waits for the node to close. Exit codes:

- 0: successful informational command or clean shutdown.
- 1: operational error, such as an occupied port, incomplete mainnet, a failed
  wallet action or a one-shot wallet action cancelled before it finished.
  Also a storage write with an uncertain result while the node was running:
  the node stops and the daemon closes, in every mode. Correct the disk
  problem and start it again to recover the last durable state.
- 2: invalid arguments or configuration.

With `--stop-on-stdin-eof`, the end of the standard input also starts a clean
shutdown, even while the node opens. In this mode the daemon survives a closed
stderr, so the last log lines cannot interrupt it.

The exit code and the last `ERROR` line in JSON format are a contract for the
programs that start the daemon. The text can change, but these fields cannot:

```json
{"level":"ERROR","msg":"[daemon] Invalid configuration","component":"daemon","field":"PruneGiB","code":"below_minimum","limit":"5"}
```

With exit code 2, `field` is the name of the setting in the output of
`--print-config`, and `limit` its accepted limit. Both are absent if the error does
not belong to one setting. The line never contains the rejected value.

| `code` with exit code 2 | Meaning |
| --- | --- |
| `required` | The setting has no value |
| `below_minimum`, `above_maximum`, `out_of_range` | The value is outside `limit`, which can be another setting |
| `testnet_only` | The setting does not exist on mainnet |
| `invalid` | The value cannot be read or is not accepted |
| `invalid_arguments` | The combination of options is not valid, or an option is unknown |

| `code` with exit code 1 | Meaning |
| --- | --- |
| `address_in_use` | Another program uses the P2P port |
| `permission_denied` | The system denied the access to a file, directory or port |
| `no_space` | The volume is full, or below the reserve of `--min-free-disk-gib` |
| `directory_locked` | Another daemon uses the data directory |
| `initialization_failed` | Any other failure to open the node. `reason` adds a fixed description. |
| `rpc_unavailable`, `invalid_rpc_configuration`, `rpc_stopped`, `rpc_close_failed` | Failures of the local RPC |
| `log_file_unavailable` | The log file cannot be opened |
| `signer_unavailable`, `miner_unavailable`, `miner_failed` | Failures of mining |
| `node_stopped` | A storage failure stopped the node. Start it again to recover. |
| `close_failed` | The node did not close correctly |
| `wallet_unavailable`, or a code of the RPC such as `invalid_password` | The wallet of `--wallet-file` cannot be opened |

### Network addresses and bootstrap

By default P2P listens on IPv4 and, when available, IPv6 wildcard addresses.
TCP and QUIC use the same configured port. Set `--p2p-listen-address` to
one literal IPv4 or IPv6 address to require both listeners on that address.

For testnet only, `--p2p-local-only` changes the default listeners to
`127.0.0.1` and optional `::1`. An explicit listen address must then be
loopback. The node permits only literal loopback TCP/QUIC peer endpoints,
filters learned and stored addresses, disables DHT and external address
discovery, and binds QUIC outgoing UDP sockets to loopback. Non-loopback and
DNS peer addresses are not dial candidates. Saving the peer book in this
mode retains only loopback addresses. Mainnet rejects local-only mode.

The integrated bootstrap lists are currently empty. A new node therefore
needs an explicit seed or mDNS to find its first peer, unless another node
connects to it.

Testnet accepts repeatable `--p2p-bootstrap <multiaddress>/p2p/<peer-id>`
options. Use the PeerID and listener reported by another node at info
level. For example (replace PEER_ID with the actual value):

```sh
./galbend-testnet --data-dir ./node-a --p2p-port 28444 --p2p-local-only --log-level info
./galbend-testnet --data-dir ./node-b --p2p-port 28445 --p2p-local-only --log-level info --p2p-bootstrap /ip4/127.0.0.1/tcp/28444/p2p/PEER_ID
```

For QUIC use `/ip4/127.0.0.1/udp/28444/quic-v1/p2p/PEER_ID` instead.
Seeds are validated before startup, grouped by peer, deduplicated, retried
with the existing backoff and remembered only after accepted status.
Local-only allows literal loopback endpoints only; ordinary testnet also
allows direct IP and DNS TCP/QUIC endpoints. Mainnet rejects explicit seeds.
The effective configuration includes `P2PBootstrap`.

Dedicated discovery belongs to the separate bootstrap project. The daemon
rejects `--bootstrap-only`.

### Two local processes (Unix testnet)

Run from this module:

```sh
go test -tags testnet -count=1 -v -run '^TestTwoProcesses$' ./cmd/galbend
```

The test builds the executable and runs separate TCP and QUIC-v1 cases
with fresh directories and loopback ports. In local-only mode, check the
`[daemon] Node started` fields `chain_id`, `genesis` and `tip` and the negotiated
`transport` in `[p2p-service] Transport connected`. Both nodes must accept the other
PeerID and reach `Synced` at height zero. After B stops, A must report
`Offline`. The test restarts B, then closes and reopens both nodes,
checking identities, chain and synchronization each time. Reconnection
may use either transport because the peer book remembers other listeners.
The `consensus` case repeats the connection with experimental difficulty and
block rules. This test covers initial agreement at genesis only.

### Optional LAN discovery (testnet)

`--p2p-mdns` enables multicast DNS/DNS-SD discovery on the LAN; its
default is false and `--print-config` reports `P2PMDNS`. It is rejected
in mainnet, with `--p2p-local-only`, or with a loopback-only listen
address. It never enables itself; use explicit bootstrap for isolated
loopback testing. Only direct TCP/QUIC IP endpoints on a local multicast
interface's subnet are candidates. Announcements contain the network
fingerprint (mode, chain and genesis), public peer ID and listening
endpoints. The existing connection limits, retry schedule and status
handshake still apply. No unaccepted candidate is saved as a known peer.

On a machine with working multicast interfaces (UDP 5353), run two
testnet nodes with separate directories and ports, enabling discovery
on both:

```sh
./galbend-testnet --data-dir ./node-a --p2p-port 28444 --p2p-mdns --log-level info
./galbend-testnet --data-dir ./node-b --p2p-port 28445 --p2p-mdns --log-level info
```

Do not use this on a network where LAN announcements are unwanted.
The backend needs a working non-loopback multicast interface and a LAN
listener. If it cannot start, startup fails instead of silently
disabling discovery. Tests on Linux/amd64 cover configuration, filtering,
candidate dialing and startup failure. `TestMDNSNetwork` in
`galben-p2p-service` covers LAN multicast and is skipped without a usable
multicast interface. Other platforms have not been tested.

## Mining with a local worker

Mining is opt-in. Supply a trusted worker executable that implements the
[local miner protocol](MINER-PROTOCOL.md) and a canonical Galben payout
address (replace the placeholders):

```sh
./galbend-testnet --data-dir ./node-a --p2p-local-only \
  --mining --miner-path ../galben-miner/target/release/galben-miner --mining-address PAYOUT_ADDRESS \
  --miner-backend cpu --miner-threads 2 --mining-refresh-seconds 10
```

| Option | Default | Meaning |
| --- | ---: | --- |
| `--mining-address` | None | Payout address for the subsidy and fees. Required. |
| `--miner-path` | None | Worker executable. Required. |
| `--miner-backend` | `auto` | `auto`, `cpu` or `gpu` |
| `--miner-device` | None | Zero-based GPU index. Not accepted with `cpu`. |
| `--miner-threads` | 0 | CPU threads, up to 256. 0 selects available parallelism. |
| `--mining-refresh-seconds` | 10 | Minimum time before a mempool change replaces a job |
| `--mining-allow-offline` | false | Allows the first block without peers in an isolated testnet |

This command waits for an accepted peer and a synchronized chain. See the
offline exception below to start an isolated network.

The worker path is an explicit absolute or relative filesystem path, not
a command line or a PATH search. The worker receives only the public
backend, device and thread preferences, no inherited environment, private keys
or wallet access. Go builds, validates, signs and submits blocks; the
Rust worker only searches the public challenge.

Build galben-miner separately with Rust 1.101 or later and
`cargo build --offline --locked --release`. `--miner-backend auto|cpu|gpu`
defaults to auto. Auto tries usable OpenCL GPUs in enumeration order and
falls back to CPU only without an explicit device request. GPU requires
a usable GPU; CPU never loads OpenCL. `--miner-device INDEX` selects a
zero-based GPU index reported by `galben-miner --list-devices` (standalone
diagnostic command). A specified GPU cannot be silently replaced, even
in auto mode. The options require mining and are included in the
effective configuration. `--miner-threads` defaults to 0 (available CPU
parallelism, capped at 256); it controls the CPU backend only.
An unavailable requested GPU/device stops the daemon with exit code 1
and an explicit diagnostic. Logs identify the selected backend.
Debug logs include cumulative hash attempts and average hashes per second.
An info summary reports the hash rate and the effort every minute.

The optional OpenCL 1.2 runtime is loaded dynamically on Linux or Windows;
no GPU dependency is required for CPU. Install a compatible vendor driver
to use physical GPU mining. Physical device validation is still pending;
the simulated tests do not measure GPU throughput. See galben-miner README
for hardware test instructions. Update the daemon and worker together.

The node creates a separate persistent block-signing seed
(`<data-dir>/<network>/mining.seed`) only when mining is enabled. It is an
unencrypted 32-byte file with private permissions. Protect and back it up;
losing it changes the block signer. Do not copy it to multiple
independent miners. The payout address is independent of this signer and
the P2P identity; no payout private key is required.

From height 11, with the default rules, every block needs a stake deposit from the
open wallet. Authorize it once with `wallet.unlock_staking`, which takes the
password, a duration of up to 30 days and the source address:

```json
{"version":1,"method":"wallet.unlock_staking","params":{"password":"...","seconds":86400,"address":"glb1..."}}
```

The session can only sign deposits for the local miner. The daemon fixes the
producer, the largest amount that a block can need and the fee. It is independent of
the normal session, so unlocking the wallet for a payment, or locking it afterwards,
does not stop mining. The deposit is signed once per parent block and used again for
every candidate on it. `wallet.lock_staking` ends the session and discards the current
job. The `wallet-lock` signal or event ends both sessions.

While there is no deposit, mining waits. `mining.status` shows the reason in
`Waiting`, and the log reports it once as a warning:

| Reason | Solution |
| --- | --- |
| `stake_wallet_disabled` | Start the daemon with `--wallet` |
| `stake_wallet_closed` | Open a wallet |
| `stake_wallet_locked` | Call `wallet.unlock_staking` |
| `stake_insufficient_funds` | Send funds to the source address, or choose another one |

It also shows the speed in `HashesPerSecond`, as an average of the last seconds of
search. The time without a job does not count.

For a longer experiment without deposits, raise
`--test-stake-activation-height` on every peer.

Normally mining waits for an accepted peer and `Synced` state; it pauses
on loss of synchronization, maintenance failure or while a block that can
replace the active tip waits for activation.
A tip that a peer announces but the node cannot verify pauses mining for up
to two minutes per hour, if another peer still announces a validated chain.
For an isolated testnet only, add both `--p2p-local-only` and
`--mining-allow-offline` to permit the first block without transport
connections or accepted peers at height zero. Once the first block is
active, this exception ends. Mainnet rejects this option. With two
connected testnet nodes no exception is needed; use matching consensus
rules, different data directories and ports, and explicit bootstrap.

A change in tip, expiry or a mempool revision after the configured refresh
interval cancels the retained job; the coordinator discards late or
duplicate responses. A solution received before that cancellation is still
submitted if only the mempool changed. A block that the node rejects is
logged with a stable cause. The healthy worker reports progress at least once
per second; a blocked IPC operation, or a search without progress, times
out after five seconds.
`PendingActivation` means validated and eligible for relay, but not yet
active. `Valid` is also relayed. A relay failure does not undo local
acceptance. Mining waits until that block is active. Readiness transitions
are logged at DEBUG with a stable reason. Candidate construction failures
emit a WARN immediately and on reason changes, then a counted summary
every 30 seconds for repeated failures. Delivering a valid job emits one
recovery INFO. Candidate errors do not consume worker restart attempts;
ambiguous body-format rejection is not reported as insufficient stake.
The coordinator checks the node state every 200 ms while it waits.

An explicit unavailable backend/device error is fatal without retries. Other
worker startup, protocol or proof failures allow at most three launches
per daemon run, with one- and two-second retry delays. Exhaustion closes
the node and returns exit code 1. With `--rpc-auto` only the mining ends:
the node and the wallet continue, and `mining.status` returns the failure
in `Error` until the daemon restarts. In auto mode without a device, a startup
timeout or unexpected exit selects CPU for the following launches, and so
does a second launch lost while mining with a GPU. A WARN reports the
change, which lasts until the daemon restarts. An explicit `gpu` backend or
device is never replaced. On shutdown the daemon cancels active
work, requests worker shutdown, and closes and reaps the process even
after timeout. Fixed diagnostics use the `mining` log component. Arbitrary
child stderr is discarded rather than mixed into daemon logs.

## Windows

The daemon supports the same options on Windows, with the differences below.
`galben-cli` does not support Windows. This support has not been tested on a
real Windows system yet, so check it before using a real wallet.

Requirements:

- Windows 10 or later, with the data, the logs and the private files on an NTFS
  volume. FAT32 and exFAT have no access control lists.
- Go 1.27.4 or later. It needs no C compiler.
- For `galben-miner`, Rust 1.101 or later with the MSVC target, which needs the
  Visual Studio Build Tools.

| Action | Unix | Windows |
| --- | --- | --- |
| Executable | `./galbend-testnet` | `.\galbend-testnet.exe` |
| `--rpc-socket` | `/private/galben/rpc.sock` | `\\.\pipe\galbend-testnet` |
| Endpoint of `--rpc-auto` | `<data-dir>/<network>/rpc/galbend.sock` | `\\.\pipe\galbend-<network>-<random>` |
| Make a file private | `chmod 600` | Keep it in the user profile, or use `icacls` |
| Lock the wallet | `kill -USR1 PID` | Event `wallet-lock` |
| Unlock the wallet | `kill -USR2 PID` | Event `wallet-unlock` |
| Stop from the same terminal | Ctrl+C | Ctrl+C |
| Stop from another terminal | `kill PID` or RPC `stop` | RPC `stop` |
| Stop from the program that started it | `--stop-on-stdin-eof` | `--stop-on-stdin-eof` |

### Build on Windows

Run from the common parent of the Galben repositories. Skip the first two
commands if a workspace already exists.

```powershell
go work init
Get-ChildItem .\galben-*\go.mod | ForEach-Object { go work use $_.DirectoryName }

cd galben-daemon
go build -buildvcs=false -tags testnet -o galbend-testnet.exe ./cmd/galbend

cd ..\galben-miner
cargo build --offline --locked --release
```

To build the daemon for Windows from another system:

```sh
GOOS=windows GOARCH=amd64 go build -buildvcs=false -tags testnet -o galbend-testnet.exe ./cmd/galbend
```

### Private files

A private file gives access only to the current user, `SYSTEM` and
`Administrators`, which play the role of root. The daemon creates its keys,
wallets and logs that way in any directory. The files that you create inherit
the permissions of their directory, and `%LOCALAPPDATA%` is normally private:

```powershell
$dir = "$env:LOCALAPPDATA\Galben\private"
New-Item -ItemType Directory -Force $dir | Out-Null

# Wallet password, without a trailing newline.
$secure = Read-Host -AsSecureString "Wallet password"
$plain = [System.Net.NetworkCredential]::new("", $secure).Password
[IO.File]::WriteAllText("$dir\wallet-password", $plain)

# One random token per RPC permission.
$tokens = @{}
$rng = [Security.Cryptography.RandomNumberGenerator]::Create()
foreach ($role in "read", "stop", "mining", "wallet", "spend") {
    $bytes = [byte[]]::new(32)
    $rng.GetBytes($bytes)
    $tokens[$role] = -join ($bytes | ForEach-Object { $_.ToString("x2") })
}
[IO.File]::WriteAllText("$dir\rpc-credentials.json", ($tokens | ConvertTo-Json -Compress))
```

Do not write these files with `>` or `Set-Content`. They can add a newline or a
byte order mark, which makes the content invalid.

Anywhere else, make the directory private before creating anything in it. The
`*S-1-…` identifiers are `SYSTEM` and `Administrators` in every language:

```powershell
icacls D:\galben /inheritance:r /grant:r "$(whoami):(OI)(CI)F" "*S-1-5-18:(OI)(CI)F" "*S-1-5-32-544:(OI)(CI)F"
```

To correct a single file:

```powershell
icacls "FILE_PATH" /inheritance:r /grant:r "$(whoami):F" "*S-1-5-18:F" "*S-1-5-32-544:F"
```

### Run on Windows

Create a wallet:

```powershell
.\galbend-testnet.exe --wallet --wallet-action create `
  --wallet-file "$dir\main.wallet" --wallet-password-file "$dir\wallet-password" `
  --wallet-recovery-file "$dir\main.recovery" --log-level info
```

Run a node with the wallet and the RPC:

```powershell
.\galbend-testnet.exe --tx-index --address-index `
  --wallet --wallet-file "$dir\main.wallet" --wallet-password-file "$dir\wallet-password" `
  --wallet-control-signals `
  --rpc --rpc-socket "\\.\pipe\galbend-testnet" --rpc-credentials-file "$dir\rpc-credentials.json" `
  --log-level info
```

To mine, add
`--mining --mining-address PAYOUT_ADDRESS --miner-path ..\galben-miner\target\release\galben-miner.exe`.

Lock the wallet from another terminal of the same user. To unlock it, replace
`lock` with `unlock`:

```powershell
$id = (Get-Process galbend-testnet).Id
[Threading.EventWaitHandle]::OpenExisting("Global\galbend-$id-wallet-lock").Set()
```

### Query the RPC from PowerShell

```powershell
function Invoke-Galben($method, $token) {
    $body = '{"version":1,"method":"' + $method + '"}'
    $request = "POST /v1/rpc HTTP/1.1`r`nHost: local`r`nAuthorization: Bearer $token`r`n" +
        "Content-Type: application/json`r`nContent-Length: $($body.Length)`r`nConnection: close`r`n`r`n$body"
    $pipe = [IO.Pipes.NamedPipeClientStream]::new(".", "galbend-testnet", [IO.Pipes.PipeDirection]::InOut)
    try {
        $pipe.Connect(3000)
        $bytes = [Text.Encoding]::ASCII.GetBytes($request)
        $pipe.Write($bytes, 0, $bytes.Length)
        [IO.StreamReader]::new($pipe).ReadToEnd()
    } finally { $pipe.Dispose() }
}

$tokens = Get-Content "$env:LOCALAPPDATA\Galben\private\rpc-credentials.json" -Raw | ConvertFrom-Json
Invoke-Galben "status" $tokens.read
Invoke-Galben "stop" $tokens.stop
```

The last line closes the daemon in the normal order.

### Windows limitations

- Closing the console window leaves only a few seconds to finish. Use Ctrl+C or
  the RPC `stop` method.
- A `--data-dir` outside the user profile inherits the permissions of its
  location. New keys are private, but the database and the blocks are not. Apply
  `icacls` to the directory.
- An existing `mining.seed` or log file in a shared directory is rejected.
  Correct its permissions with `icacls`. Do not delete `mining.seed`, because
  that changes the block signer.
- Log rotation fails if another program keeps the file open and does not allow
  renaming it. The daemon then disables the file and continues on stderr.

## Testing

Run both build profiles from this directory:

```sh
go test ./...
go test -tags testnet ./...
```

The testnet profile contains most integration tests. Set
`GALBEN_TEST_MINER_PATH` to the absolute path of the release worker to enable
the `TestRust` tests, which run a real child process. The tests for physical
GPUs also need `GALBEN_TEST_OPENCL_DEVICE` with a device index.

```sh
GALBEN_TEST_MINER_PATH=/absolute/path/galben-miner \
  go test -tags testnet -count=1 -v -run '^TestRust' ./internal/...
```

## Start a p2p node with docker

mainnet

```bash
docker run -d \
  --name galben-mainnet \
  --restart unless-stopped \
  -p 28444:28444/tcp \
  -p 28444:28444/udp \
  --mount type=bind,src="$(pwd)/galbend",dst=/usr/local/bin/galbend,readonly \
  --mount type=bind,src=/var/lib/galben,dst=/var/lib/galben \
  debian:13-slim \
  /usr/local/bin/galbend \
    --data-dir /var/lib/galben \
    --node=true \
    --wallet=false \
    --mining=false \
    --rpc=false \
    --p2p-port 28444 \
    --prune-gib 5 \
    --log-level info
```

testnet

```bash
docker run -d \
  --name galben-testnet \
  --restart unless-stopped \
  -p 28445:28445/tcp \
  -p 28445:28445/udp \
  --mount type=bind,src="$(pwd)/galbend-testnet",dst=/usr/local/bin/galbend-testnet,readonly \
  --mount type=bind,src=/var/lib/galben,dst=/var/lib/galben \
  debian:13-slim \
  /usr/local/bin/galbend-testnet \
    --data-dir /var/lib/galben \
    --node=true \
    --wallet=false \
    --mining=false \
    --rpc=false \
    --p2p-port 28445 \
    --prune-gib 5 \
    --log-level info
```

## License

Released into the public domain under the Unlicense. See [LICENSE](LICENSE) for details.
