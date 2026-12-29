import json

import pytest

from .helpers import helm_template
from .task_script import run_script, secret_mounts, step_script

CONFIG = """
global:
  gitProviders:
    - bitbucket
"""

FALLBACK_MOUNT = "/etc/bitbucket-set-status"
TOKEN = "fake-api-token"


@pytest.fixture(scope="module")
def rendered():
    return helm_template(CONFIG)


def _run(rendered, tmp_path, workspace=None, fallback=None, status=201, **params):
    """workspace and fallback: the files of the two secret mounts."""
    mounts = secret_mounts(tmp_path, workspace=workspace, fallback=fallback)
    script, env = step_script(
        rendered["task"]["bitbucket-set-status"],
        {"BITBUCKET_HOST_URL": "api.bitbucket.org", "REPO_FULL_NAME": "org/app", "SHA": "aa922fe4",
         "STATE": "INPROGRESS", "KEY": "review", **params},
        mounts["workspace"] if workspace is not None else None,
    )
    return run_script(tmp_path, script.replace(FALLBACK_MOUNT, str(mounts["fallback"])), env, status)


def test_token_is_read_from_the_workspace_file(rendered, tmp_path):
    code, output, requests = _run(
        rendered, tmp_path,
        workspace={"token": f"{TOKEN}\n", "id_rsa": "PRIVATE KEY"},
        fallback={"token": "other-token"},
    )

    assert code == 0, output
    assert requests == [{
        "scheme": "https", "host": "api.bitbucket.org", "method": "POST",
        "url": "/2.0/repositories/org/app/commit/aa922fe4/statuses/build",
        "headers": {
            "User-Agent": "TektonCD, the peaceful cat",
            "Authorization": f"Bearer {TOKEN}",
            "Accept": "application/json",
            "Content-Type": "application/json",
        },
    }]
    assert f"Token file: {tmp_path}/workspace/token\n" in output
    assert TOKEN not in output


def test_fallback_secret_is_used_without_the_workspace(rendered, tmp_path):
    code, output, requests = _run(
        rendered, tmp_path,
        fallback={"api-token": TOKEN},
        BITBUCKET_TOKEN_SECRET_KEY="api-token",
    )

    assert code == 0, output
    assert [r["headers"]["Authorization"] for r in requests] == [f"Bearer {TOKEN}"]
    assert f"Token file: {tmp_path}/fallback/api-token\n" in output
    assert TOKEN not in output


def test_auth_type_sets_the_scheme_of_the_authorization_header(rendered, tmp_path):
    code, output, requests = _run(rendered, tmp_path, workspace={"token": TOKEN}, AUTH_TYPE="Basic")

    assert code == 0, output
    assert [r["headers"]["Authorization"] for r in requests] == [f"Basic {TOKEN}"]


@pytest.mark.parametrize(
    "workspace",
    [{"id_rsa": "PRIVATE KEY"}, {"token": "\n"}, {"token": f"{TOKEN}\n{TOKEN}"}],
)
def test_unusable_token_fails_before_the_request(rendered, tmp_path, workspace):
    code, output, requests = _run(rendered, tmp_path, workspace=workspace)

    assert code == 1
    assert "No usable token" in output
    assert "Traceback" not in output
    assert TOKEN not in output
    assert not requests


def test_failed_request_does_not_print_the_token(rendered, tmp_path):
    code, output, _ = _run(rendered, tmp_path, workspace={"token": TOKEN}, status=401)

    assert code == 1
    assert "401" in output
    assert TOKEN not in output


def test_secrets_of_the_task_are_optional(rendered):
    spec = rendered["task"]["bitbucket-set-status"]["spec"]

    workspace = next(w for w in spec["workspaces"] if w["name"] == "git-creds")
    assert workspace["optional"] is True
    assert [v for v in spec["volumes"] if v["name"] != "custom-ca"] == [{
        "name": "bitbuckettoken",
        "secret": {"secretName": "$(params.BITBUCKET_TOKEN_SECRET_NAME)", "optional": True},
    }]
    env = spec["steps"][0]["env"]
    assert not [e for e in env if "secretKeyRef" in e.get("valueFrom", {})]


def test_pipelines_bind_the_git_secret_workspace(rendered):
    checked = 0
    for name, pipeline in rendered["pipeline"].items():
        spec = pipeline["spec"]
        for task in spec.get("tasks", []) + spec.get("finally", []):
            if task.get("taskRef", {}).get("name") != "bitbucket-set-status":
                continue
            params = {p["name"]: p["value"] for p in task["params"]}
            assert "BITBUCKET_TOKEN_SECRET_NAME" not in params, name
            assert "BITBUCKET_TOKEN_SECRET_KEY" not in params, name
            assert params["BITBUCKET_HOST_URL"] == "api.bitbucket.org", name
            assert task["workspaces"] == [{"name": "git-creds", "workspace": "git-creds"}], name
            assert {"name": "git-creds"} in spec["workspaces"], name
            checked += 1

    assert checked


def test_no_bitbucket_pipeline_or_task_names_ci_bitbucket(rendered):
    for kind in ("pipeline", "task"):
        for name, resource in rendered[kind].items():
            assert "ci-bitbucket" not in json.dumps(resource), name

    params = rendered["task"]["bitbucket-set-status"]["spec"]["params"]
    assert "BITBUCKET_TOKEN_SECRET_NAME" in {p["name"] for p in params}
