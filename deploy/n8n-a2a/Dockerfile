FROM ghcr.io/astral-sh/uv:0.10.9 AS uv
FROM python:3.12.12-slim-bookworm AS build
COPY --from=uv /uv /usr/local/bin/uv
WORKDIR /app
ENV UV_LINK_MODE=copy UV_COMPILE_BYTECODE=1
COPY deploy/n8n-a2a/pyproject.toml deploy/n8n-a2a/uv.lock ./
RUN uv sync --frozen --no-dev --no-install-project
COPY deploy/n8n-a2a/gateway.py ./gateway.py

FROM build AS test
COPY deploy/n8n-a2a/test_gateway.py ./test_gateway.py
RUN uv sync --frozen --group dev --no-install-project
RUN uv run --frozen --no-sync pytest -q

FROM python:3.12.12-slim-bookworm AS runtime
RUN groupadd --gid 10001 gateway && useradd --uid 10001 --gid gateway --no-create-home gateway
WORKDIR /app
COPY --from=build /app/.venv /app/.venv
COPY --from=build /app/gateway.py /app/gateway.py
ENV PATH="/app/.venv/bin:$PATH" PYTHONUNBUFFERED=1 PYTHONDONTWRITEBYTECODE=1
USER 10001:10001
EXPOSE 8095
HEALTHCHECK --interval=10s --timeout=3s --start-period=10s --retries=6 \
  CMD ["python", "-c", "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8095/healthz', timeout=2).read()"]
CMD ["uvicorn", "gateway:create_app", "--factory", "--host", "0.0.0.0", "--port", "8095", "--limit-concurrency", "32", "--no-access-log"]
