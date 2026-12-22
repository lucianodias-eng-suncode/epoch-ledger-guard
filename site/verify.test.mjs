import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { GENESIS, verify } from "./verify.js";
import { footerYear } from "./year.js";

// Written by the Go program itself; the Go tests check the same file.
const good = readFileSync(new URL("../testdata/sample-log.ndjson", import.meta.url), "utf8");
const lines = good.trimEnd().split("\n");

test("accepts the log the daemon wrote", async () => {
  const { events, head } = await verify(good);
  assert.equal(events, lines.length);
  assert.equal(head, JSON.parse(lines.at(-1)).hash);
  assert.equal((await verify(good.replaceAll("\n", "\r\n"))).head, head);
  assert.deepEqual(await verify(""), { events: 0, head: GENESIS });
});

test("refuses every kind of tampering", async () => {
  const bad = {
    changed: good.replace('"key":"pay-1"', '"key":"pay-9"'),
    removed: [lines[0], ...lines.slice(2)].join("\n"),
    reordered: [lines[1], lines[0], ...lines.slice(2)].join("\n"),
    duplicate: good.replace('"seq":1,', '"seq":1,"seq":1,'),
    extra: good.replace('"seq":1,', '"seq":1,"admin":1,'),
    casing: good.replace('"key":', '"Key":'),
    fraction: good.replace('"seq":1,', '"seq":1.0,'),
    nested: good.replace('"seq":1,', '"seq":{},'),
    garbage: good + "oops\n",
    blank: good + "\n",
    proto: good.replace('"seq":1,', '"__proto__":1,'),
  };
  for (const [name, log] of Object.entries(bad)) await assert.rejects(verify(log), undefined, name);
});

test("the footer year only moves forward", () => {
  assert.equal(footerYear("2026", new Date(2027, 0, 1)), 2027);
  assert.equal(footerYear("2026", new Date(2001, 0, 1)), 2026);
});
