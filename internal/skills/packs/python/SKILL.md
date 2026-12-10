---
name: python
description: Modern Python 3.12+ practices with uv, ruff, ty/pyright, and pytest.
category: language
---

# Python Skill Pack

> **Strictly additive:** Monotonic precedence applies (`org/team > repo > user > built-in skill`). Repository rules and org packs always override defaults here.

## Idioms & Design
- Target modern Python typing (`list[str]`, `X | None`, `Protocol`, `TypedDict`, `@dataclass(slots=True)`).
- Prefer `pathlib.Path` over `os.path`, `with` context managers for resources, and explicit exceptions over silent `except Exception`.
- Keep functions small and pure where practical; separate I/O boundaries from domain logic.

## Tooling & Verification
- Manage environments and dependencies with `uv` (`uv run`, `uv sync`) when `pyproject.toml` is present.
- Lint and format with `ruff check` and `ruff format --check`; type-check with `ty check` or `pyright`.
- Run tests with `pytest -q`; isolate external calls with fixtures or `monkeypatch`.
- LSP: `ty` (or `pyright-langserver`).

## Security & Pitfalls
- Never use `shell=True` in `subprocess.run`; pass an argument list instead.
- Use `yaml.safe_load`, `json.loads`, and parameterised SQL queries; avoid `pickle` or `eval` on untrusted data.
- Avoid mutable default arguments (`def fn(items=None): ...`).
