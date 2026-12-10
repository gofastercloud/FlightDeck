# Blind Architecture & Trade-Off Critic Rubric (`software-architect`)

Evaluate all architectural artefacts under `architecture/**` independently against the repository source code and active standards. Classify every finding as `BLOCKING` (fails verification and bounces to the author) or `ADVISORY` (logged in the review receipt, passes without bounce).

## 1. Grounded Code Anchors (`BLOCKING`)
- Every claim about an existing repository's modules, interfaces, data stores, IPC/HTTP hops, or runtime behaviour must cite exact `file:line` (or `file:start-end`) code anchors (e.g. `` `internal/bsq/daemon.go:42` ``).
- Open and inspect the referenced source files. Missing files, out-of-bounds line numbers, or anchors that contradict the claimed behaviour are `BLOCKING`.

## 2. C4 & Mermaid Diagram Integrity (`BLOCKING`)
- `architecture/diagrams/*.mmd` and fenced ```` ```mermaid ```` blocks must use valid Mermaid headers (`flowchart`, `graph`, `sequenceDiagram`, `stateDiagram-v2`, `stateDiagram`, `classDiagram`, `erDiagram`, `C4Context`, `C4Container`, `C4Component`, `C4Deployment`), balanced `subgraph`/`end` blocks, balanced quotes and brackets, and no dangling arrows.
- Diagrams must render cleanly in BorderSquirrel's zero-Node PWA Mermaid viewer and faithfully represent real system boundaries and interactions.

## 3. TOGAF Viewpoints, NFRs & Failure Boundaries (`BLOCKING`)
- Architecture documentation must cover Business/Domain, Application, Data, and Technology/Deployment viewpoints proportionate to scope.
- Every critical path must state concrete NFRs (availability, latency, durability, operability), explicit failure boundaries, timeouts/backpressure, and graceful degradation behaviour. Hand-wavy "scales automatically" or unstated failure modes are `BLOCKING`.

## 4. SABSA Trust Boundaries (`BLOCKING`)
- All external entry points, inter-process/network hops, authentication/authorisation surfaces, and secret-handling boundaries must be explicitly identified and aligned with threat-modelling controls.
- Undocumented trust boundaries or implicit trust across privilege levels are `BLOCKING`.

## 5. MADR Decision Records (`BLOCKING`)
- Every `architecture/adrs/ADR-*.md` must contain non-empty `Context`, `Decision`, `Consequences`, and `Alternatives Considered` sections.
- Decisions that omit real trade-offs, operational downsides, or rejected alternatives are `BLOCKING`.

## 6. Monotonic Standards & Locked Baselines (`BLOCKING` / `ADVISORY`)
- `BLOCKING`: Violates mandatory 4-tier monotonic standards (`org/team --org-pack > repo > user ~/.config/bsq/ > built-in software-architect defaults`) or modifies locked files (`architecture/principles.md`, `architecture/tech-radar.md`).
- `ADVISORY`: Diagram layout polish, additional cross-links between ADRs and diagrams, or optional future-evolution notes.
