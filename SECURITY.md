# Security Policy

## Reporting a Vulnerability

If you find a security issue in FlightDeck, please **do not** open a public GitHub issue.

Instead, report it privately via GitHub's **Security Advisories** ("Report a vulnerability" on the repository's **Security** tab) so we can investigate and ship a fix before details are public.

Include:
- A clear description of the issue and potential impact.
- Steps to reproduce or a minimal proof of concept.
- The `flightdeck --version` and OS/architecture you tested on.

## Supported Versions

Security fixes are applied to the latest `main` branch and included in the next release.

## Security Design Notes

A few things FlightDeck already enforces by default:
- `flightdeck web` binds strictly to `127.0.0.1` (loopback) and relies on `tailscale serve` for tailnet access; `flightdeck doctor` flags public Tailscale Funnels.
- `flightdeck grant` uses host-scoped HMAC-signed manifests (`0600` key) to enforce role, task, and file-ownership boundaries in `PreToolUse` hooks.
- Ephemeral port leases (`FLIGHTDECK_PORT_*`) enforce loopback-only binds unless explicitly overridden.
