import json
import os
import subprocess
import sys

import pytest

from .helpers import helm_template

CONFIG = """
global:
  gitProviders:
    - github
"""

FALLBACK_MOUNT = "/etc/github-set-status"
TOKEN = "ghs-fake-token"

# Records the request of the task script instead of sending it.
RUNNER = """
import http.client, json, os, runpy, sys

class Response:
    status = int(os.environ.get("FAKE_STATUS", "201"))

    def read(self):
        return b'{"message": "fake"}'

def connection(scheme):
    class Connection:
        def __init__(self, host):
            self.host = host

        def request(self, method, url, body=None, headers=None):
            with open(os.environ["REQUEST_LOG"], "a") as log:
                log.write(json.dumps({
                    "scheme": scheme, "host": self.host, "method": method,
                    "url": url, "headers": headers,
                }) + "\\n")

        def getresponse(self):
            return Response()

    return Connection

http.client.HTTPSConnection = connection("https")
http.client.HTTPConnection = connection("http")
runpy.run_path(sys.argv[1], run_name="__main__")
"""


@pytest.fixture(scope="module")
def rendered():
    return helm_template(CONFIG)


def _run(rendered, tmp_path, workspace=None, fallback=None, status=201, **params):
    """workspace and fallback: the files of the two secret mounts."""
    spec = rendered["task"]["github-set-status"]["spec"]
    step = spec["steps"][0]

    mounts = {}
    for name, files in (("workspace", workspace), ("fallback", fallback)):
        mounts[name] = tmp_path / name
        if files is not None:
            mounts[name].mkdir()
            for key, value in files.items():
                (mounts[name] / key).write_text(value)

    values = {f"params.{p['name']}": p.get("default", "") for p in spec["params"]}
    values.update({"params.REPO_FULL_NAME": "org/app", "params.SHA": "aa922fe4",
                   "params.STATE": "pending", "params.AUTH_TYPE": "Token"})
    values.update({f"params.{name}": value for name, value in params.items()})
    values["workspaces.git-creds.bound"] = str(workspace is not None).lower()
    values["workspaces.git-creds.path"] = str(mounts["workspace"]) if workspace is not None else ""

    def resolve(text):
        for name, value in values.items():
            text = text.replace(f"$({name})", value)
        return text.replace(FALLBACK_MOUNT, str(mounts["fallback"]))

    env = {"PATH": os.environ["PATH"], "REQUEST_LOG": str(tmp_path / "requests"),
           "FAKE_STATUS": str(status)}
    env.update({e["name"]: resolve(e["value"]) for e in step["env"] if "value" in e})
    script = resolve(step["script"])
    assert "$(" not in script
    (tmp_path / "script.py").write_text(script)
    (tmp_path / "runner.py").write_text(RUNNER)

    result = subprocess.run(
        [sys.executable, str(tmp_path / "runner.py"), str(tmp_path / "script.py")],
        env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=30,
    )
    log = tmp_path / "requests"
    requests = [json.loads(line) for line in log.read_text().splitlines()] if log.exists() else []
    return result.returncode, result.stdout, requests


def test_token_is_read_from_the_workspace_file(rendered, tmp_path):
    code, output, requests = _run(
        rendered, tmp_path,
        workspace={"token": f"{TOKEN}\n", "id_rsa": "PRIVATE KEY"},
        fallback={"token": "other-token"},
        GIT_SOURCE_URL="https://github.com/org/app.git",
    )

    assert code == 0, output
    assert [r["headers"]["Authorization"] for r in requests] == [f"Token {TOKEN}"]
    assert requests[0]["method"] == "POST"
    assert requests[0]["url"] == "/repos/org/app/statuses/aa922fe4"
    assert f"Token file: {tmp_path}/workspace/token\n" in output
    assert TOKEN not in output


@pytest.mark.parametrize(
    "source_url, host, prefix",
    [
        ("https://github.com/org/app.git", "api.github.com", ""),
        ("git@github.com:org/app.git", "api.github.com", ""),
        ("ssh://git@ssh.github.com:443/org/app", "api.github.com", ""),
        ("https://git.example.com/org/app.git", "git.example.com", "/api/v3"),
        ("https://git.example.com:8443/org/app.git", "git.example.com:8443", "/api/v3"),
        ("git@git.example.com:org/app.git", "git.example.com", "/api/v3"),
        ("ssh://git@git.example.com:2222/org/app", "git.example.com", "/api/v3"),
    ],
)
def test_api_host_is_taken_from_the_clone_url(rendered, tmp_path, source_url, host, prefix):
    code, output, requests = _run(
        rendered, tmp_path, workspace={"token": TOKEN}, GIT_SOURCE_URL=source_url
    )

    assert code == 0, output
    assert (requests[0]["scheme"], requests[0]["host"]) == ("https", host)
    assert requests[0]["url"] == f"{prefix}/repos/org/app/statuses/aa922fe4"


@pytest.mark.parametrize(
    "source_url",
    ["https:///org/app.git", "https://", "https://[git.example.com/org/app.git",
     "https://git.example.com:port/org/app.git"],
)
def test_url_without_a_host_fails_before_the_request(rendered, tmp_path, source_url):
    code, output, requests = _run(
        rendered, tmp_path, workspace={"token": TOKEN}, GIT_SOURCE_URL=source_url
    )

    assert code == 1
    assert "No usable host in GIT_SOURCE_URL" in output
    assert "Traceback" not in output
    assert not requests


def test_fallback_secret_is_used_without_the_workspace(rendered, tmp_path):
    code, output, requests = _run(
        rendered, tmp_path,
        fallback={"api-token": TOKEN},
        GITHUB_TOKEN_SECRET_KEY="api-token",
    )

    assert code == 0, output
    assert requests[0]["headers"]["Authorization"] == f"Token {TOKEN}"
    assert (requests[0]["scheme"], requests[0]["host"]) == ("https", "api.github.com")
    assert f"Token file: {tmp_path}/fallback/api-token\n" in output
    assert TOKEN not in output


def test_host_params_apply_without_a_clone_url(rendered, tmp_path):
    code, output, requests = _run(
        rendered, tmp_path, workspace={"token": TOKEN},
        GITHUB_HOST_URL="http://fake-github:8080", API_PATH_PREFIX="/api/v3",
    )

    assert code == 0, output
    assert (requests[0]["scheme"], requests[0]["host"]) == ("http", "fake-github:8080")
    assert requests[0]["url"] == "/api/v3/repos/org/app/statuses/aa922fe4"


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
    spec = rendered["task"]["github-set-status"]["spec"]

    workspace = next(w for w in spec["workspaces"] if w["name"] == "git-creds")
    assert workspace["optional"] is True
    assert spec["volumes"] == [{
        "name": "githubtoken",
        "secret": {"secretName": "$(params.GITHUB_TOKEN_SECRET_NAME)", "optional": True},
    }]
    env = spec["steps"][0]["env"]
    assert not [e for e in env if "secretKeyRef" in e.get("valueFrom", {})]


def _callers(pipeline):
    spec = pipeline["spec"]
    return [
        task for task in spec.get("tasks", []) + spec.get("finally", [])
        if task.get("taskRef", {}).get("name") == "github-set-status"
    ]


def test_pipelines_bind_the_git_secret_workspace(rendered):
    checked = 0
    for name, pipeline in rendered["pipeline"].items():
        for task in _callers(pipeline):
            params = {p["name"]: p["value"] for p in task["params"]}
            assert "GITHUB_TOKEN_SECRET_NAME" not in params, name
            assert "GITHUB_TOKEN_SECRET_KEY" not in params, name
            assert params["GIT_SOURCE_URL"] == "$(params.git-source-url)", name
            assert task["workspaces"] == [{"name": "git-creds", "workspace": "git-creds"}], name
            assert {"name": "git-creds"} in pipeline["spec"]["workspaces"], name
            assert "git-source-url" in {p["name"] for p in pipeline["spec"]["params"]}, name
            checked += 1

    assert checked


def test_no_github_pipeline_or_task_names_ci_github(rendered):
    for kind in ("pipeline", "task"):
        for name, resource in rendered[kind].items():
            assert "ci-github" not in json.dumps(resource), name

    params = rendered["task"]["github-set-status"]["spec"]["params"]
    assert "GITHUB_TOKEN_SECRET_NAME" in {p["name"] for p in params}
