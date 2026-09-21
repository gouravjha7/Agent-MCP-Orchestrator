"""Authenticated, bounded control-plane writes; Temporal owns all retries."""

import asyncio
import json
from typing import Any

import httpx
from pydantic import ValidationError
from temporalio.exceptions import ApplicationError

from .contracts import DecisionInput, DecisionResult, DiscoveryCatalog, Reservation

MAX_CONTROL_RESPONSE_BYTES = 256 * 1024


class ControlClient:
    def __init__(self, client: httpx.AsyncClient, token: str) -> None:
        self.client = client
        self.headers = {"Authorization": f"Bearer {token}"}

    async def _request(
        self, method: str, path: str, body: dict[str, Any] | None = None, budget_seconds: float = 12
    ) -> Any:
        try:
            async with asyncio.timeout(budget_seconds):
                async with self.client.stream(
                    method, path, json=body, headers=self.headers, follow_redirects=False
                ) as response:
                    if response.status_code not in (200, 201):
                        status = response.status_code
                        raise ApplicationError(
                            f"Control request rejected ({status})",
                            type="ControlRejected" if status < 500 else "ControlUnavailable",
                            non_retryable=status < 500,
                        )
                    content = bytearray()
                    async for chunk in response.aiter_bytes():
                        content.extend(chunk)
                        if len(content) > MAX_CONTROL_RESPONSE_BYTES:
                            raise ApplicationError(
                                "Control response exceeds size limit",
                                type="InvalidControlResponse",
                                non_retryable=True,
                            )
                    return json.loads(content)
        except ApplicationError:
            raise
        except (httpx.HTTPError, TimeoutError):
            raise ApplicationError(
                "Control service request failed", type="ControlUnavailable"
            ) from None
        except (ValueError, UnicodeError):
            raise ApplicationError(
                "Control service returned invalid JSON",
                type="InvalidControlResponse",
                non_retryable=True,
            ) from None

    async def discover(self) -> DiscoveryCatalog:
        """Read a bounded, credential-free snapshot; never contact registered endpoints."""
        response = await self._request("GET", "/internal/discovery", budget_seconds=3)
        try:
            return DiscoveryCatalog.model_validate(response)
        except ValidationError:
            raise ApplicationError(
                "Control service returned an invalid discovery catalog",
                type="InvalidControlResponse",
                non_retryable=True,
            ) from None

    async def reserve(self, request: DecisionInput, attempt_id: str) -> Reservation:
        body = {
            "run_id": request.run_id,
            "turn_id": request.turn_id,
            "attempt_id": attempt_id,
        }
        response = await self._request("POST", "/internal/model-turns/reserve", body)
        try:
            return Reservation.model_validate(response)
        except ValidationError:
            raise ApplicationError(
                "Control service returned an invalid reservation",
                type="InvalidControlResponse",
                non_retryable=True,
            ) from None

    async def commit(
        self, request: DecisionInput, attempt_id: str, result: DecisionResult
    ) -> DecisionResult:
        body = {
            "run_id": request.run_id,
            "turn_id": request.turn_id,
            "attempt_id": attempt_id,
            "result": result.model_dump(mode="json"),
        }
        response = await self._request("POST", "/internal/model-turns/commit", body)
        try:
            return DecisionResult.model_validate(response)
        except ValidationError:
            raise ApplicationError(
                "Control service returned an invalid committed result",
                type="InvalidControlResponse",
                non_retryable=True,
            ) from None
