# Python agent worker

This worker registers `agent.decide.v1` on Temporal queue `agent-python-v1`.
Go owns workflows, budgets, approvals, and durable receipts; Rust owns publishing.
The agent has no business tools or native provider tools.

Run from this directory with Python 3.12:

```sh
uv run --frozen pytest
uv run --frozen ruff check .
uv run --frozen python -m orchestrator_agent
```

The repository Docker Compose configuration supplies the service endpoints and
distinct local credentials. `CONTROL_TOKEN` is required and must have at least
16 non-whitespace characters. The Dockerfile expects the repository root as its
build context. Private process health is `GET :8081/healthz`; it becomes available
after the Temporal client connects and the worker starts. It does not certify the
continued availability of remote dependencies.

Run the same offline tests and lint checks inside the container build from the
repository root:

```sh
docker build --target test -f python/Dockerfile .
```

`MODEL_MODE=deterministic` is the default. It executes a real PydanticAI
`FunctionModel` with strict, typed output and clearly labels the report as a
simulation. It needs no provider credentials and reports zero billed tokens.
Both successful and failed attempts consume one durable model-request reservation;
the simulation uses the same budget path so local tests exercise admission.

Optional live execution currently supports `MODEL_MODE=live`,
`MODEL_NAME=openai:<model>`, and `OPENAI_API_KEY`. No live model is selected by
default. The configured model must support structured tool output. Live output is
an unverified research plan: this worker has no web search or retrieval capability.
Other provider adapters must explicitly disable their SDK and transport retries
before being added; passing arbitrary provider strings through inference would
make hidden requests invisible to the reservation budget.

For each activity attempt the worker validates input, reserves a model request,
makes at most one model call, and commits the typed result. PydanticAI schema
repair retries and OpenAI SDK retries are disabled. Model requests have a wall
clock timeout (45 seconds by default, bounded to 60), output token limit, and
32 KiB UTF-8 Markdown limit. The Go control plane returns the first committed
result when concurrent attempts race or a result is recovered after a lost reply.
Cached results bypass inference. A crash after inference but before commit can
repeat inference on a fresh reserved attempt; external inference is not exactly
once. Temporal's bounded retry policy owns all re-execution.

Dependencies are pinned in `pyproject.toml` and transitively locked in `uv.lock`.
The tests use PydanticAI's real function model, Temporal's activity test harness,
and mocked HTTP transports. They never call a live provider.

References: [PydanticAI retry layers](https://pydantic.dev/docs/ai/core-concepts/retries/),
[PydanticAI function models](https://pydantic.dev/docs/ai/guides/testing/),
[Temporal Python SDK](https://github.com/temporalio/sdk-python),
[OpenAI error handling](https://developers.openai.com/api/docs/guides/error-codes).
