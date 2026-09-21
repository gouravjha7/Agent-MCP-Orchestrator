"""Container entry point with bounded concurrency and graceful shutdown."""

import asyncio
import logging
import signal
from contextlib import suppress
from datetime import timedelta

import httpx
from temporalio.client import Client
from temporalio.worker import Worker

from .activities import AgentActivities
from .config import Settings
from .control import ControlClient
from .model import ResearchAgent


async def health_connection(reader: asyncio.StreamReader, writer: asyncio.StreamWriter) -> None:
    try:
        async with asyncio.timeout(2):
            first_line = await reader.readline()
            healthy = first_line in (b"GET /healthz HTTP/1.1\r\n", b"GET /healthz HTTP/1.0\r\n")
            status, body = (b"200 OK", b"ok\n") if healthy else (b"404 Not Found", b"not found\n")
            writer.write(
                b"HTTP/1.1 "
                + status
                + b"\r\nContent-Type: text/plain\r\nContent-Length: "
                + str(len(body)).encode()
                + b"\r\nConnection: close\r\n\r\n"
                + body
            )
            await writer.drain()
    except (TimeoutError, ValueError, ConnectionError):
        pass
    finally:
        writer.close()
        with suppress(ConnectionError):
            await writer.wait_closed()


async def main() -> None:
    settings = Settings.from_env()
    stop = asyncio.Event()
    loop = asyncio.get_running_loop()
    for sig in (signal.SIGINT, signal.SIGTERM):
        loop.add_signal_handler(sig, stop.set)

    client = await Client.connect(settings.temporal_address, namespace=settings.temporal_namespace)
    async with httpx.AsyncClient(
        base_url=settings.control_url,
        timeout=httpx.Timeout(10, connect=3),
        limits=httpx.Limits(max_connections=8, max_keepalive_connections=4),
        trust_env=False,
    ) as http:
        activities = AgentActivities(
            ControlClient(http, settings.control_token), ResearchAgent(settings)
        )
        async with Worker(
            client,
            task_queue="agent-python-v1",
            activities=[activities.decide],
            max_concurrent_activities=settings.max_concurrent_activities,
            graceful_shutdown_timeout=timedelta(seconds=15),
            max_heartbeat_throttle_interval=timedelta(seconds=5),
        ):
            # This is process liveness after connection/startup, not a promise that
            # remote dependencies remain available. The Temporal poller reconnects.
            server = await asyncio.start_server(
                health_connection, settings.health_host, settings.health_port, limit=4096
            )
            async with server:
                logging.getLogger(__name__).info("Agent worker started")
                await stop.wait()


if __name__ == "__main__":
    logging.basicConfig(level=logging.WARNING)
    try:
        asyncio.run(main())
    except Exception:
        # Fail closed without echoing configuration, URLs, or credentials to logs.
        logging.getLogger(__name__).error("Agent worker stopped unexpectedly")
        raise SystemExit(1) from None
