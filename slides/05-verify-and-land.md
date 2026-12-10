# One-command verify-and-land pairs bisecting merge queues with TOCTOU-safe squash merges

- **Merge Queue (mq):** Zero-worktree `git merge-tree` checks plus flaky-guarded binary bisect
- **Safe landing:** Requires Critic pass, CI green, and `--match-head-commit` verification
- **Run Ledger:** CRC32-verified logs power `bsq summary` and `bsq stats`

![verify-and-land pipeline](../charts/verify-and-land-pipeline.svg)

<!-- Speaker notes: Detail bsq verify-and-land <PR#>. Candidates pass the bounded Critic loop, enter the serialised Merge Queue with speculative batching and binary bisect, and land via TOCTOU-safe squash merges recorded in the Run Ledger. -->
