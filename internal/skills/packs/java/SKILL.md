---
name: java
description: Modern Java 17/21+ idioms, Maven/Gradle builds, Checkstyle/SpotBugs, and JUnit 5.
category: language
---

# Java Skill Pack

> **Strictly additive:** Monotonic precedence applies (`org/team > repo > user > built-in skill`). Repository rules and org packs always override defaults here.

## Idioms & Design
- Prefer Java 17/21 features (`record`, `sealed` interfaces, pattern matching, `List.of` / `Map.of` immutability).
- Use `try-with-resources` for streams, connections, and locks; avoid swallowing `InterruptedException` (restore interrupt status).
- Return `Optional<T>` only for absent return values, never for fields or method parameters.

## Tooling & Verification
- Prefer repo wrappers (`./mvnw -B -q test-compile`, `./gradlew compileJava --quiet`) when present; fall back to `mvn` / `gradle`.
- Run `checkstyle` when `checkstyle.xml` is configured and `spotbugs` for static bug analysis.
- Write unit tests with JUnit 5 and AssertJ/Mockito; keep tests deterministic and independent.
- LSP: `jdtls`.

## Security & Pitfalls
- Never use `ObjectInputStream` on untrusted bytes or concatenate strings into SQL (`PreparedStatement` only).
- Configure XML parsers to disable external entities (XXE) and bound upload/request sizes.
- Pass explicit `ProcessBuilder` argument lists rather than invoking a shell.
