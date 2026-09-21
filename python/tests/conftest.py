import pytest
from pydantic_ai import models

from orchestrator_agent.config import Settings
from orchestrator_agent.contracts import DecisionResult, DiscoveryCatalog


@pytest.fixture(autouse=True)
def prohibit_live_requests(monkeypatch):
    monkeypatch.setattr(models, "ALLOW_MODEL_REQUESTS", False)


@pytest.fixture
def settings():
    return Settings(control_url="http://control.test", control_token="test-control-token-123456")


@pytest.fixture
def payload():
    return {
        "run_id": "2ce1d6e2-7a72-4e4b-9b45-f6c423bcc33d",
        "topic": "durable orchestration",
        "turn_id": "research/0",
    }


@pytest.fixture
def result():
    return DecisionResult(
        title="Simulated research",
        markdown="# Simulated research\n\nLocal fixture.\n",
        model_mode="deterministic",
        input_tokens=0,
        output_tokens=0,
    )


@pytest.fixture
def catalog():
    return DiscoveryCatalog.model_validate(
        {
            "schema_version": "1",
            "truncated": False,
            "entries": [
                {
                    "registration_id": "d0af18ba-284c-4b5a-a74e-d612457ed09a",
                    "kind": "mcp",
                    "name": "local-tools",
                    "capability_id": "research.search",
                    "qualified_name": "mcp/local-tools/research.search",
                    "description": "Search a local document collection.",
                    "input_schema": {"type": "object", "properties": {"query": {"type": "string"}}},
                    "tags": ["research"],
                    "protocol_version": "2025-11-25",
                    "snapshot_digest": "a" * 64,
                },
                {
                    "registration_id": "d928ff58-c33a-4143-b7eb-6a01dd502b76",
                    "kind": "a2a",
                    "name": "researcher",
                    "capability_id": "summarize",
                    "qualified_name": "a2a/researcher/summarize",
                    "description": "Summarize documents for other agents.",
                    "tags": ["research", "summary"],
                    "protocol_version": "1.0",
                    "snapshot_digest": "b" * 64,
                },
            ],
        }
    )
