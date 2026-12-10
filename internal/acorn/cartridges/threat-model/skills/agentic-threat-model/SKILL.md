---
name: agentic-threat-model
description: Reference for STRIDE, OWASP Agentic Top 10 2026 (ASI01-ASI10), CSA MAESTRO 7 layers, MITRE ATT&CK/ATLAS IDs, SARIF 2.1.0, NIST OSCAL v1.2.1, and exact file:line citations.
---

# Agentic Threat Modelling Reference

## 1. Frameworks
- **STRIDE:** **S**poofing, **T**ampering, **R**epudiation, **I**nformation Disclosure, **D**enial of Service, **E**levation of Privilege.
- **OWASP Agentic Top 10 2026 (`ASI01`–`ASI10`):**
  - `ASI01`: Agent Goal Hijack (indirect/direct prompt injection altering objectives)
  - `ASI02`: Tool Misuse & Exploitation (unsafe tool parameters, SSRF, arbitrary command/file access)
  - `ASI03`: Identity & Privilege Abuse (confused deputy, over-scoped tokens, credential leakage)
  - `ASI04`: Agentic Supply Chain Vulnerabilities (poisoned skills, MCP servers, plugins, weights)
  - `ASI05`: Unexpected Code Execution (unsandboxed eval, shell injection, unsafe deserialisation)
  - `ASI06`: Memory & Context Poisoning (persistent RAG/board/memory corruption across turns)
  - `ASI07`: Insecure Inter-Agent Communication (spoofed or unauthenticated swarm/IPC messages)
  - `ASI08`: Cascading Failures (retry storms, runaway loops, fan-out exhaustion)
  - `ASI09`: Human-Agent Trust Exploitation (deceptive UI/summaries tricking human approval)
  - `ASI10`: Rogue Agents (unbounded autonomy, self-replication, policy bypass)
- **CSA MAESTRO (7 Layers):**
  1. Foundation Models | 2. Data Operations | 3. Agent Frameworks | 4. Deployment & Infrastructure | 5. Evaluation & Observability | 6. Security & Compliance | 7. Agent Ecosystem.

## 2. MITRE ATT&CK & ATLAS IDs
- **MITRE ATT&CK:** `MITRE ATT&CK: T1059` or `ATT&CK: T1059.004` — must match `^T[0-9]{4}(\.[0-9]{3})?$`.
- **MITRE ATLAS:** `MITRE ATLAS: AML.T0051` or `ATLAS: AML.T0051.000` — must match `^AML\.T[0-9]{4}(\.[0-9]{3})?$`.

## 3. Exact `file:line` Code Anchors
- Cite repository evidence using backticked `` `path/to/file.go:42` ``, `` `path/to/file.go:42-58` ``, or Markdown links `[file.go](path/to/file.go#L42)`.
- Every cited path must exist within the repository root and every line number must be within `1..lineCount`.

## 4. Machine-Readable Outputs
- **SARIF 2.1.0 (`security/sarif/*.sarif.json`):** JSON object with `"version": "2.1.0"`, non-nil `"runs"` array, `"tool.driver.name"` string, and each item in `"results"` containing `"ruleId"` and `"message.text"`.
- **NIST OSCAL v1.2.1 (`security/oscal/*.json`):** Use standard OSCAL v1.2.1 `component-definition` or `assessment-results` root objects when compliance artefacts are requested; validate with `oscal-cli validate security/oscal` when installed.
