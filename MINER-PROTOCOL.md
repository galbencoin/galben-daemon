# Galben local miner protocol v1

The Go daemon owns the candidate, chain state, signing key and validation.
A single child searches for a nonce. The Go transport lives in
`internal/mineripc`. This specification and the mock worker define the
interface implemented by galben-miner, the Rust CPU/OpenCL worker. See README
for coordination and retry policy. The frame layout and job payloads are
unchanged; capability value 2 is added for a selected OpenCL GPU. Upgrade
worker and daemon together before using GPU or the updated auto mode.

## Process and framing

Launch a trusted executable directly without a shell. The production
launcher supplies only the public preferences `--backend auto|cpu|gpu`,
`--threads N` (CPU: 0 selects available parallelism, maximum 256), and
optionally `--device INDEX` (zero-based GPU index). It supplies no inherited
environment variables or extra file descriptors. Auto tries GPU then CPU
only if no explicit device was requested. No preferences are carried in frames. The child reads requests from stdin, writes responses
to stdout and sends diagnostics only to stderr. Flush each complete frame.
Do not start subprocesses or retain copies of these handles. The child
must terminate on stdin EOF, even if its search cannot be stopped. Process
isolation here is a protocol boundary, not an operating system sandbox.

All integers are unsigned and big-endian. There is no padding. Read exactly
the indicated bytes, even when a read splits an integer or combines frames.

| Offset | Width | Meaning |
|---:|---:|---|
| 0 | 4 | Length N of all bytes following this field |
| 4 | 1 | Protocol version, exactly 1 |
| 5 | 1 | Message type |
| 6 | 8 | Job ID, zero for session messages |
| 14 | N − 10 | Type-specific payload |

Require 10 ≤ N ≤ 2935 before allocation. The largest complete frame is
2939 bytes. Check the exact payload size and ID class for the type.
Reject unknown versions, types, capabilities and error codes. A truncated
field, invalid frame or unexpected direction terminates the session. Never
scan for a new frame boundary after an error.

## Messages

G denotes Go and W denotes the worker. A job ID is always nonzero.

| Type | Sender | ID | Payload | Expected outcome |
|---|---|---|---|---|
| 1 HELLO | G | 0 | Empty | First frame. W replies once with CAPABILITIES or ERROR |
| 2 CAPABILITIES | W | 0 | One byte: 1 for CPU, 2 for selected OpenCL GPU | G may send NEW_JOB or SHUTDOWN |
| 3 NEW_JOB | G | Job | 2925 challenge bytes | W starts work and reports STATS, SOLUTION or ERROR |
| 4 CANCEL_JOB | G | Job | Empty | Stop that search (GPU: finish the current bounded batch). No acknowledgement |
| 5 SOLUTION | W | Job | 16 nonce bytes | Stop that search. G receives one unverified candidate |
| 6 STATS | W | Job | uint64 cumulative hash attempts for this job | Informational only. No reply |
| 7 ERROR | W | 0 | One byte, 1 protocol, 2 backend/device unavailable, 3 internal failure | Fatal. W exits and G closes the session |
| 8 SHUTDOWN | G | 0 | Empty | Cancel any search, close stdout and exit with status 0 |

## Lifetime and ordering

Use one session owner and serialize calls. Start a fresh ID sequence per
child. IDs increase strictly, may skip values and never wrap. Start a new
session if exhausted. Only one job may be active. Cancel it before replacing
it unless it already returned a solution. W must handle CANCEL_JOB for an
already finished job as a no-op when the solution crossed the cancellation.
A stale cancellation must never cancel a newer search.

A capability identifies the selected backend, not a list of devices.
G rejects a CPU capability after an explicit GPU/device request or a GPU
capability after an explicit CPU request. An unavailable requested device
returns ERROR 2 and is not silently substituted. GPU startup (including
compilation and the device self-test) must meet the existing handshake
deadline. After a startup timeout or unexpected exit in auto mode without
a device, G requests `cpu` for later launches. GPU searches use finite
batches; a stuck driver is handled by the existing IPC timeout/kill policy,
not by changing job validity.

The first solution ends the active request. When reading for a later job,
G drops late STATS and SOLUTION frames with lower IDs, including duplicates.
A higher ID or a second handshake is fatal. Local ordering errors return
`ErrOrder` without sending a frame. While shutting down, discard in-flight
events up to the last issued ID. An unsolicited EOF or nonzero exit is a
failure. Call `Close` on every exit path to reap the direct child.

Allow five seconds for the complete handshake, each outbound request, each
`Next` call and the complete shutdown including exit. W must send STATS at
least once per second while its count increases, unless it returns a
solution first. W must not repeat a count: a search without progress has to
exceed the read deadline.
Stale events do not reset a read deadline. A timeout or parent cancellation
aborts the stream. An idle worker waits for input. No heartbeat is required
between jobs.

A job expires when the node clock reaches its activation timestamp. G owns
that clock. The coordinator must also retire jobs when `Ledger.Refresh`
signals a changed tip or an applicable mempool update. After receiving a
candidate, it must recheck the tip and the clock with `Ledger.CompleteFresh`.
A mempool update retires a job but does not invalidate its solution.
Transport deadlines never extend a job's lifetime. W follows cancellation
from G, including on test networks with a simulated clock. The transport
does not select jobs, validate consensus, sign, restart workers or relay blocks.

## Challenge and nonce

Copy `Job.Challenge()` verbatim. It is the serialized block header without
the final nonce. Offsets below are relative to the challenge.

| Offset | Bytes | Field |
|---:|---:|---|
| 0 | 1 | Block header version |
| 1 | 8 | Height |
| 9 | 64 | Previous block hash |
| 73 | 8 | Timestamp in Unix seconds |
| 81 | 8 | Activation timestamp in Unix seconds |
| 89 | 2592 | Public key |
| 2681 | 64 | First ASR block hash |
| 2745 | 48 | Activity proof |
| 2793 | 64 | Merkle root |
| 2857 | 4 | Transaction count |
| 2861 | 64 | PoW target |

Append the 16-byte big-endian uint128 nonce to the unchanged challenge.
Compute SHA3-512 over those 2941 bytes. Compare the digest and target as
unsigned big-endian integers. Only a digest strictly below the target
qualifies. The response contains just the nonce. G must verify the result
using its retained job and local signer. Never transmit a seed, private
key, signer, wallet credential, transaction body or signature to W.

## Interoperability vectors

Each line below is one hexadecimal frame, except the NEW_JOB prefix which
must be followed by the synthetic challenge. Start with 2925 zero bytes.
Set bytes 0, 8, 80, 88 and 2860 to decimal 1, 7, 100, 110 and 2 respectively.
Set bytes 2861 through 2924 to 0xff. This vector tests serialization only.

| Frame | Hex |
|---|---|
| HELLO | `0000000a01010000000000000000` |
| CAPABILITIES (CPU) | `0000000b0102000000000000000001` |
| CAPABILITIES (OpenCL GPU) | `0000000b0102000000000000000002` |
| NEW_JOB prefix | `00000b7701030000000000000001` |
| CANCEL_JOB | `0000000a01040000000000000001` |
| Second NEW_JOB prefix | `00000b7701030102030405060708` |
| STATS, 258 attempts | `00000012010601020304050607080000000000000102` |
| SOLUTION | `0000001a01050102030405060708000102030405060708090a0b0c0d0e0f` |
| SHUTDOWN | `0000000a01080000000000000000` |
| Alternative fatal ERROR | `0000000b0107000000000000000002` |

The expected digest for the synthetic challenge and the nonce in SOLUTION is
`7f7bd59c1207951e7acb03edbcef81f52d3d93e1f2edb582024eddcee8ee1f8c4f69bfe5f490988a863ac9bce804687154d04c1e5cc39bcbc1877409dab47db1`.
