# Design and guarantees

For readers who want to check the reasoning.

## Model

One daemon, one SQLite database, many downstream HTTP services. Messages can be lost, delayed or answered ambiguously. The daemon can be killed at any instant. Storage honours `fsync`. Byzantine behaviour of the host is out of scope.

It is well known that no protocol can guarantee agreement between two parties over a channel that may lose messages (the Two Generals problem). So "exactly once" cannot come from the sender alone. It comes from the sender **plus** a receiver that can answer a question or deduplicate. The guard makes that split explicit.

## Invariants

1. **Write before send.** A transition to `IN_FLIGHT` is committed with `synchronous=FULL` before the request is written to the network. After a crash, anything `IN_FLIGHT` becomes `UNCERTAIN`.
2. **No blind replay.** An `UNCERTAIN` operation is sent again only if its probe answered `applied: false`, or its route is declared idempotent and has no probe.
3. **No hidden replay.** Go's HTTP transport may resend a request carrying `Idempotency-Key` when a reused connection breaks. The guard removes `GetBody` to disable that, and a test proves it.
4. **Fencing.** For each (tenant, aggregate) the largest epoch accepted is stored. Older requests are refused, and an older operation not yet sent becomes `SUPERSEDED`.
5. **Final states stay final.** `COMPLETED`, `FAILED`, `SUPERSEDED` and `DROPPED` are never overwritten.
6. **Append-only log.** SQL triggers refuse `UPDATE` and `DELETE` on events.

## Classification of answers

| Downstream result | State |
|---|---|
| Connection could not be opened | `PENDING` (not sent) |
| 2xx | `COMPLETED` |
| 4xx except 408, 409, 425, 429 | `FAILED` |
| Everything else, including 3xx, 5xx, timeouts and resets | `UNCERTAIN` |

## Canonical form

A body is parsed as one JSON value and rewritten with sorted keys, no insignificant space and numbers exactly as written (no rounding through floating point). Duplicate keys, invalid UTF-8, unpaired surrogates, U+FFFD, nesting beyond 64 and excessive field sets are refused. The SHA-256 of that form identifies the payload, and that form is what is forwarded.

## Contract drift

The first accepted body of a route defines its shape: a map from path to JSON type, without values. A later body is breaking if a path disappears or gains a different type. New fields are allowed; `null` is compatible with any type.

## The hash chain

```
hash = SHA-256( prev_hash \n seq \n ts \n type \n tenant \n aggregate \n key \n epoch \n payload_hash \n detail )
```

The first `prev_hash` is 64 zeros. No field may contain a newline, so the field boundaries are unambiguous. The chain detects edits, reordering and gaps. It does **not** by itself detect a log rewritten from the start or cut at the end: compare with a head stored elsewhere. It is not a signature.

## Evidence

- A chaos test kills the real daemon repeatedly (`kill -9`) while a downstream loses, delays and refuses requests, then checks that no key was applied twice. CI runs several seeds. A passing run is evidence, not a proof.
- A fuzz test attacks the JSON parser.
- The web verifier and the Go verifier are tested on the same data.

## What it does not guarantee

- The probe must answer `applied: false` only if the request can never be applied later.
- A request still travelling after the grace period, followed by a resend, can be applied twice by a downstream that does not deduplicate.
- An older operation already on the wire can land after a newer epoch. The downstream must compare `X-Fencing-Epoch` if that matters.
- A `SUPERSEDED` operation that was `UNCERTAIN` may already have been applied.
- The fence advances when a request is accepted, even if it is then quarantined.
- The same key sent again with a newer epoch returns the first operation; the epoch is not updated.
- There is no ordering between operations of one aggregate.
- 409 or 429 on a route without a probe stays `UNCERTAIN` until a person resolves it (unless the route is declared idempotent).
- The first request of a route defines its contract: send a correct one first.
- The body is forwarded in canonical form, so a signature computed over the original bytes will not match.
- Reconciliation is sequential: one slow downstream delays the others.
- One token covers all tenants.

## Ideas to study

Outbox pattern; idempotent receivers; fencing tokens for lease-based locks; write-ahead logging; hash-linked logs; the Two Generals problem.

Open questions for a thesis or a contribution: per-aggregate ordering without blocking unrelated work; an external witness for the chain head; a formal model of the state machine (for example in TLA+) to check invariants 2 and 4 under all interleavings.
