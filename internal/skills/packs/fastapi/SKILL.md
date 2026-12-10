---
name: fastapi
description: FastAPI async/sync endpoints, Pydantic v2 validation, dependency injection, and pytest.
category: framework
---

# FastAPI Skill Pack

> **Strictly additive:** Monotonic precedence applies (`org/team > repo > user > built-in skill`). Repository rules and org packs always override defaults here.

## Architecture & Idioms
- Define explicit Pydantic v2 `BaseModel` request/response schemas; never return raw ORM models or `dict[str, Any]` on public routes.
- Use `Depends(...)` for auth, DB sessions, and shared request context; keep route handlers thin and delegate business logic to service modules.
- Match route sync/async to the underlying I/O: use `def` for blocking DB/SDK calls (runs in threadpool) and `async def` only with truly async clients (`httpx`, `asyncpg`).

## Tooling & Testing
- Lint with `ruff check`, type-check with `ty` / `pyright`, and test endpoints with `pytest` + `TestClient` / `httpx.AsyncClient`.
- Override dependencies via `app.dependency_overrides` in tests for isolated, fast runs.

## Pitfalls & Security
- Never block the asyncio event loop with `time.sleep`, `requests.get`, or sync DB drivers inside `async def` routes.
- Configure `CORSMiddleware` with explicit origins in production; never combine `allow_origins=["*"]` with `allow_credentials=True`.
- Bound pagination (`limit`/`offset`) and upload sizes; never leak stack traces in production error responses.
