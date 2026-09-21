#!/usr/bin/env python3
"""Recreate local containers, retain volumes, and verify workflow/artifact persistence."""

import hashlib
import json
import time

from races import cancel, compose
from smoke import ROOT, create, request, require_deterministic_agent, wait_ready, wait_state


def main():
    require_deterministic_agent()
    report_path = ROOT / ".local/smoke-result.json"
    if not report_path.exists():
        raise SystemExit("Run scripts/smoke.py successfully before this test.")
    smoke = json.loads(report_path.read_text())
    published_id = smoke["successful_run_id"]
    wait_ready()
    published = wait_state(published_id, "SUCCEEDED")
    original = request("GET", f"/v1/runs/{published_id}/artifact")
    original_events = request("GET", f"/v1/runs/{published_id}/events")
    assert hashlib.sha256(original).hexdigest() == smoke["artifact_sha256"]

    pending_id, _, _ = create("Persisted approval across container recreation",
                              approval_timeout_seconds=600)
    pending = wait_state(pending_id, "WAITING_APPROVAL")
    print("Recreating Compose containers; retaining all named volumes.", flush=True)
    try:
        compose("down", "--timeout", "35")
    finally:
        # Even an interrupted stop should leave a running local environment.
        # No --volumes option is used; application/history/artifacts survive.
        compose("up", "-d", "--wait", "--wait-timeout", "180")
    wait_ready()
    restored = wait_state(published_id, "SUCCEEDED")
    assert restored["artifact_key"] == published["artifact_key"]
    assert request("GET", f"/v1/runs/{published_id}/artifact") == original
    assert request("GET", f"/v1/runs/{published_id}/events") == original_events
    print("PASS: completed run, ordered events, and exact artifact bytes survived.", flush=True)

    restored_pending = wait_state(pending_id, "WAITING_APPROVAL")
    assert restored_pending["approval"] == pending["approval"]
    assert restored_pending["model_requests"] == pending["model_requests"] == 1
    cancel(pending_id)
    wait_state(pending_id, "CANCELLED")
    print("PASS: persisted approval resumed and accepted cancellation after recreation.", flush=True)

    result = {
        "checked_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "checks": ["published run/events/artifact persist across container recreation",
                   "pending workflow resumes with unchanged approval and model result"],
        "successful_run_id": published_id,
        "recovered_run_id": pending_id,
        "artifact_sha256": hashlib.sha256(original).hexdigest(),
        "volumes_preserved": True,
        "moto_state_recreated": True,
        "real_aws_used": False,
    }
    (ROOT / ".local/persistence-result.json").write_text(json.dumps(result, indent=2) + "\n")
    print("Completed 2 persistence checks; report saved in .local/persistence-result.json")


if __name__ == "__main__":
    main()
