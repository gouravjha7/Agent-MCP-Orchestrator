import json

import httpx
import pytest
from temporalio.exceptions import ApplicationError

from orchestrator_agent.contracts import DecisionInput
from orchestrator_agent.control import MAX_CONTROL_RESPONSE_BYTES, ControlClient


async def test_control_reserve_and_commit_are_authenticated(payload, result):
    seen = []

    def handle(request):
        seen.append(request)
        assert request.headers["Authorization"] == "Bearer internal-test-token"
        body = json.loads(request.content)
        assert body["attempt_id"] == "attempt-1"
        if request.url.path.endswith("reserve"):
            return httpx.Response(200, json={"cached": False})
        assert body["result"] == result.model_dump()
        return httpx.Response(200, json=result.model_dump())

    async with httpx.AsyncClient(
        base_url="http://control.test", transport=httpx.MockTransport(handle)
    ) as http:
        control = ControlClient(http, "internal-test-token")
        request = DecisionInput.model_validate(payload)
        assert not (await control.reserve(request, "attempt-1")).cached
        assert await control.commit(request, "attempt-1", result) == result
    assert len(seen) == 2


@pytest.mark.parametrize("status", [301, 400, 401, 403, 404, 409, 429, 500, 503])
async def test_control_statuses_have_bounded_retry_semantics(payload, status):
    requests = []

    def handle(request):
        requests.append(request)
        return httpx.Response(status, text="secret diagnostics", headers={"Location": "/other"})

    async with httpx.AsyncClient(
        base_url="http://control.test", transport=httpx.MockTransport(handle)
    ) as http:
        with pytest.raises(ApplicationError) as failure:
            await ControlClient(http, "token").reserve(
                DecisionInput.model_validate(payload), "attempt"
            )
    assert failure.value.non_retryable == (status < 500)
    assert "secret" not in str(failure.value)
    assert len(requests) == 1


@pytest.mark.parametrize(
    "body",
    [b"not JSON", b'{"cached":true}', b'{"cached":"false"}', b"[]", b"x" * 262145],
)
async def test_control_rejects_malformed_or_oversized_responses(payload, body):
    assert MAX_CONTROL_RESPONSE_BYTES == 262144
    async with httpx.AsyncClient(
        base_url="http://control.test",
        transport=httpx.MockTransport(lambda _: httpx.Response(200, content=body)),
    ) as http:
        with pytest.raises(ApplicationError) as failure:
            await ControlClient(http, "token").reserve(
                DecisionInput.model_validate(payload), "attempt"
            )
    assert failure.value.non_retryable
    assert failure.value.type == "InvalidControlResponse"


async def test_transport_failure_does_not_leak_url(payload):
    def fail(request):
        raise httpx.ConnectError("secret-url", request=request)

    async with httpx.AsyncClient(
        base_url="http://control.test", transport=httpx.MockTransport(fail)
    ) as http:
        with pytest.raises(ApplicationError) as failure:
            await ControlClient(http, "token").reserve(
                DecisionInput.model_validate(payload), "attempt"
            )
    assert not failure.value.non_retryable
    assert "secret" not in str(failure.value)


async def test_discovery_is_authenticated_read_without_endpoint_requests(catalog):
    requests = []

    def handle(request):
        requests.append(request)
        assert request.method == "GET"
        assert request.url.path == "/internal/discovery"
        assert request.headers["Authorization"] == "Bearer discovery-test-token"
        assert request.content == b""
        return httpx.Response(200, json=catalog.model_dump(exclude_none=True))

    async with httpx.AsyncClient(
        base_url="http://control.test", transport=httpx.MockTransport(handle)
    ) as http:
        actual = await ControlClient(http, "discovery-test-token").discover()
    assert actual == catalog
    assert len(requests) == 1


@pytest.mark.parametrize("mutation", ["unknown", "endpoint", "too_many", "wrong_kind"])
async def test_discovery_rejects_transport_metadata_and_invalid_catalogs(catalog, mutation):
    raw = catalog.model_dump()
    if mutation == "unknown":
        raw["credential"] = "never-forward-this"
    elif mutation == "endpoint":
        raw["entries"][0]["endpoint"] = "https://remote.test/secret"
    elif mutation == "too_many":
        raw["entries"] = raw["entries"] * 65
    else:
        raw["entries"][0]["kind"] = "arbitrary-executable"

    async with httpx.AsyncClient(
        base_url="http://control.test",
        transport=httpx.MockTransport(lambda _: httpx.Response(200, json=raw)),
    ) as http:
        with pytest.raises(ApplicationError) as failure:
            await ControlClient(http, "token").discover()
    assert failure.value.non_retryable
    assert failure.value.type == "InvalidControlResponse"
    assert "never-forward-this" not in str(failure.value)


async def test_discovery_accepts_optional_page_cursor_without_fetching_more(catalog):
    requests = []

    def handle(request):
        requests.append(request)
        return httpx.Response(
            200,
            json=catalog.model_dump(exclude_none=True)
            | {"truncated": True, "next_cursor": "opaque-page-cursor"},
        )

    async with httpx.AsyncClient(
        base_url="http://control.test", transport=httpx.MockTransport(handle)
    ) as http:
        actual = await ControlClient(http, "token").discover()
    assert actual.next_cursor == "opaque-page-cursor"
    assert actual.truncated
    assert len(requests) == 1


@pytest.mark.parametrize("cursor", ["", "x" * 1025, False])
async def test_discovery_rejects_invalid_page_cursor(catalog, cursor):
    raw = catalog.model_dump() | {"next_cursor": cursor}
    async with httpx.AsyncClient(
        base_url="http://control.test",
        transport=httpx.MockTransport(lambda _: httpx.Response(200, json=raw)),
    ) as http:
        with pytest.raises(ApplicationError) as failure:
            await ControlClient(http, "token").discover()
    assert failure.value.type == "InvalidControlResponse"
