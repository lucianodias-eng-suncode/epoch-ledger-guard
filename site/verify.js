// The same rules as `guardctl verify`, in the browser. Nothing leaves your machine.

export const GENESIS = "0".repeat(64);

const STRINGS = ["ts", "type", "tenant", "aggregate", "key", "payload_hash", "detail", "prev_hash", "hash"];
const INTEGERS = ["seq", "epoch"];
const TOKEN = /"(?:[^"\\\u0000-\u001f]|\\.)*"|[{}[\]:,]|[^"{}[\]:,\s]+|[ \t\r]+/y;

function tokens(line) {
  const out = [];
  TOKEN.lastIndex = 0;
  while (TOKEN.lastIndex < line.length) {
    const match = TOKEN.exec(line);
    if (!match) throw new Error("not valid JSON");
    if (match[0].trim() !== "") out.push(match[0]);
  }
  return out;
}

// A flat object with exactly the known keys: no duplicate, missing, extra or
// differently cased field, so no two readers can see different events.
function decode(line) {
  const t = tokens(line);
  if (t[0] !== "{" || t.at(-1) !== "}" || (t.length - 1) % 4 !== 0) throw new Error("not a flat JSON object");
  const event = Object.create(null);
  for (let i = 1; i < t.length - 1; i += 4) {
    const [key, colon, value, next] = t.slice(i, i + 4);
    if (key[0] !== '"' || colon !== ":" || next !== (i + 3 === t.length - 1 ? "}" : ",")) throw new Error("not valid JSON");
    const name = JSON.parse(key);
    if (name in event) throw new Error(`duplicate field "${name}"`);
    if (INTEGERS.includes(name)) {
      if (!/^(0|-?[1-9]\d*)$/.test(value) || !Number.isSafeInteger(Number(value))) throw new Error(`"${name}" is not an integer`);
      event[name] = Number(value);
    } else if (STRINGS.includes(name)) {
      if (value[0] !== '"') throw new Error(`"${name}" is not a string`);
      const text = JSON.parse(value);
      if (!text.isWellFormed() || text.includes("\uFFFD")) throw new Error(`invalid character in "${name}"`);
      if (text.includes("\n")) throw new Error(`newline inside "${name}"`);
      event[name] = text;
    } else {
      throw new Error(`unexpected field "${name}"`);
    }
  }
  for (const name of [...STRINGS, ...INTEGERS]) {
    if (!(name in event)) throw new Error(`field "${name}" is missing`);
  }
  return event;
}

export async function digest(e) {
  const text = [e.prev_hash, e.seq, e.ts, e.type, e.tenant, e.aggregate, e.key, e.epoch, e.payload_hash, e.detail].join("\n");
  const sum = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(text));
  return Array.from(new Uint8Array(sum), (b) => b.toString(16).padStart(2, "0")).join("");
}

export async function verify(log) {
  const lines = log.split("\n");
  if (lines.at(-1) === "") lines.pop();
  let events = 0;
  let head = GENESIS;
  for (const line of lines) {
    let e;
    try {
      e = decode(line.replace(/\r$/, ""));
    } catch (error) {
      throw new Error(`line ${events + 1}: ${error.message}`);
    }
    if (e.seq !== events + 1) throw new Error(`line ${events + 1}: sequence ${e.seq}, expected ${events + 1}`);
    if (e.prev_hash !== head) throw new Error(`event ${e.seq}: previous hash does not match`);
    if (e.hash !== (await digest(e))) throw new Error(`event ${e.seq}: content was changed`);
    events = e.seq;
    head = e.hash;
  }
  return { events, head };
}
