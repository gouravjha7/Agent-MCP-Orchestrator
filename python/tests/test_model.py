import json
from dataclasses import replace

import httpx2
import pytest
from openai import AsyncOpenAI
from pydantic import ValidationError
from pydantic_ai import models
from pydantic_ai.exceptions import ModelHTTPError, UnexpectedModelBehavior
from pydantic_ai.messages import ModelResponse, ToolCallPart
from pydantic_ai.models.function import FunctionModel

from orchestrator_agent import model as model_module
from orchestrator_agent.contracts import DecisionInput, ResearchReport
from orchestrator_agent.model import (
    MAX_DISCOVERY_CONTEXT_BYTES,
    MAX_DISCOVERY_CONTEXT_ENTRIES,
    ResearchAgent,
    discovery_context,
)


async def test_deterministic_agent_exercises_typed_pydanticai_offline(settings):
    agent = ResearchAgent(settings)
    first = await agent.generate("Durable agents")
    second = await agent.generate("Durable agents")
    assert first == second
    assert first.model_mode == "deterministic"
    assert first.input_tokens == first.output_tokens == 0
    assert "SIMULATED LOCAL DEMO" in first.markdown
    assert "Durable agents" in first.markdown
    assert len(first.markdown.encode()) <= 32 * 1024


async def test_model_receives_untrusted_discovery_without_executable_tools(settings, catalog):
    calls = []

    async def respond(messages, info):
        calls.append(messages)
        assert info.function_tools == []
        rendered = str(messages)
        assert "BEGIN_UNTRUSTED_DISCOVERY_CATALOG_JSON" in rendered
        assert "mcp/local-tools/research.search" in rendered
        assert "a2a/researcher/summarize" in rendered
        assert "Search a local document collection." in rendered
        assert "input_schema" not in rendered
        return ModelResponse(
            parts=[ToolCallPart(info.output_tools[0].name, {"title": "Plan", "markdown": "Draft"})]
        )

    await ResearchAgent(settings, model_override=FunctionModel(respond)).generate("topic", catalog)
    assert len(calls) == 1


async def test_report_discloses_discovery_without_claiming_execution(settings, catalog):
    result = await ResearchAgent(settings).generate("durable agents", catalog)
    assert "contains 2 registered capabilities" in result.markdown
    assert "mcp/local-tools/research.search" in result.markdown
    assert "a2a/researcher/summarize" in result.markdown
    assert "No MCP tool was called and no A2A task was delegated." in result.markdown


def test_catalog_prompt_truncates_count_and_bytes_without_breaking_json(catalog):
    catalog.entries = catalog.entries * 64
    prompt = discovery_context(catalog)
    parsed = json.loads(prompt)
    assert parsed["truncated"]
    assert len(parsed["entries"]) <= MAX_DISCOVERY_CONTEXT_ENTRIES
    assert len(prompt.encode()) <= MAX_DISCOVERY_CONTEXT_BYTES

    for item in catalog.entries:
        item.description = "🙂" * 8192
    prompt = discovery_context(catalog)
    parsed = json.loads(prompt)
    assert parsed["truncated"]
    assert len(parsed["entries"]) < MAX_DISCOVERY_CONTEXT_ENTRIES
    assert len(prompt.encode()) <= MAX_DISCOVERY_CONTEXT_BYTES


async def test_untrusted_names_cannot_break_deterministic_markdown_fence(settings, catalog):
    catalog.entries[0].qualified_name = "```\n<script>bad</script>\x1b[0m"
    result = await ResearchAgent(settings).generate("topic", catalog)
    assert result.markdown.count("```") == 2
    assert "<script>" not in result.markdown
    assert "\x1b" not in result.markdown


async def test_invalid_model_schema_is_not_repaired(settings):
    calls = []

    async def invalid_response(messages, info):
        calls.append(messages)
        assert info.function_tools == []
        return ModelResponse(parts=[ToolCallPart(info.output_tools[0].name, {"title": 8})])

    agent = ResearchAgent(settings, model_override=FunctionModel(invalid_response))
    with pytest.raises(UnexpectedModelBehavior):
        await agent.generate("topic")
    assert len(calls) == 1


async def test_deterministic_unicode_title_fits_control_limit(settings):
    result = await ResearchAgent(settings).generate("🙂" * 500)
    assert len(result.title.encode()) <= 500


async def test_live_sdk_does_not_retry_503(settings, monkeypatch):
    calls = []

    def unavailable(request):
        calls.append(request)
        return httpx2.Response(503, json={"error": {"message": "unavailable", "type": "error"}})

    monkeypatch.setattr(models, "ALLOW_MODEL_REQUESTS", True)
    async with httpx2.AsyncClient(transport=httpx2.MockTransport(unavailable)) as http:

        def mocked_client(**kwargs):
            assert kwargs["max_retries"] == 0
            assert kwargs.pop("http_client").follow_redirects is False
            return AsyncOpenAI(
                api_key="test-key-not-real",
                base_url="https://model.test/v1",
                http_client=http,
                **kwargs,
            )

        monkeypatch.setattr(model_module, "AsyncOpenAI", mocked_client)
        agent = ResearchAgent(replace(settings, model_mode="live", model_name="openai:test-model"))
        with pytest.raises(ModelHTTPError):
            await agent.generate("topic")
    assert len(calls) == 1


@pytest.mark.parametrize(
    "patch",
    [
        {"topic": 12},
        {"topic": " "},
        {"topic": "é" * 1001},
        {"topic": "x" * 2001},
        {"run_id": "not-a-uuid"},
        {"turn_id": "other-turn"},
        {"extra": "unrecognized"},
    ],
)
def test_activity_input_is_strict_and_bounded(payload, patch):
    with pytest.raises(ValidationError):
        DecisionInput.model_validate(payload | patch)


def test_output_enforces_utf8_byte_limit():
    with pytest.raises(ValidationError):
        ResearchReport(title="report", markdown="é" * 16385)
    assert ResearchReport(title="report", markdown="é" * 16384)


def test_live_mode_requires_explicit_supported_model(settings):
    with pytest.raises(ValueError, match="MODEL_NAME"):
        replace(settings, model_mode="live")
    with pytest.raises(ValueError, match="MODEL_NAME"):
        replace(settings, model_mode="live", model_name="some-provider:auto")


def test_configuration_rejects_url_credentials(settings):
    with pytest.raises(ValueError, match="service origin"):
        replace(settings, control_url="https://user:secret@control.test")
