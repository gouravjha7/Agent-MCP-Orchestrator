#!/usr/bin/env python3
"""Exercise local admission and cancellation races with deterministic agents.

The --recovery cases stop and restart the single local Go worker. Run after
scripts/smoke.py, when the Compose stack is healthy. No real AWS or model calls.
"""

import argparse
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
import json
import subprocess
import threading
import time
import uuid

from smoke import ROOT, create, decide, request, require_deterministic_agent, wait_ready, wait_state


CHECKS = []


def check(name):
    CHECKS.append(name)
    print("PASS:", name, flush=True)


def compose(*args):
    result = subprocess.run(
        ["docker", "compose", *args],
        cwd=ROOT,
        text=True,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        timeout=220,
        check=False,
    )
    if result.returncode:
        # Docker errors can include expanded environment data. Keep captured
        # diagnostics out of the public report and console.
        raise RuntimeError("Docker Compose command failed; inspect the local stack.")
    return result.stdout.strip()


@contextmanager
def stopped_worker():
    try:
        compose("stop", "--timeout", "35", "worker")
        yield
    finally:
        # Restore polling even when an assertion or HTTP request fails.
        compose("up", "-d", "--no-deps", "--wait", "--wait-timeout", "180", "worker")


def durable_counts(run_id):
    # A canonical UUID contains only hex and hyphens, so it is safe to insert
    # into this fixed read-only SQL statement without accepting arbitrary SQL.
    safe_id = str(uuid.UUID(run_id))
    query = (
        "SELECT "
        f"(SELECT count(*) FROM commands WHERE run_id='{safe_id}' AND kind='start'),"
        f"(SELECT count(*) FROM model_turns WHERE run_id='{safe_id}'),"
        f"(SELECT count(*) FROM model_attempts WHERE run_id='{safe_id}');"
    )
    raw = compose(
        "exec", "-T", "postgres", "psql", "-U", "orchestrator",
        "-d", "orchestrator", "-A", "-t", "-c", query,
    )
    return tuple(int(value) for value in raw.split("|"))


def cancel(run_id):
    return request(
        "POST", f"/v1/runs/{run_id}/cancel", {}, str(uuid.uuid4()), expected=202
    )


def assert_no_dispatch(run_id, artifact_status=409):
    events = request("GET", f"/v1/runs/{run_id}/events")
    assert not any(
        event["type"] in {"tool.dispatch_intent", "tool.succeeded"} for event in events
    ), "Cancellation allowed a new tool dispatch."
    request("GET", f"/v1/runs/{run_id}/artifact", expected=artifact_status)


def concurrent_admission():
    key = str(uuid.uuid4())
    body = {"topic": "Concurrent local admission race", "approval_timeout_seconds": 300}
    barrier = threading.Barrier(16)

    def admit(_):
        barrier.wait(timeout=20)
        return request("POST", "/v1/runs", body, key, expected=202)["run_id"]

    with ThreadPoolExecutor(max_workers=16) as pool:
        run_ids = list(pool.map(admit, range(16)))
    assert len(set(run_ids)) == 1, "Concurrent duplicate requests created different runs."
    run_id = run_ids[0]
    pending = wait_state(run_id, "WAITING_APPROVAL")
    assert pending["model_requests"] == 1, "Duplicate admission consumed extra model requests."
    assert durable_counts(run_id) == (1, 1, 1), "Duplicate commands or model turns were persisted."
    events = request("GET", f"/v1/runs/{run_id}/events")
    assert sum(event["type"] == "run.accepted" for event in events) == 1
    cancel(run_id)
    wait_state(run_id, "CANCELLED")
    assert_no_dispatch(run_id)
    check("16 concurrent duplicate admissions produce one run, start command, and model turn")
    return run_id


def approve_then_cancel():
    run_id, _, _ = create("Approval then cancellation ordering race", approval_timeout_seconds=300)
    pending = wait_state(run_id, "WAITING_APPROVAL")
    with stopped_worker():
        decide(run_id, pending, approved=True)
        cancel(run_id)
        fenced = request("GET", f"/v1/runs/{run_id}")
        assert fenced["status"] == "CANCEL_REQUESTED"
        assert fenced["approval"]["approval"] == "approved"
    finished = wait_state(run_id, "CANCELLED")
    assert finished["approval"]["state"] == "PROPOSED"
    assert_no_dispatch(run_id)
    check("persisted cancellation fences queued approval before worker resumes")
    return run_id


def cancel_before_execution():
    with stopped_worker():
        run_id, _, _ = create("Cancellation before first workflow task", approval_timeout_seconds=300)
        cancel(run_id)
        fenced = request("GET", f"/v1/runs/{run_id}")
        assert fenced["status"] == "CANCEL_REQUESTED"
        assert fenced["model_requests"] == 0
    finished = wait_state(run_id, "CANCELLED")
    assert finished["model_requests"] == 0
    assert "approval" not in finished
    assert durable_counts(run_id) == (1, 0, 0), "Cancelled run admitted a model turn."
    assert_no_dispatch(run_id, artifact_status=404)
    check("cancellation before workflow polling consumes no model request and creates no operation")
    return run_id


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--recovery", action="store_true",
        help="Also stop/restart the Go worker for two deterministic cancellation races.",
    )
    args = parser.parse_args()
    require_deterministic_agent()
    wait_ready()
    run_ids = {"concurrent_admission": concurrent_admission()}
    if args.recovery:
        run_ids["approve_then_cancel"] = approve_then_cancel()
        run_ids["cancel_before_execution"] = cancel_before_execution()
    report = {
        "checked_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "checks": CHECKS,
        "run_ids": run_ids,
        "recovery_tested": args.recovery,
        "model_mode": "deterministic",
        "real_aws_used": False,
    }
    (ROOT / ".local").mkdir(exist_ok=True)
    (ROOT / ".local/races-result.json").write_text(json.dumps(report, indent=2) + "\n")
    print(f"Completed {len(CHECKS)} race checks; report saved in .local/races-result.json")


if __name__ == "__main__":
    main()
