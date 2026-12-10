---
name: mermaid-dfd
description: Conventions for authoring Mermaid Data Flow Diagrams (DFDs) under security/dfd/*.mmd with explicit trust boundaries, numbered flows, and authentication/encryption annotations.
---

# Mermaid Data Flow Diagrams (`security/dfd/*.mmd`)

Author clean, deterministic Mermaid `flowchart LR` (or `flowchart TD`) Data Flow Diagrams under `security/dfd/*.mmd`.

## Element Shapes
- **External Entities:** Rectangular nodes with double brackets or rounded stadium `ext_user(["External User"])`.
- **Processes / Agents / Services:** Rounded rectangles `proc_api("API Gateway")` or hexagons for autonomous agents `agent_orch{{"Orchestrator Agent"}}`.
- **Data Stores:** Cylindrical databases `db_ledger[("Run Ledger")]`.

## Trust Boundaries
- Group every process, agent, and data store inside explicit `subgraph` trust boundaries:
  ```mermaid
  subgraph tb_untrusted["Trust Boundary: Untrusted Internet"]
    ext_user(["External User"])
  end
  subgraph tb_control["Trust Boundary: Control Plane"]
    proc_api("API Gateway")
    db_ledger[("Run Ledger")]
  end
  ```
- Never leave a component floating outside a trust boundary unless it is explicitly modelled as an external entity.

## Numbered Data Flows & Annotations
- Number every edge sequentially (`F01`, `F02`, ...) and include **protocol**, **authentication**, and **encryption** state:
  ```mermaid
  ext_user -->|"F01: HTTPS / TLS 1.3 / OIDC JWT"| proc_api
  proc_api -->|"F02: Unix Socket / PeerUID / Plaintext"| db_ledger
  ```
- Mark unauthenticated or plaintext hops clearly (e.g. `unauthenticated`, `plaintext`) so Red-Team Critics can immediately audit them.
- Keep diagrams modular: one overview DFD (`security/dfd/00-system-context.mmd`) plus per-subsystem DFDs when a diagram exceeds ~20 nodes.
