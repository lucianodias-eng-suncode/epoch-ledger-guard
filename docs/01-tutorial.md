# Start here: your first protected payment

No distributed systems background needed. About 15 minutes.

## 1. The idea in one story

You pay at a shop. The card machine freezes. Did the money leave your account? A careless cashier charges again. A careful one checks the bank statement first. This program is the careful cashier.

## 2. Words you will meet

| Word | Plain meaning |
|---|---|
| Sidecar | A small program that runs next to yours and handles one job |
| Idempotency key | A name you give one action, so asking twice means doing it once |
| Fencing epoch | A number that grows each time a new worker takes over; old numbers are refused |
| Probe | A question to the other system: "did you apply key X?" |
| Ledger | A notebook you only add lines to |
| Contract drift | The data suddenly has a different shape |

## 3. Start the pretend bank and the guard

Open three terminals in the project folder.

Terminal 1, a bank that books every payment but "loses" one answer in three, starting with the first:

```bash
go run ./examples/flaky-bank
```

Terminal 2, the guard:

```bash
go run ./cmd/guardd -config deploy/guard.example.json
```

## 4. Pay

Terminal 3:

```bash
curl -sS http://127.0.0.1:8787/v1/ops/pay \
  -H 'X-Tenant-Id: acme' -H 'X-Aggregate-Id: order-1' \
  -H 'Idempotency-Key: pay-1' -H 'X-Fencing-Epoch: 1' \
  -d '{"cents":1999}'
```

The first answer is `"state":"UNCERTAIN"`: the bank booked it and hung up. Run the same command again after a moment. Now it says `"state":"COMPLETED"`: the guard asked the bank and got a yes.

Check that the bank booked it once:

```bash
curl -sS http://127.0.0.1:9000/booked
# {"pay-1":1}
```

## 5. Try to break it

- **Same key, different amount.** Change `1999` to `5000`. You get HTTP 422: a key means one request.
- **Old worker.** Send `pay-2` with `X-Fencing-Epoch: 5`, then `pay-3` for the same order with epoch `4`. The second gets HTTP 412.
- **Changed shape.** Send a new key with `{"amount":1999}`. You get HTTP 409 and nothing is sent. Look at it and decide:

```bash
go run ./cmd/guardctl list QUARANTINED
go run ./cmd/guardctl drop acme <key>
```

## 6. Read the notebook

```bash
go run ./cmd/guardctl export > log.ndjson
go run ./cmd/guardctl verify log.ndjson
```

Edit one character of `log.ndjson` and verify again: it names the broken line.

## 7. Next

[Operations](02-operations.md) to run it, [Design and guarantees](03-design.md) to understand why it works and where it does not.
