---
name: togaf-viewpoints-nfrs
description: Structure architectural documentation across TOGAF viewpoints (Business/Domain, Application, Data, Technology/Deployment) with concrete NFRs and explicit failure boundaries.
---

# TOGAF Viewpoints & Non-Functional Requirements

Ground `architecture/README.md` (and supporting viewpoint docs under `architecture/`) in practical TOGAF viewpoints paired with measurable NFRs and failure boundaries.

## Four Core Viewpoints
1. **Business / Domain Viewpoint:** Core capabilities, bounded contexts, primary user/operator workflows, and explicit scope exclusions.
2. **Application Viewpoint:** Services, packages, control loops, synchronous vs asynchronous boundaries, and public/internal interfaces (with `file:line` anchors for existing codebases).
3. **Data Viewpoint:** Source-of-truth stores, schemas, append-only logs vs mutable state, retention/compaction, and consistency guarantees.
4. **Technology / Deployment Viewpoint:** Runtime topology, single-binary/process model, OS/network constraints, resource limits, and observability hooks.

## Mandatory NFR & Failure-Boundary Table
For every critical workflow or boundary, specify concrete targets and failure behaviour:
- **Availability & Recovery:** Crash-durability guarantees, restart/replay behaviour, and RTO/RPO where applicable.
- **Latency & Throughput:** P50/P99 expectations, timeouts, and bounded queues/buffers.
- **Durability & Integrity:** Atomic writes, lock ordering, checksums, and idempotency keys.
- **Failure Boundaries & Graceful Degradation:** What happens when a downstream dependency, subprocess, or disk write fails—explicit timeouts, circuit breaking, and clean teardown (no silent drops or leaked processes).
