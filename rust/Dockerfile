# syntax=docker/dockerfile:1
FROM rust:1.90.0-bookworm AS source
WORKDIR /workspace
COPY contracts/proto ./contracts/proto
COPY rust ./rust
WORKDIR /workspace/rust

FROM source AS build
RUN --mount=type=cache,target=/usr/local/cargo/registry --mount=type=cache,target=/workspace/rust/target \
    cargo build --release --locked && cp target/release/orchestrator-executor /usr/local/bin/orchestrator-executor

FROM source AS test
RUN --mount=type=cache,target=/usr/local/cargo/registry --mount=type=cache,target=/workspace/rust/target \
    cargo test --locked

FROM debian:bookworm-slim AS runtime
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 10001 orchestrator && useradd --uid 10001 --gid 10001 --no-create-home orchestrator
COPY --from=build /usr/local/bin/orchestrator-executor /usr/local/bin/orchestrator-executor
USER 10001:10001
EXPOSE 50051 8092
HEALTHCHECK --interval=10s --timeout=3s --start-period=10s --retries=3 CMD ["curl", "--fail", "--silent", "http://127.0.0.1:8092/healthz"]
ENTRYPOINT ["/usr/local/bin/orchestrator-executor"]
