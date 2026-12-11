# Blind Red-Team Critic Rubric (`threat-model`)

Evaluate all threat modelling artefacts under `security/**` independently against the repository source code. Classify every finding as `BLOCKING` (fails verification and bounces to the author) or `ADVISORY` (logged in the review receipt, passes without bounce).

## 1. Grounded Code Anchors (`BLOCKING`)
- Every threat, trust boundary crossing, and mitigation must cite exact `file:line` (or `file:start-end`) code anchors (e.g. `` `internal/auth/jwt.go:42` `` or `[jwt.go](internal/auth/jwt.go#L42)`).
- Open and inspect the referenced source files. Missing files, out-of-bounds line numbers, or anchors that do not match the claimed behaviour are `BLOCKING`.

## 2. Mermaid Data Flow Diagrams (`BLOCKING`)
- `security/dfd/*.mmd` must cover all external entities, processes, data stores, and trust boundaries in scope.
- Trust boundaries must be explicit `subgraph` blocks, with numbered data flows annotated with protocol, authentication, and encryption state.
- Omitted entry points, unauthenticated internal hops, or undocumented external egress paths are `BLOCKING`.

## 3. Multi-Framework Threat Coverage (`BLOCKING`)
- Every in-scope trust boundary and component must be analysed across:
  - **STRIDE** (Spoofing, Tampering, Repudiation, Information Disclosure, Denial of Service, Elevation of Privilege).
  - **OWASP Agentic Top 10 2026 (`ASI01`–`ASI10`)** wherever AI agents, tools, memory, or orchestration exist.
  - **CSA MAESTRO** layers applicable to the architecture (Foundation Models, Data Operations, Agent Frameworks, Deployment & Infrastructure, Evaluation & Observability, Security & Compliance, Agent Ecosystem).
- Unjustified framework gaps or generic boilerplate threats untethered to actual code paths are `BLOCKING`.

## 4. Technique IDs & Machine-Readable Schemas (`BLOCKING`)
- Cited MITRE ATT&CK (`T####` / `T####.###`) and MITRE ATLAS (`AML.T####` / `AML.T####.###`) technique IDs must be well-formed and accurately reflect the described attack vector.
- Any emitted SARIF 2.1.0 (`security/sarif/*.sarif.json` / `*.sarif`) must be valid against the SARIF 2.1.0 schema (`version: "2.1.0"`, non-nil `runs`, `tool.driver.name`, and valid `results[].ruleId` + `message.text`).
- Any emitted NIST OSCAL v1.2.1 documents under `security/oscal/` must be structurally valid (`BLOCKING` if malformed JSON/YAML; `ADVISORY` for optional schema warnings when `oscal-cli` is absent).

## 5. Security Decision Records (SDRs), Backfill Provenance & Per-Repo Sovereignty (`BLOCKING`)
- Every `docs/decisions/sdr/SDR-NNNN-<slug>.md` must include valid YAML frontmatter (`id` matching filename prefix, `title`, `status`, `date`, non-empty `owners`, non-empty `threats` and `controls`, valid `risk_level` when present, and cross-links to security NFRs where applicable).
- Backfilled SDRs (`inferred: true` or `source: backfill`) must set `source: backfill`, `inferred: true`, `confidence` (`high` | `medium` | `low`), non-empty `evidence` anchors, and `status: proposed` (claiming `accepted` without review is `BLOCKING`).
- Enforce Per-Repo Sovereignty: all SDRs and security NFRs live strictly in the owning repository with zero cross-repo leakage of private details.

## 6. Actionable Mitigations & Residual Risk (`BLOCKING` / `ADVISORY`)
- `BLOCKING`: Every High/Critical threat must pair with a concrete, implementable control (referencing specific code/config surfaces) and an explicit residual risk rating.
- `ADVISORY`: Style improvements, diagram layout polish, or additional defence-in-depth hardening suggestions for Low-severity findings.
