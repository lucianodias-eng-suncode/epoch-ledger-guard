# epoch-ledger-guard

**Documents, English · Português · Français:** [Project brief](epoch-ledger-guard-dec-2026.pdf) · [User manual](docs/epoch-ledger-guard-manual-dec-2026.pdf) · [Quick guide](docs/epoch-ledger-guard-quick-guide-dec-2026.pdf)

**Stop double charges. A sidecar that records every mutation before sending it, and never blindly repeats one whose outcome is unknown.**

[![CI](https://github.com/lucianodias-eng-suncode/epoch-ledger-guard/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/lucianodias-eng-suncode/epoch-ledger-guard/actions/workflows/ci.yml) [![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

> **MVP kit:** [download the zip](https://github.com/lucianodias-eng-suncode/epoch-ledger-guard/releases/latest/download/epoch-ledger-guard.zip) · **[Start here](docs/01-tutorial.md)** · [Operations](docs/02-operations.md) · [Design and guarantees](docs/03-design.md) · [API](docs/04-api.md)

## The problem

Your service calls a payment, stock or booking API. The connection drops before the answer arrives. Did it happen? Retry, and you may charge twice. Do not retry, and you may never charge at all.

## What the guard does

1. **Writes first, sends second.** Every request is committed to a SQLite ledger (WAL, fsync) before any byte leaves.
2. **Deduplicates** by tenant and idempotency key.
3. **Rejects stale workers** with a fencing epoch per aggregate.
4. **Probes instead of guessing.** A lost answer becomes `UNCERTAIN`; the guard asks the downstream whether it applied the key.
5. **Quarantines contract drift.** A body that loses a field or changes a type waits for a person.
6. **Keeps a hash-chained audit log** that anyone can verify, on the command line or in the browser.

```mermaid
stateDiagram-v2
  [*] --> PENDING: admitted
  [*] --> QUARANTINED: contract drift
  QUARANTINED --> PENDING: approve
  QUARANTINED --> DROPPED: drop
  PENDING --> IN_FLIGHT: committed, then sent
  PENDING --> SUPERSEDED: newer epoch
  IN_FLIGHT --> COMPLETED: 2xx
  IN_FLIGHT --> FAILED: refused
  IN_FLIGHT --> UNCERTAIN: no clear answer
  IN_FLIGHT --> PENDING: never connected
  UNCERTAIN --> COMPLETED: probe says applied
  UNCERTAIN --> IN_FLIGHT: probe says not applied
  UNCERTAIN --> SUPERSEDED: newer epoch
```

## Quick start

Requires Go 1.25 or newer, a C compiler (SQLite is built with CGO), curl and Bash.

```bash
git clone https://github.com/lucianodias-eng-suncode/epoch-ledger-guard
cd epoch-ledger-guard
bash scripts/smoke.sh
```

The script starts a pretend bank that loses answers, pays through the guard, shows the reconciliation and verifies the audit log. It ends with `SMOKE OK`.

With Docker: `GUARD_API_TOKEN=pick-a-long-token docker compose -f deploy/compose.yaml up --build`

## Clients

| Language | Path | Needs |
|---|---|---|
| Go | [`sdk/go`](sdk/go) | standard library |
| Python | [`sdk/python`](sdk/python) | 3.9+, standard library |
| TypeScript | [`sdk/typescript`](sdk/typescript) | Node 22.18+ or any runtime with `fetch` |

## Tests

```bash
go test ./...                                              # unit, hostile input, concurrency, kill -9
cd sdk/python && python3 -B -m unittest -v; cd ../..
cd sdk/typescript && node --test index.test.ts; cd ../..
node --test site/verify.test.mjs                           # browser verifier agrees with the Go one
```

CI runs on Linux, macOS (Intel) and Windows, and builds the containers on Linux.

## Limits

Read [Design and guarantees](docs/03-design.md#what-it-does-not-guarantee) before using it with real money. In short: it cannot give exactly-once delivery by itself; it needs an honest probe or an idempotent downstream; one daemon owns one ledger; it does not order requests of the same aggregate.

## Verify the download

```bash
sha256sum -c SHA256SUMS
gh attestation verify epoch-ledger-guard.zip --repo lucianodias-eng-suncode/epoch-ledger-guard
```

## About

SUN CODE .dev Solutions. A free, technological and educational project, open to dialogue: contact@digitalprojects.dev. Provided as is, under the MIT license.
