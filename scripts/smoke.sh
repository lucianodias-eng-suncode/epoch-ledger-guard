#!/usr/bin/env bash
# End to end on a clean machine: build, lose an answer, reconcile, audit.
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
exe=""; [ "${OS:-}" = "Windows_NT" ] && exe=".exe"
pids=()
cleanup() {
  for p in "${pids[@]:-}"; do kill "$p" 2>/dev/null || true; done
  sleep 1
  rm -rf "$work" || true
}
trap cleanup EXIT

for c in ./cmd/guardd ./cmd/guardctl ./examples/flaky-bank; do
  go build -o "$work/$(basename "$c")$exe" "$c"
done
cp deploy/guard.example.json "$work/guard.json"
cd "$work"
./flaky-bank$exe >bank.log 2>&1 & pids+=($!)
./guardd$exe -config guard.json >guardd.log 2>&1 & pids+=($!)
for _ in $(seq 1 100); do curl -fsS http://127.0.0.1:8787/healthz >/dev/null 2>&1 && break; sleep 0.1; done

pay() {
  curl -sS http://127.0.0.1:8787/v1/ops/pay -H 'X-Tenant-Id: acme' -H "X-Aggregate-Id: order-$1" \
    -H "Idempotency-Key: pay-$1" -H 'X-Fencing-Epoch: 1' -d '{"cents":1999}'
}
first=$(pay 1)
echo "first answer : $first"
case "$first" in *UNCERTAIN*) ;; *) echo "expected UNCERTAIN"; exit 1 ;; esac
for _ in $(seq 1 100); do again=$(pay 1); case "$again" in *COMPLETED*) break ;; esac; sleep 0.1; done
echo "after probe  : $again"
case "$again" in *COMPLETED*) ;; *) echo "never completed"; exit 1 ;; esac
booked=$(curl -sS http://127.0.0.1:9000/booked | tr -d '\r\n')
echo "bank booked  : $booked"
[ "$booked" = '{"pay-1":1}' ] || { echo "booked more than once"; exit 1; }

./guardctl$exe export >log.ndjson
head=$(./guardctl$exe head | tr -d '\r' | cut -d' ' -f2)
./guardctl$exe verify log.ndjson -head "$head"
echo "SMOKE OK"
