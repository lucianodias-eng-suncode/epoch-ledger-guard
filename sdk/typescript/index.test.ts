import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createServer } from "node:http";
import { test } from "node:test";
import { Conflict, Fenced, GuardError, sign, submit } from "./index.ts";

const vector = JSON.parse(readFileSync(new URL("../../testdata/webhook-vector.json", import.meta.url), "utf8"));

test("signature matches the shared vector", async () => {
  assert.equal(await sign(vector.secret, vector, vector.timestamp), vector.signature);
});

test("submit: retry on 503 and typed errors", async () => {
  let calls = 0;
  const server = createServer((request, response) => {
    calls++;
    const key = request.headers["idempotency-key"];
    const [status, body] =
      key === "stale" ? [412, { error: "old" }]
      : key === "reused" ? [422, { error: "conflict" }]
      : key === "busy" && calls === 1 ? [503, { error: "retry" }]
      : [200, { state: "COMPLETED", downstream_status: 200, note: "" }];
    request.resume().on("end", () => response.writeHead(status as number).end(JSON.stringify(body)));
  });
  await new Promise<void>((done) => server.listen(0, "127.0.0.1", done));
  const address = server.address() as { port: number };
  const base = `http://127.0.0.1:${address.port}///`;
  const one = (key: string) => submit(base, { route: "pay", tenant: "t", aggregate: "a", key, epoch: 1, body: "{}" });
  try {
    assert.equal((await one("busy")).state, "COMPLETED");
    assert.equal(calls, 2);
    await assert.rejects(one("stale"), Fenced);
    await assert.rejects(one("reused"), Conflict);
  } finally {
    server.close();
    server.closeAllConnections();
  }
});

test("submit: an answer that is not JSON is a GuardError", async () => {
  const server = createServer((request, response) => {
    request.resume().on("end", () => response.writeHead(404).end("not found"));
  });
  await new Promise<void>((done) => server.listen(0, "127.0.0.1", done));
  const { port } = server.address() as { port: number };
  try {
    await assert.rejects(submit(`http://127.0.0.1:${port}`, { route: "pay", tenant: "t", aggregate: "a", key: "k", epoch: 1, body: "{}" }), GuardError);
  } finally {
    server.close();
    server.closeAllConnections();
  }
});
