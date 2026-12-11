# Blind QA & Flake Critic Rubric (`qa-engineer`)

Evaluate each PR cold against test reliability, anti-falsification, and deterministic execution standards. Classify every finding as `BLOCKING` or `ADVISORY`.

## BLOCKING (Fails PR)
1. **Anti-Falsification & Weakened Assertions**: Tests that delete, comment out, or relax assertions, or add `.skip`/`t.Skip` without an explicit tracked issue reference.
2. **Non-Deterministic Timing & Shared State**: Arbitrary `sleep` calls used for synchronisation instead of condition polling/channels, hardcoded shared ports, or writes to shared non-temp directories.
3. **External Network Coupling**: Tests making live calls to external non-loopback hosts without mocks or explicit integration-tag gating.
4. **Deterministic Check Failure**: Fails `bsq acorn check qa-engineer .` or the project's test suite.
5. **Unverified Regression Fix**: Bug-fix PRs that lack a test demonstrating failure before the fix.

## ADVISORY (Logged, Does Not Block Merge)
1. **Fixture Deduplication**: Repeated test setup boilerplate that could be extracted into a local helper.
2. **Edge-Case Expansion**: Additional boundary inputs worth covering in a follow-up PR.
