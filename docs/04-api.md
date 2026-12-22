# API

## Submit an operation

`POST /v1/ops/{route}`

| Header | Value |
|---|---|
| `X-Tenant-Id` | 1-128 characters of `A-Z a-z 0-9 . _ : -` |
| `X-Aggregate-Id` | same rule: the thing being changed (an order, an account) |
| `Idempotency-Key` | same rule: one per intended action |
| `X-Fencing-Epoch` | integer from 0 to 9007199254740991 |
| `Authorization` | `Bearer <token>` when a token is configured |

Body: one JSON value, up to 1 MiB. Answer:

```json
{"state":"COMPLETED","downstream_status":200,"note":""}
```

| State | HTTP | What the caller should do |
|---|---|---|
| `COMPLETED` | 200 | Done |
| `PENDING`, `IN_FLIGHT`, `UNCERTAIN` | 202 | Ask again later with the **same** key and body |
| `FAILED` | 502 | The downstream refused it |
| `QUARANTINED` | 409 | A person must decide |
| `SUPERSEDED` | 412 | A newer worker took over |
| `DROPPED` | 410 | A person discarded it |

Errors: 400 invalid request, 401 bad token, 412 stale epoch, 413 body too large, 421 non-local `Host` without a token, 422 key reused with a different request, 503 the ledger could not record it (retry with the same key).

`GET /healthz` answers `{"status":"ok"}`.

## Signed webhooks

`POST /v1/webhooks/{route}`, same headers, plus:

```
X-Guard-Signature: t=<unix seconds>,v1=<hex HMAC-SHA256>
```

The signed text is `t`, route, tenant, aggregate, key and epoch, each followed by `\n`, then the raw body. The clock may differ by up to 5 minutes. A test vector is in [`testdata/webhook-vector.json`](../testdata/webhook-vector.json).

## Clients

Go:

```go
c := &guardclient.Client{BaseURL: "http://127.0.0.1:8787", Retries: 2}
res, err := c.Submit(ctx, guardclient.Request{Route: "pay", Tenant: "acme",
	Aggregate: "order-1", Key: "pay-1", Epoch: 1, Body: []byte(`{"cents":1999}`)})
```

Python:

```python
from epoch_ledger_guard import Client
result = Client("http://127.0.0.1:8787").submit("pay", "acme", "order-1", "pay-1", 1, b'{"cents":1999}')
```

TypeScript:

```ts
import { submit } from "./index.ts";
const result = await submit("http://127.0.0.1:8787",
  { route: "pay", tenant: "acme", aggregate: "order-1", key: "pay-1", epoch: 1, body: '{"cents":1999}' });
```

A returned result is not success: read `state`.
