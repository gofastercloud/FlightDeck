# The BorderSquirrel Constitution

BorderSquirrel (`bsq`) is a single-binary Go orchestrator for running AI engineering teams in persistent [Rex](https://www.superlogical.com/rex/docs) workspaces. This Constitution sets out the seven non-negotiable principles that govern every feature, Acorn cartridge, configuration knob, and pull request in the project.

---

## Article 1: Free & Open Source, Zero Compromises (The Golden Rule)

BorderSquirrel is released under the **MIT licence** ([LICENSE](LICENSE)), **100% self-hostable**, and built to run entirely on your own hardware.

- **Zero artificial limits:** No seat caps, no arbitrary worker ceilings, and no telemetry phone-home.
- **Zero paywalls or hosted gates:** No core capability is held back behind a hosted service, SaaS control plane, or paid tier. Every command — `bsq up`, `bsq verify-and-land`, `bsq mq`, `bsq watch`, `bsq web`, and `bsq acorn` — runs locally against your own `agy` or `claude` CLI and your own GitHub credentials.

---

## Article 2: Software Factory First, Always

Writing, verifying, and shipping great code is our primary mission.

- The core coding loop (`CoS → CTO → Builders → Blind Critic → Merge Queue`) exists to turn clear requirements into small, race-tested, reviewed pull requests.
- Everything else — domain Acorns (`--acorn`), scheduled OS timer runs ([docs/guides/scheduled-automation.md](docs/guides/scheduled-automation.md)), and the Tailscale approval PWA (`bsq web`) — is **strictly additive, opt-in, and invisible unless explicitly requested**. Omitting `--acorn` leaves the pure software factory completely untouched.

---

## Article 3: By Builders, For Builders

BorderSquirrel is shaped by real shipping pain: context rot at 200k tokens, bloated 3,000-line diffs, merge collisions between parallel agents, and noisy terminal prompts.

- **Dogfooded first:** Every workflow in `bsq` is used to build BorderSquirrel itself before release, backed by `.githooks/pre-push`, `bsq verify-and-land`, and `bsq retro`.
- **Throughput over theatre:** We optimise for real engineering throughput — isolated `workspace: "share"` git worktrees, small focused PRs, high prompt-cache hit rates, and clean CTO rotation (`cto`, `cto-2`) — never for one-off demos.

---

## Article 4: Lean Core, Minimal Error Surface

Complexity is the enemy of reliability.

- **Pure Go standard library:** `go.mod` carries zero external dependencies. No supply-chain bloat, no hidden runtime surprises, and one static binary across macOS and Linux (`amd64` and `arm64`).
- **One clear path:** All configuration resolves through one documented precedence order (CLI flag → `BSQ_*` env → `bsq.env` / `.bsq.env` → `~/.config/bsq/projects/<project>.env` → built-in default) rather than overlapping flags and knobs.
- **Small composable primitives:** Purpose-built panes and commands (`bsq dash`, `bsq prs`, `bsq tests`, `bsq ledger`, `bsq lint`, `bsq mq`, `bsq clip`) compose cleanly inside Rex instead of hiding behind a monolithic black box.

---

## Article 5: Mechanisms Over Prompt Hints

Scope, safety, verification, and cleanup are enforced **mechanically**, never left to polite reminders in a prompt.

- **Signed grants and port leases:** Host-signed `.bsq/worktree-grant.json` manifests (`bsq grant`) enforce role, task, and file-ownership globs in-process via `PreToolUse` hooks; per-worktree ephemeral port leases (`BSQ_PORT_*`) are reaped cleanly by `PGID` on teardown.
- **Fail-closed allowlists:** `bsq watch` enforces `BSQ_TRUSTED_ACTORS` and GitHub Timeline verification before acting on external issues or fork PRs. `acorn.json` rejects unrecognised fields (`DisallowUnknownFields()`), strips `.git/` via zero-execution staging on `bsq acorn install`, and enforces an unconditional credential denylist (`~/.ssh`, `~/.aws`, `.env*`, `/etc/shadow`, `id_rsa`, `id_ed25519`). Monotonic `--org-pack` and `bsq standards` rules may tighten constraints, never weaken them.
- **Blind Critics and bisecting merge queue:** Ephemeral zero-context Critics (`bsq review --mode critic`) evaluate diffs cold against the 6-axis rubric (`BLOCKING` vs `ADVISORY`) with anti-falsification revert checks. `bsq mq` runs `git merge-tree` conflict pre-checks, flaky-guarded binary bisect, and `--match-head-commit` TOCTOU guards before landing.
- **Crash-durable state and deterministic cleanup:** An append-only, CRC32-verified `.bsq/ledger.jsonl` (`bsq ledger`) with torn-tail repair, `<4k`-token Recovery Briefings on `bsq reset`, stall detection (`BSQ_STALL_TIMEOUT`), and deterministic post-merge worktree cleanup (`swarm kill`, `stale-worktree-reap`) keep long runs recoverable.

---

## Article 6: Human Sovereignty & Strict Boundaries

Automation serves the human operator, never the reverse. Humans retain control over irreversible actions, credentials, and visibility boundaries.

- **Step-up approval gates:** `bsq web` (`--biometric off|approvals|destructive`) pairs a durable `APPROVAL_OPENED` / `APPROVAL_RESOLVED` ledger loop with WebAuthn Face ID / Touch ID verification, served exclusively over loopback and `tailscale serve` (never public Tailscale Funnel — `bsq doctor` flags public Funnels).
- **Credential hygiene:** `bsq gh` and `bsq git-credential` mint scoped GitHub App tokens from `0600` key material (falling back cleanly to local `gh`), never scraping OS keyrings or proxying model traffic.
- **Per-Repo Sovereignty:** Each repository owns its own GitHub Issues and Milestones (`gh issue ... -R <owner>/<repo>`). Private-repo roadmap items, private architecture details, and personal hostnames or paths must never leak into public repositories, issues, or documentation.

---

## Article 7: Composable Without Bloat (The Acorn Way)

The `PM → CoS → Domain SME → Workers + Blind Critic` pattern adapts to any divisible workload without polluting the core coding loop.

- **Declarative, opt-in cartridges:** Built-in and third-party Acorns (`--acorn <name>` — including `devops`, `hostmaster`, `press`, `software-architect`, `studio`, `threat-model`, and `web-agency`) package only their role personas, progressive-disclosure skills, `WorktreeGrant` globs, Critic rubrics, and deterministic Layer-1 checks (`bsq acorn check`).
- **Monotonic 3-tier resolution:** Cartridges resolve strictly in `org > user > built-in` order ([docs/acorns-authoring.md](docs/acorns-authoring.md)), keeping domain workflows self-contained, verifiable, and safe to install or remove without touching the core factory.

---

*Every pull request and Critic review in BorderSquirrel is measured against these seven articles. Amendments to this Constitution require explicit human approval.*
