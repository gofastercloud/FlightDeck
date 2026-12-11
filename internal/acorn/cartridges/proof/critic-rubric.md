# Blind Formal & Proof Critic Rubric (`proof`)

Evaluate each formal-verification PR cold against logical soundness, assumption transparency, and deterministic proof-hygiene gates. Classify every finding as `BLOCKING` or `ADVISORY`.

## BLOCKING (Fails PR)
1. **Incomplete Proof Placeholders**: Any occurrence of `sorry`, `admit`, `Admitted`, or `axiom` smuggling in proof files.
2. **Goal-Post Shifting**: Weakening the theorem conclusion or adding unapproved hypotheses to make a proof pass.
3. **Broken Markdown/LaTeX Structure**: Unclosed fenced code blocks or malformed mathematical/proof structure in proof notes.
4. **Deterministic Check Failure**: Fails `bsq acorn check proof .` or the configured formal checker (`lake`, `coqc`, `tlc`).
5. **Unjustified Steps**: Informal proof steps that skip non-trivial edge cases (boundary values, empty sets, concurrency interleavings).

## ADVISORY (Logged, Does Not Block Merge)
1. **Proof Simplification**: Shorter tactics or cleaner lemma factoring that preserve soundness.
2. **Explanatory Notes**: Additional intuition or counterexample notes for future maintainers.
