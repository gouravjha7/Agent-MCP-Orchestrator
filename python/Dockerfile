FROM ghcr.io/astral-sh/uv:0.10.9 AS uv

FROM python:3.12.12-slim-bookworm AS build
COPY --from=uv /uv /usr/local/bin/uv
WORKDIR /app
ENV UV_LINK_MODE=copy UV_COMPILE_BYTECODE=1
COPY python/pyproject.toml python/uv.lock ./
RUN uv sync --frozen --no-dev --no-install-project
COPY python/src ./src
RUN uv sync --frozen --no-dev --no-editable

FROM build AS test
COPY python/tests ./tests
RUN uv sync --frozen --group dev --no-editable
RUN uv run --frozen --no-sync pytest -q
RUN uv run --frozen --no-sync ruff check src tests
RUN uv run --frozen --no-sync ruff format --check src tests

FROM python:3.12.12-slim-bookworm AS runtime
RUN groupadd --gid 10001 agent && useradd --uid 10001 --gid agent --no-create-home agent
WORKDIR /app
COPY --from=build /app/.venv /app/.venv
ENV PATH="/app/.venv/bin:$PATH" PYTHONUNBUFFERED=1 PYTHONDONTWRITEBYTECODE=1
USER 10001:10001
EXPOSE 8081
HEALTHCHECK --interval=10s --timeout=3s --start-period=30s --retries=6 \
  CMD ["python", "-c", "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8081/healthz', timeout=2).read()"]
CMD ["python", "-m", "orchestrator_agent"]
