"""Strict JSON contracts shared with the Go workflow coordinator."""

from typing import Any, Literal
from uuid import UUID

from pydantic import BaseModel, ConfigDict, Field, field_validator, model_validator


class StrictModel(BaseModel):
    model_config = ConfigDict(extra="forbid", strict=True)


class DecisionInput(StrictModel):
    run_id: str
    topic: str = Field(min_length=1, max_length=2000)
    turn_id: Literal["research/0"]

    @field_validator("run_id")
    @classmethod
    def validate_run_id(cls, value: str) -> str:
        if str(UUID(value)) != value:
            raise ValueError("run_id must be a canonical UUID")
        return value

    @field_validator("topic")
    @classmethod
    def validate_topic(cls, value: str) -> str:
        if not value.strip() or len(value.encode("utf-8")) > 2000:
            raise ValueError("topic must contain text and fit within 2000 UTF-8 bytes")
        return value


class ResearchReport(StrictModel):
    title: str = Field(min_length=1, max_length=200)
    markdown: str = Field(min_length=1, max_length=32 * 1024)

    @field_validator("title", "markdown")
    @classmethod
    def validate_text(cls, value: str) -> str:
        if not value.strip():
            raise ValueError("report fields must contain text")
        return value

    @field_validator("markdown")
    @classmethod
    def validate_markdown_bytes(cls, value: str) -> str:
        if len(value.encode("utf-8")) > 32 * 1024:
            raise ValueError("markdown exceeds 32 KiB")
        return value

    @field_validator("title")
    @classmethod
    def validate_title_bytes(cls, value: str) -> str:
        if len(value.encode("utf-8")) > 500:
            raise ValueError("title exceeds 500 UTF-8 bytes")
        return value


class DecisionResult(ResearchReport):
    model_mode: Literal["deterministic", "live"]
    input_tokens: int = Field(ge=0)
    output_tokens: int = Field(ge=0)


class Reservation(StrictModel):
    cached: bool
    result: DecisionResult | None = None

    @model_validator(mode="after")
    def validate_cached_result(self) -> "Reservation":
        if self.cached != (self.result is not None):
            raise ValueError("only cached reservations must contain a result")
        return self


class DiscoveryEntry(StrictModel):
    """A capability description, never permission or transport configuration."""

    registration_id: str = Field(min_length=1, max_length=128)
    kind: Literal["mcp", "a2a"]
    name: str = Field(min_length=1, max_length=128)
    capability_id: str = Field(min_length=1, max_length=256)
    qualified_name: str = Field(min_length=1, max_length=512)
    description: str = Field(max_length=8192)
    input_schema: dict[str, Any] | None = None
    tags: list[str] = Field(max_length=32)
    protocol_version: str = Field(min_length=1, max_length=64)
    snapshot_digest: str = Field(pattern=r"^[0-9a-f]{64}$")

    @field_validator("tags")
    @classmethod
    def validate_tags(cls, value: list[str]) -> list[str]:
        if any(not tag or len(tag) > 128 for tag in value):
            raise ValueError("catalog tags must contain 1..128 characters")
        return value


class DiscoveryCatalog(StrictModel):
    schema_version: Literal["1"]
    entries: list[DiscoveryEntry] = Field(max_length=128)
    truncated: bool
    next_cursor: str | None = Field(default=None, min_length=1, max_length=1024)
