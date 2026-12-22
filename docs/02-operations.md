# Operations

## Configuration

```json
{
  "listen": "127.0.0.1:8787",
  "db": "guard.db",
  "timeout": "10s",
  "backoff": "2s",
  "routes": {
    "pay": {
      "url": "https://bank.example/pay",
      "probe_url": "https://bank.example/status",
      "auth_env": "BANK_AUTHORIZATION"
    }
  }
}
```

| Field | Meaning |
|---|---|
| `listen` | Address. Anything beyond loopback requires `GUARD_API_TOKEN` |
| `db` | Ledger file. One daemon per file (a lock enforces it) |
| `timeout` | Limit for each downstream call |
| `backoff` | First wait before looking at an unknown outcome; doubles each attempt |
| `routes.*.url` | Where the operation is POSTed. Redirects are never followed |
| `routes.*.probe_url` | `GET ?key=..&tenant=..` must answer `{"applied":true}` or `{"applied":false}` |
| `routes.*.idempotent` | Only if the downstream really deduplicates by `Idempotency-Key` |
| `routes.*.auth_env` | Name of the variable holding the `Authorization` header value |

Unknown fields are an error, so a typo does not silently change behaviour.

## Environment

| Variable | Use |
|---|---|
| `GUARD_API_TOKEN` | Bearer token for `/v1/ops/` |
| `GUARD_WEBHOOK_SECRET` | Enables `/v1/webhooks/` |

## The probe is the important part

Answer `applied: false` only when the key was never applied **and cannot still be applied**. If your system cannot promise that, have the probe answer with an error while unsure: the guard waits.

A route with neither `probe_url` nor `idempotent` never resends. Unknown outcomes stay `UNCERTAIN` until a person resolves them.

## Daily commands

```bash
guardctl -db guard.db list UNCERTAIN
guardctl -db guard.db list QUARANTINED
guardctl -db guard.db approve TENANT KEY            # accept the new shape and send
guardctl -db guard.db drop TENANT KEY               # discard
guardctl -db guard.db resolve TENANT KEY applied    # or: refused
guardctl -db guard.db head                          # store this elsewhere
guardctl -db guard.db export > log.ndjson
guardctl verify log.ndjson -head HASH
```

`approve` changes the contract of the whole route to the shape of that request. Read the drift report first.

## Containers

```bash
GUARD_API_TOKEN=pick-a-long-token docker compose -f deploy/compose.yaml up --build
```

The image is distroless, runs as non-root, with a read-only file system and no capabilities. The port is published on the host's loopback only.

## Backups

Stop the daemon and copy the database with its `-wal` file, or use the SQLite online backup. Restoring an old copy forgets newer keys and fences: reconcile with the downstream before accepting traffic again.
