# Two-tier delegation isolates worktrees and keeps coordinators responsive

- **Chief of Staff (CoS):** Captures intent in Pane 1 without editing files
- **Lean CTO:** Owns architecture and merges, cutting peak context ~3x
- **Parallel Builders:** Ship PRs inside isolated `workspace: "share"` worktrees

![Two-tier architecture](../charts/two-tier-factory.svg)

<!-- Speaker notes: Walk through the two-tier architecture diagram. CoS stays responsive in Rex Pane 1, Lean CTO delegates to parallel Builders in isolated git worktrees, and the Adversarial Critic verifies diffs cold. -->
