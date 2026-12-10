---
name: spring-boot
description: Spring Boot 3+ layered architecture, constructor injection, validation, and testing.
category: framework
---

# Spring Boot Skill Pack

> **Strictly additive:** Monotonic precedence applies (`org/team > repo > user > built-in skill`). Repository rules and org packs always override defaults here.

## Architecture & Idioms
- Prefer constructor injection on `final` fields over `@Autowired` field injection for testability and immutability.
- Keep `@RestController` handlers thin, validate DTOs with Jakarta Bean Validation (`@Valid`, `@NotBlank`), and map errors cleanly via `@RestControllerAdvice` (`ProblemDetail`).
- Separate persistence entities from API DTOs; keep `@Transactional` boundaries on service methods, not controllers.

## Tooling & Testing
- Build and verify with `./mvnw -B -q test-compile` or `./gradlew compileJava --quiet`; run `checkstyle` and `spotbugs` when configured.
- Use `@WebMvcTest` for controller slice tests, `@DataJpaTest` for repository queries, and `@SpringBootTest` sparingly.

## Pitfalls & Security
- Disable `spring.jpa.open-in-view` when possible to avoid accidental lazy queries during JSON serialisation.
- Lock down Actuator endpoints (`/actuator/**`) and configure Spring Security with explicit `SecurityFilterChain` rules.
- Never hardcode credentials in `application.yml`; externalise via environment variables or secret stores.
