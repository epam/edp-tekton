import json

import pytest

from .helpers import helm_template
from .task_script import run_script, secret_mounts

CONFIG = """
global:
  gitProviders:
    - gitlab
"""

TOKEN = "glpat-fake-token"

TASKS = {
    "gitlab-set-status": {"SHA": "aa922fe4", "TARGET_URL": "https://portal.example.com/run/1",
                          "STATE": "running"},
    "gitlab-set-label": {"MR_IID": "1", "ADD_LABELS": "passed"},
}


@pytest.fixture(scope="module")
def rendered():
    return helm_template(CONFIG)


def _run(rendered, tmp_path, task, workspace=None, fallback=None, status=201, **params):
    """workspace and fallback: the files of the two secret mounts."""
    spec = rendered["task"][task]["spec"]
    mounts = secret_mounts(tmp_path, workspace=workspace, fallback=fallback)

    values = {f"params.{p['name']}": p.get("default", "") for p in spec["params"]}
    values["params.REPO_FULL_NAME"] = "group/app"
    values.update({f"params.{name}": value for name, value in {**TASKS[task], **params}.items()})
    values["workspaces.git-creds.bound"] = str(workspace is not None).lower()
    values["workspaces.git-creds.path"] = str(mounts["workspace"]) if workspace is not None else ""

    script = spec["steps"][0]["script"].replace(f"/etc/{task}", str(mounts["fallback"]))
    for name, value in values.items():
        script = script.replace(f"$({name})", value)
    return run_script(tmp_path, script, status=status)


@pytest.mark.parametrize("task", TASKS)
@pytest.mark.parametrize(
    "source_url, host",
    [
        ("https://gitlab.com/group/app.git", "gitlab.com"),
        ("https://git.example.com:8443/group/app.git", "git.example.com:8443"),
        ("https://user@git.example.com:8443/group/app.git", "git.example.com:8443"),
        ("ssh://git@git.example.com:2222/group/app", "git.example.com"),
        ("git@git.example.com:group/app.git", "git.example.com"),
        ("gitlab.com", "gitlab.com"),
    ],
)
def test_api_host_is_taken_from_the_url(rendered, tmp_path, task, source_url, host):
    code, output, requests = _run(
        rendered, tmp_path, task, workspace={"token": TOKEN}, GITLAB_HOST_URL=source_url
    )

    assert code == 0, output
    assert [(r["scheme"], r["host"]) for r in requests] == [("https", host)]
    assert requests[0]["url"].startswith("/api/v4/projects/group%2Fapp/")


@pytest.mark.parametrize("task", TASKS)
@pytest.mark.parametrize(
    "source_url",
    ["", "https:///group/app.git", "https://", "https://[git.example.com/group/app.git",
     "https://git.example.com:port/group/app.git"],
)
def test_url_without_a_host_fails_before_the_request(rendered, tmp_path, task, source_url):
    code, output, requests = _run(
        rendered, tmp_path, task, workspace={"token": TOKEN}, GITLAB_HOST_URL=source_url
    )

    assert code == 1
    assert "No usable host in GITLAB_HOST_URL" in output
    assert "Traceback" not in output
    assert not requests


@pytest.mark.parametrize("task", TASKS)
def test_token_is_read_from_the_workspace_file(rendered, tmp_path, task):
    code, output, requests = _run(
        rendered, tmp_path, task,
        workspace={"token": f"{TOKEN}\n", "id_rsa": "PRIVATE KEY"},
        fallback={"token": "other-token"},
    )

    assert code == 0, output
    assert requests[0]["headers"]["Authorization"] == f"Bearer {TOKEN}"
    assert f"Token file: {tmp_path}/workspace/token\n" in output
    assert TOKEN not in output


@pytest.mark.parametrize("task", TASKS)
def test_fallback_secret_is_used_without_the_workspace(rendered, tmp_path, task):
    code, output, requests = _run(
        rendered, tmp_path, task,
        fallback={"api-token": TOKEN}, GITLAB_TOKEN_SECRET_KEY="api-token",
    )

    assert code == 0, output
    assert requests[0]["headers"]["Authorization"] == f"Bearer {TOKEN}"
    assert TOKEN not in output


@pytest.mark.parametrize("task", TASKS)
@pytest.mark.parametrize(
    "workspace",
    [{"id_rsa": "PRIVATE KEY"}, {"token": "\n"}, {"token": f"{TOKEN}\n{TOKEN}"}],
)
def test_unusable_token_fails_before_the_request(rendered, tmp_path, task, workspace):
    code, output, requests = _run(rendered, tmp_path, task, workspace=workspace)

    assert code == 1
    assert "No usable token" in output
    assert "Traceback" not in output
    assert TOKEN not in output
    assert not requests


@pytest.mark.parametrize("task", TASKS)
def test_failed_request_does_not_print_the_token(rendered, tmp_path, task):
    code, output, _ = _run(rendered, tmp_path, task, workspace={"token": TOKEN}, status=401)

    assert code == 1
    assert "401" in output
    assert TOKEN not in output


@pytest.mark.parametrize("task", TASKS)
def test_secrets_of_the_task_are_optional(rendered, task):
    spec = rendered["task"][task]["spec"]

    workspace = next(w for w in spec["workspaces"] if w["name"] == "git-creds")
    assert workspace["optional"] is True
    assert [v for v in spec["volumes"] if v["name"] != "custom-ca"] == [{
        "name": "gitlabtoken",
        "secret": {"secretName": "$(params.GITLAB_TOKEN_SECRET_NAME)", "optional": True},
    }]
    step = spec["steps"][0]
    assert step["volumeMounts"] == [
        {"name": "gitlabtoken", "mountPath": f"/etc/{task}"},
        {"name": "custom-ca", "mountPath": "/etc/custom-certs", "readOnly": True},
    ]
    assert not [e for e in step.get("env", []) if "secretKeyRef" in e.get("valueFrom", {})]


def test_pipelines_bind_the_git_secret_workspace(rendered):
    checked = 0
    for name, pipeline in rendered["pipeline"].items():
        spec = pipeline["spec"]
        for task in spec.get("tasks", []) + spec.get("finally", []):
            if task.get("taskRef", {}).get("name") not in TASKS:
                continue
            params = {p["name"]: p["value"] for p in task["params"]}
            assert "GITLAB_TOKEN_SECRET_NAME" not in params, name
            assert "GITLAB_TOKEN_SECRET_KEY" not in params, name
            assert params["GITLAB_HOST_URL"] == "$(params.git-source-url)", name
            assert task["workspaces"] == [{"name": "git-creds", "workspace": "git-creds"}], name
            assert {"name": "git-creds"} in spec["workspaces"], name
            checked += 1

    assert checked


def test_no_gitlab_pipeline_or_task_names_ci_gitlab(rendered):
    for kind in ("pipeline", "task"):
        for name, resource in rendered[kind].items():
            assert "ci-gitlab" not in json.dumps(resource), name
