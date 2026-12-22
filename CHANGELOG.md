# Changelog

## Unreleased

- Hardening: log lines are kept on one line, downstream addresses must be http(s), and the TypeScript client no longer uses a backtracking expression on the base address.

## 0.1.0 - December 2026

First public version.

- Sidecar daemon `guardd` and operator tool `guardctl`.
- SQLite/WAL outbox with a hash-chained, append-only audit log.
- Idempotency keys, fencing epochs, probe-based reconciliation, contract drift quarantine.
- Signed webhook intake (HMAC-SHA256).
- Go, Python and TypeScript clients.
- Container files, static log verifier (checked on Android and iPhone browser engines), kill -9 chaos test.
