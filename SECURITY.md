# Security

## Reporting a vulnerability

Report it privately to contact@digitalprojects.dev. Please include the steps to reproduce, the affected commit and the impact you see. Do not open a public issue first. Reports are answered in good faith. There is no bug bounty program.

## Supported versions

Only the latest commit on `main` is maintained.

## Scope

In scope: `cmd/`, `internal/`, `sdk/`, `deploy/`, `scripts/` and `site/`.

Out of scope (documented limits, not vulnerabilities): see [what it does not guarantee](docs/03-design.md#what-it-does-not-guarantee).

## Running it safely

- Keep the default `127.0.0.1` listener. To listen elsewhere you must set `GUARD_API_TOKEN`; put TLS in front, the daemon speaks plain HTTP.
- One token gives access to every tenant: run one daemon per trust domain.
- Secrets come only from environment variables, never from the configuration file.
- The ledger file holds request bodies until their outcome is known. Protect it like the data itself.
- Keep the chain head (`guardctl head`) somewhere else, or a rewritten log cannot be detected.
