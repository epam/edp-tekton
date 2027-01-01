import json
import os
import subprocess

import pytest

from .helpers import helm_template

CONFIG = """
global:
  dnsWildCard: "example.com"
"""

PAYLOAD = {"nano": {"imageTag": "1.0", "customValues": True}}

TOWER_CLI = """#!/bin/sh
printf '%s\\n' "$*" >> "$CALLS"
[ "$1" != job ] || exit "$JOB_EXIT_CODE"
"""


@pytest.fixture(scope="module")
def script():
    return helm_template(CONFIG)["task"]["deploy-ansible-awx"]["spec"]["steps"][0]["script"]


def run(tmp_path, script, payload, job_exit_code=0):
    result = tmp_path / "result"
    calls = tmp_path / "calls"
    tower_cli = tmp_path / "tower-cli"
    tower_cli.write_text(TOWER_CLI)
    tower_cli.chmod(0o755)
    script = script.replace("$(results.APPLICATIONS_PAYLOAD.path)", str(result))
    assert "$(params." not in script and "$(results." not in script

    process = subprocess.run(
        ["sh", "-c", script],
        env={
            "PATH": f"{tmp_path}:{os.environ['PATH']}",
            "CALLS": str(calls),
            "JOB_EXIT_CODE": str(job_exit_code),
            "APPLICATIONS_PAYLOAD": json.dumps(payload),
            "DEPLOYMENT_FLOW": "web",
            "ENVIRONMENT": "qa",
            "AWX_HOST": "https://awx.example.com",
            "AWX_USERNAME": "user",
            "AWX_PASSWORD": "fake",
        },
        stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=30,
    )
    return process, calls.read_text().splitlines(), result.read_text() if result.exists() else None


def test_job_is_launched_and_result_is_written(tmp_path, script):
    process, calls, result = run(tmp_path, script, PAYLOAD)

    assert process.returncode == 0, process.stdout
    job = [c for c in calls if c.startswith("job launch")]
    assert len(job) == 1
    assert "--inventory=web " in job[0] and job[0].endswith("--limit=web_qa")
    extra_vars = job[0].split("--extra-vars=")[1].split(" --inventory=")[0]
    assert json.loads(extra_vars) == {"APPLICATIONS_PAYLOAD": PAYLOAD, "STAGE": "qa", "PIPELINE": "web"}
    assert json.loads(result) == PAYLOAD


def test_failed_job_fails_the_step(tmp_path, script):
    process, _, result = run(tmp_path, script, PAYLOAD, job_exit_code=3)

    assert process.returncode == 3
    assert result is None


def test_large_payload_gives_an_empty_result(tmp_path, script):
    payload = {f"app-{i}": {"imageTag": "0.1.0-SNAPSHOT.1"} for i in range(120)}
    process, _, result = run(tmp_path, script, payload)

    assert process.returncode == 0, process.stdout
    assert json.loads(result) == {}
