---
name: c4-architecture-diagrams
description: Author sharded C4 Model Mermaid diagrams (Context, Container, Component, Deployment) under architecture/diagrams/*.mmd that render cleanly in BorderSquirrel's zero-Node PWA Mermaid viewer.
---

# C4 Architecture Diagrams (`architecture/diagrams/*.mmd`)

Author crisp, sharded C4 Model diagrams in Mermaid under `architecture/diagrams/*.mmd` (and optional fenced ```` ```mermaid ```` blocks in `architecture/**/*.md`).

## Recommended Shards
- `architecture/diagrams/01-c4-context.mmd` — **System Context:** Users/actors, the target system, and external systems/dependencies.
- `architecture/diagrams/02-c4-container.mmd` — **Container:** Processes, services, CLIs, web PWAs, databases, queues, and IPC/network protocols.
- `architecture/diagrams/03-c4-component.mmd` — **Component:** Key internal packages/modules inside critical containers (one diagram per major container when needed).
- `architecture/diagrams/04-deployment.mmd` — **Deployment / Runtime:** Host boundaries, local workspaces, sockets/ports, and process supervision.

## Mermaid Syntax Rules (Zero-Node PWA Viewer Safe)
- Start every diagram with an explicit valid header: `flowchart LR`, `flowchart TD`, `graph TD`, `sequenceDiagram`, `stateDiagram-v2`, `classDiagram`, `erDiagram`, `C4Context`, `C4Container`, `C4Component`, or `C4Deployment`.
- Quote node labels containing spaces, parentheses, brackets, or punctuation:
  ```mermaid
  flowchart LR
    subgraph tb_host["Host Boundary: Local Workstation"]
      cli["bsq CLI (Go binary)"]
      ledger[("Run Ledger (.flightdeck/ledger.jsonl)")]
    end
    cli -->|"Unix socket / JSON-RPC"| ledger
  ```
- Keep every `subgraph ...` paired with an exact `end` on its own line.
- Never leave dangling arrows (`A -->`), empty edge labels (`-->||`), or unclosed quotes.
- Keep each diagram focused (`<= 20` nodes per shard) so labels stay legible in the BorderSquirrel PWA viewer.
