# BorderSquirrel Studio Theme & Launch Deck

This directory holds the locked theme (`bordersquirrel.css`) for the BorderSquirrel OSS (`v0.9.2`) executive launch deck, authored under the `--acorn studio` Pyramid Principle workflow.

## Theme Tokens (`theme/bordersquirrel.css`)

- **Palette**: High-contrast dark canvas (`#0f1419`) with slate surfaces (`#161d24`), ivory copy (`#f1f5f9`), amber accents (`#f59e0b`), and emerald/sky status highlights (`#10b981`, `#38bdf8`). Optional light-mode tokens are included under `:root.auto-theme`.
- **Viewport & Overflow**: Fixed 16:9 canvas (`1280x720`) with `overflow: hidden` and responsive SVG sizing (`max-height: 390px`, `object-fit: contain`) so diagrams in `charts/*.svg` never clip.
- **Typography**: Sans-serif display hierarchy (`h1` action titles) paired with monospace inline code and fenced command blocks.

## Verification & Preview

Run the deterministic `--acorn studio` checks from the repository root:

```bash
bsq acorn check studio-density .
bsq acorn check studio-overflow .
```

Preview or export the sharded deck with Marp or Slidev:

```bash
marp --theme theme/bordersquirrel.css --no-config-file slides/
slidev slides/01-title.md
```

## Slide & Chart Inventory

### Slides (`slides/`)

1. `slides/01-title.md` — BorderSquirrel turns local coding agents into a governed, multi-repo engineering factory.
2. `slides/02-problem.md` — Unstructured agent swarms stall on context bloat, file collisions, and rubber-stamped diffs.
3. `slides/03-two-tier.md` — Two-tier CoS -> CTO -> Builder delegation isolates worktrees and keeps coordinators responsive.
4. `slides/04-governance.md` — Mechanical WorktreeGrants and zero-context Critics enforce trust boundaries before code lands.
5. `slides/05-verify-and-land.md` — One-command verify-and-land pairs bisecting merge queues with TOCTOU-safe squash merges.
6. `slides/06-mobile-fleet.md` — Tailscale PWA approvals, Pure PM fleets, and unattended orders keep work moving anywhere.
7. `slides/07-acorns.md` — Acorns extend the same governed factory loop to threat modelling, whitepapers, and executive decks.
8. `slides/08-quickstart.md` — Install BorderSquirrel locally in under two minutes with zero external dependencies or lock-in.

### Charts (`charts/`)

- `charts/two-tier-factory.svg` — Two-tier `CoS -> CTO -> Builders + Adversarial Critic` architecture with `workspace: "share"` worktrees and `WorktreeGrant`.
- `charts/verify-and-land-pipeline.svg` — `bsq verify-and-land` pipeline from PR creation through Critic, Merge Queue (`mq`), CI/CTO gate, and `Run Ledger` telemetry.
