"""Environment configuration; deterministic execution is the fail-safe default."""

import os
from dataclasses import dataclass
from urllib.parse import urlsplit


@dataclass(frozen=True)
class Settings:
    control_url: str
    control_token: str
    temporal_address: str = "temporal:7233"
    temporal_namespace: str = "default"
    model_mode: str = "deterministic"
    model_name: str = ""
    health_host: str = "0.0.0.0"
    health_port: int = 8081
    model_timeout_seconds: float = 45.0
    max_concurrent_activities: int = 4

    def __post_init__(self) -> None:
        url = urlsplit(self.control_url)
        if (
            url.scheme not in ("http", "https")
            or not url.hostname
            or url.username is not None
            or url.password is not None
            or url.query
            or url.fragment
            or url.path not in ("", "/")
        ):
            raise ValueError("CONTROL_URL must be an HTTP(S) service origin")
        if len(self.control_token) < 16 or any(c.isspace() for c in self.control_token):
            raise ValueError("CONTROL_TOKEN must be at least 16 characters without whitespace")
        if self.model_mode not in ("deterministic", "live"):
            raise ValueError("MODEL_MODE must be deterministic or live")
        if self.model_mode == "live" and (
            not self.model_name.startswith("openai:")
            or not self.model_name.removeprefix("openai:").strip()
        ):
            raise ValueError("live mode requires MODEL_NAME=openai:<model>")
        if not 1 <= self.health_port <= 65535:
            raise ValueError("HEALTH_PORT must be a valid TCP port")
        if not 1 <= self.model_timeout_seconds <= 60:
            raise ValueError("MODEL_TIMEOUT_SECONDS must be between 1 and 60")
        if not 1 <= self.max_concurrent_activities <= 32:
            raise ValueError("MAX_CONCURRENT_ACTIVITIES must be between 1 and 32")

    @classmethod
    def from_env(cls) -> "Settings":
        return cls(
            control_url=os.environ.get("CONTROL_URL", "http://api:8080"),
            control_token=os.environ.get("CONTROL_TOKEN", ""),
            temporal_address=os.environ.get("TEMPORAL_ADDRESS", "temporal:7233"),
            temporal_namespace=os.environ.get("TEMPORAL_NAMESPACE", "default"),
            model_mode=os.environ.get("MODEL_MODE", "deterministic"),
            model_name=os.environ.get("MODEL_NAME", ""),
            health_host=os.environ.get("HEALTH_HOST", "0.0.0.0"),
            health_port=int(os.environ.get("HEALTH_PORT", "8081")),
            model_timeout_seconds=float(os.environ.get("MODEL_TIMEOUT_SECONDS", "45")),
            max_concurrent_activities=int(os.environ.get("MAX_CONCURRENT_ACTIVITIES", "4")),
        )
