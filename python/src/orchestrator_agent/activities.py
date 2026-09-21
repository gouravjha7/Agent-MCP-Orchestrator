"""Temporal activity boundary: validate, reserve, infer, then persist canonical output."""

import asyncio
import hashlib
import json
from contextlib import suppress
from typing import Any

from pydantic import ValidationError
from temporalio import activity
from temporalio.exceptions import ApplicationError

from .contracts import DecisionInput
from .control import ControlClient
from .model import ResearchAgent


def attempt_identity(info: activity.Info) -> str:
    """Stable per delivery attempt; retries consume a new durable reservation."""
    values = [info.namespace, info.workflow_run_id, info.activity_id, info.attempt]
    return "temporal/" + hashlib.sha256(json.dumps(values).encode()).hexdigest()


async def _heartbeat() -> None:
    while True:
        activity.heartbeat()
        await asyncio.sleep(5)


class AgentActivities:
    def __init__(self, control: ControlClient, model: ResearchAgent) -> None:
        self.control = control
        self.model = model

    @activity.defn(name="agent.decide.v1")
    async def decide(self, payload: dict[str, Any]) -> dict[str, Any]:
        try:
            request = DecisionInput.model_validate(payload)
        except ValidationError:
            # Validation exceptions can contain full user input: never persist their text.
            raise ApplicationError(
                "Invalid agent decision input", type="InvalidInput", non_retryable=True
            ) from None

        attempt_id = attempt_identity(activity.info())
        heartbeat = asyncio.create_task(_heartbeat())
        try:
            reservation = await self.control.reserve(request, attempt_id)
            if reservation.cached:
                assert reservation.result is not None
                return reservation.result.model_dump(mode="json")

            # The registry exposes only validated descriptions. It does not grant
            # tool execution or remote-agent delegation permissions to this model.
            catalog = await self.control.discover()
            try:
                result = await self.model.generate(request.topic, catalog)
            except asyncio.CancelledError:
                raise
            except Exception:
                # Provider diagnostics can include prompt data or credentials. The
                # Temporal retry policy owns retries, with a fresh budget reservation.
                raise ApplicationError(
                    "Model request failed or returned an invalid report", type="ModelRequestFailed"
                ) from None
            canonical = await self.control.commit(request, attempt_id, result)
            return canonical.model_dump(mode="json")
        finally:
            heartbeat.cancel()
            with suppress(asyncio.CancelledError):
                await heartbeat
