// Client for a running guardd. No dependencies; Node 22.18+ or any runtime with fetch.

export interface Submission {
  route: string;
  tenant: string;
  aggregate: string;
  key: string;
  epoch: number;
  body: string;
}

export interface Result {
  httpStatus: number;
  state: string;
  downstreamStatus: number;
  note: string;
}

export class GuardError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(`guard: HTTP ${status}: ${message}`);
    this.name = new.target.name;
    this.status = status;
  }
}
/** The fencing epoch is stale: another worker took over. */
export class Fenced extends GuardError {}
/** The idempotency key was already used with a different request. */
export class Conflict extends GuardError {}

export interface Options {
  token?: string;
  timeoutMs?: number;
  retries?: number;
}

/**
 * Sends one mutation. Repeating after a failure is safe: the key deduplicates.
 * Resolving does not mean the downstream applied it: read `state`.
 */
export async function submit(baseUrl: string, s: Submission, options: Options = {}): Promise<Result> {
  const { token = "", timeoutMs = 30_000, retries = 2 } = options;
  const headers: Record<string, string> = {
    "Content-Type": "application/json",
    "X-Tenant-Id": s.tenant,
    "X-Aggregate-Id": s.aggregate,
    "Idempotency-Key": s.key,
    "X-Fencing-Epoch": String(s.epoch),
  };
  if (token) headers["Authorization"] = `Bearer ${token}`;
  let end = baseUrl.length;
  while (end > 0 && baseUrl[end - 1] === "/") end--;
  const url = `${baseUrl.slice(0, end)}/v1/ops/${encodeURIComponent(s.route)}`;
  let last: unknown;
  for (let attempt = 0; attempt <= retries; attempt++) {
    if (attempt > 0) await new Promise((done) => setTimeout(done, 200 * attempt));
    let response: Response;
    try {
      response = await fetch(url, { method: "POST", headers, body: s.body, redirect: "error", signal: AbortSignal.timeout(timeoutMs) });
    } catch (error) {
      last = error;
      continue;
    }
    type Answer = { state?: string; downstream_status?: number; note?: string; error?: string };
    const answer = (await response.json().catch(() => null)) as Answer | null;
    if (answer === null || typeof answer !== "object") throw new GuardError(response.status, "unreadable response body");
    const message = answer.error ?? answer.note ?? "";
    if (response.status === 503) {
      last = new GuardError(503, message);
      continue;
    }
    if (response.status === 412) throw new Fenced(412, message);
    if (response.status === 422) throw new Conflict(422, message);
    if (answer.error !== undefined) throw new GuardError(response.status, message);
    return { httpStatus: response.status, state: answer.state ?? "", downstreamStatus: answer.downstream_status ?? 0, note: answer.note ?? "" };
  }
  throw last;
}

/** Builds the X-Guard-Signature header of a webhook delivery. */
export async function sign(secret: string, s: Submission, timestamp = Math.floor(Date.now() / 1000)): Promise<string> {
  const encoder = new TextEncoder();
  const key = await crypto.subtle.importKey("raw", encoder.encode(secret), { name: "HMAC", hash: "SHA-256" }, false, ["sign"]);
  const message = [timestamp, s.route, s.tenant, s.aggregate, s.key, s.epoch].join("\n") + "\n" + s.body;
  const mac = new Uint8Array(await crypto.subtle.sign("HMAC", key, encoder.encode(message)));
  return `t=${timestamp},v1=${Array.from(mac, (b) => b.toString(16).padStart(2, "0")).join("")}`;
}
