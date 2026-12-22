"""Client for a running guardd. Standard library only, Python 3.9+."""

from __future__ import annotations

import hashlib
import hmac
import json
import time
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import dataclass


class GuardError(Exception):
    def __init__(self, status: int, message: str) -> None:
        super().__init__(f"guard: HTTP {status}: {message}")
        self.status = status


class Fenced(GuardError):
    """The fencing epoch is stale: another worker took over."""


class Conflict(GuardError):
    """The idempotency key was already used with a different request."""


@dataclass
class Result:
    http_status: int
    state: str
    downstream_status: int
    note: str


class Client:
    def __init__(self, base_url: str, token: str = "", timeout: float = 30.0, retries: int = 2) -> None:
        self.base_url = base_url.rstrip("/")
        self.token = token
        self.timeout = timeout
        self.retries = retries

    def submit(self, route: str, tenant: str, aggregate: str, key: str, epoch: int, body: bytes) -> Result:
        """Send one mutation. Repeating after a failure is safe: the key deduplicates.

        Returning does not mean the downstream applied it: read ``state``.
        """
        headers = {
            "Content-Type": "application/json",
            "X-Tenant-Id": tenant,
            "X-Aggregate-Id": aggregate,
            "Idempotency-Key": key,
            "X-Fencing-Epoch": str(epoch),
        }
        if self.token:
            headers["Authorization"] = "Bearer " + self.token
        url = f"{self.base_url}/v1/ops/{urllib.parse.quote(route, safe='')}"
        last: Exception | None = None
        for attempt in range(self.retries + 1):
            if attempt:
                time.sleep(0.2 * attempt)
            request = urllib.request.Request(url, data=body, headers=headers, method="POST")
            try:
                with urllib.request.urlopen(request, timeout=self.timeout) as response:
                    status, raw = response.status, response.read(65536)
            except urllib.error.HTTPError as error:
                status, raw = error.code, error.read(65536)
            except OSError as error:  # refused, reset, timed out
                last = error
                continue
            try:
                answer = json.loads(raw)
            except ValueError:
                raise GuardError(status, "unreadable response body") from None
            if not isinstance(answer, dict):
                raise GuardError(status, "unreadable response body")
            if status == 503:
                last = GuardError(status, answer.get("error", ""))
                continue
            if status == 412:
                raise Fenced(status, answer.get("error", answer.get("note", "")))
            if status == 422:
                raise Conflict(status, answer.get("error", ""))
            if "error" in answer:
                raise GuardError(status, answer["error"])
            return Result(status, answer["state"], answer["downstream_status"], answer["note"])
        assert last is not None
        raise last


def sign(secret: str, route: str, tenant: str, aggregate: str, key: str, epoch: int, body: bytes,
         timestamp: int | None = None) -> str:
    """Build the X-Guard-Signature header of a webhook delivery."""
    ts = str(int(time.time()) if timestamp is None else timestamp)
    head = "\n".join([ts, route, tenant, aggregate, key, str(epoch)]) + "\n"
    digest = hmac.new(secret.encode(), head.encode() + body, hashlib.sha256).hexdigest()
    return f"t={ts},v1={digest}"
