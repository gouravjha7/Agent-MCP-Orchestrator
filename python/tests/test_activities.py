import asyncio
from dataclasses import replace
from unittest.mock import AsyncMock

import pytest
from temporalio.exceptions import ApplicationError
from temporalio.testing import ActivityEnvironment

from orchestrator_agent.activities import AgentActivities, attempt_identity
from orchestrator_agent.contracts import Reservation


async def test_cached_turn_never_calls_model_or_commits(payload, result):
    control = AsyncMock()
    control.reserve.return_value = Reservation(cached=True, result=result)
    model = AsyncMock()
    activity = AgentActivities(control, model)
    actual = await ActivityEnvironment().run(activity.decide, payload)
    assert actual == result.model_dump()
    model.generate.assert_not_awaited()
    control.discover.assert_not_awaited()
    control.commit.assert_not_awaited()


async def test_first_committed_result_is_canonical(payload, result, catalog):
    control = AsyncMock()
    control.reserve.return_value = Reservation(cached=False)
    control.discover.return_value = catalog
    canonical = result.model_copy(update={"markdown": "First completed attempt won."})
    control.commit.return_value = canonical
    model = AsyncMock()
    model.generate.return_value = result
    activity = AgentActivities(control, model)
    actual = await ActivityEnvironment().run(activity.decide, payload)
    assert actual == canonical.model_dump()
    assert control.reserve.await_args.args[1] == control.commit.await_args.args[1]
    assert control.commit.await_args.args[2] == result
    model.generate.assert_awaited_once_with(payload["topic"], catalog)


async def test_budget_rejection_stops_before_model_request(payload):
    control = AsyncMock()
    control.reserve.side_effect = ApplicationError(
        "Control request rejected (429)", non_retryable=True
    )
    model = AsyncMock()
    activity = AgentActivities(control, model)
    with pytest.raises(ApplicationError) as failure:
        await ActivityEnvironment().run(activity.decide, payload)
    assert failure.value.non_retryable
    model.generate.assert_not_awaited()
    control.discover.assert_not_awaited()


async def test_discovery_failure_is_retryable_without_provider_request(payload):
    control = AsyncMock()
    control.reserve.return_value = Reservation(cached=False)
    control.discover.side_effect = ApplicationError(
        "Control service request failed", type="ControlUnavailable"
    )
    model = AsyncMock()
    with pytest.raises(ApplicationError) as failure:
        await ActivityEnvironment().run(AgentActivities(control, model).decide, payload)
    assert failure.value.type == "ControlUnavailable"
    assert not failure.value.non_retryable
    model.generate.assert_not_awaited()
    control.commit.assert_not_awaited()


async def test_failed_model_attempt_stays_reserved_and_error_is_sanitized(payload):
    control = AsyncMock()
    control.reserve.return_value = Reservation(cached=False)
    model = AsyncMock()
    model.generate.side_effect = RuntimeError("provider-secret-and-prompt")
    activity = AgentActivities(control, model)
    with pytest.raises(ApplicationError) as failure:
        await ActivityEnvironment().run(activity.decide, payload)
    assert failure.value.type == "ModelRequestFailed"
    assert "provider-secret" not in str(failure.value)
    assert not failure.value.non_retryable
    assert failure.value.__suppress_context__
    control.reserve.assert_awaited_once()
    control.commit.assert_not_awaited()


async def test_invalid_input_is_not_retried_or_reserved(payload):
    control = AsyncMock()
    activity = AgentActivities(control, AsyncMock())
    with pytest.raises(ApplicationError) as failure:
        await ActivityEnvironment().run(activity.decide, payload | {"topic": False})
    assert failure.value.non_retryable
    control.reserve.assert_not_awaited()


async def test_cancellation_propagates_without_committing(payload):
    control = AsyncMock()
    control.reserve.return_value = Reservation(cached=False)
    model = AsyncMock()
    model.generate.side_effect = asyncio.CancelledError()
    with pytest.raises(asyncio.CancelledError):
        await ActivityEnvironment().run(AgentActivities(control, model).decide, payload)
    control.commit.assert_not_awaited()


def test_attempt_identity_is_stable_and_distinct_across_retries():
    info = ActivityEnvironment.default_info()
    assert attempt_identity(info) == attempt_identity(info)
    assert attempt_identity(info) != attempt_identity(replace(info, attempt=info.attempt + 1))
    assert attempt_identity(info) != attempt_identity(replace(info, workflow_run_id="other-run"))
