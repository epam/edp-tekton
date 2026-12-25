import json

import pytest

from .helpers import helm_template
from .task_script import run_script, secret_mounts

CONFIG = """
global:
  gitProviders:
    - github
"""

FALLBACK_MOUNT = "/etc/github-set-status"
TOKEN = "ghs-fake-token"
RESOLVED_SHA = "7fd1a60b01f91b314f59955a4e4d4e80d8edf11d"


@pytest.fixture(scope="module")
def rendered():
    return helm_template(CONFIG)


def _run(rendered, tmp_path, workspace=None, fallback=None, status=201, get=None, **params):
    """workspace and fallback: the files of the two secret mounts."""
    spec = rendered["task"]["github-set-status"]["spec"]
    step = spec["steps"][0]

    mounts = secret_mounts(tmp_path, workspace=workspace, fallback=fallback)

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

    env = {e["name"]: resolve(e["value"]) for e in step["env"] if "value" in e}
    return run_script(tmp_path, resolve(step["script"]), env, status, get)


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


@pytest.mark.parametrize("source_url, host, prefix", [
    ("https://github.com/org/app.git", "api.github.com", ""),
    ("https://git.example.com:8443/org/app.git", "git.example.com:8443", "/api/v3"),
])
@pytest.mark.parametrize("revision, path", [
    ("main", "main"),
    ("feature/a#1", "feature/a%231"),
])
def test_empty_sha_is_resolved_from_the_revision(
    rendered, tmp_path, source_url, host, prefix, revision, path,
):
    code, output, requests = _run(
        rendered, tmp_path, workspace={"token": TOKEN}, get=(200, RESOLVED_SHA),
        GIT_SOURCE_URL=source_url, SHA="", REVISION=revision,
    )

    assert code == 0, output
    assert [(r["method"], r["scheme"], r["host"], r["url"]) for r in requests] == [
        ("GET", "https", host, f"{prefix}/repos/org/app/commits/{path}"),
        ("POST", "https", host, f"{prefix}/repos/org/app/statuses/{RESOLVED_SHA}"),
    ]
    assert requests[0]["headers"]["Authorization"] == f"Token {TOKEN}"
    assert requests[0]["headers"]["Accept"] == "application/vnd.github.v3.sha"
    assert f"has been set on org/app#{RESOLVED_SHA}" in output
    assert TOKEN not in output


@pytest.mark.parametrize("status, body", [
    (422, '{"message": "No commit found for SHA: no-such-branch"}'),
    (404, '{"message": "Not Found"}'),
    (200, "<html>login</html>"),
])
def test_unresolved_revision_fails_with_its_name(rendered, tmp_path, status, body):
    code, output, requests = _run(
        rendered, tmp_path, workspace={"token": TOKEN}, get=(status, body),
        SHA="", REVISION="no-such-branch",
    )

    assert code == 1
    assert f"Cannot resolve revision 'no-such-branch' of org/app: HTTP {status}" in output
    assert body in output
    assert "Traceback" not in output
    assert TOKEN not in output
    assert [r["method"] for r in requests] == ["GET"]


def test_empty_sha_and_revision_fail_before_the_request(rendered, tmp_path):
    code, output, requests = _run(rendered, tmp_path, workspace={"token": TOKEN}, SHA="", REVISION="")

    assert code == 1
    assert "SHA and REVISION are empty" in output
    assert not requests


def test_given_sha_makes_no_extra_request(rendered, tmp_path):
    code, output, requests = _run(
        rendered, tmp_path, workspace={"token": TOKEN}, SHA="aa922fe4", REVISION="main",
    )

    assert code == 0, output
    assert [(r["method"], r["url"]) for r in requests] == [("POST", "/repos/org/app/statuses/aa922fe4")]


def test_secrets_of_the_task_are_optional(rendered):
    spec = rendered["task"]["github-set-status"]["spec"]

    workspace = next(w for w in spec["workspaces"] if w["name"] == "git-creds")
    assert workspace["optional"] is True
    assert [v for v in spec["volumes"] if v["name"] != "custom-ca"] == [{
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


def test_pipelines_pass_the_revision_when_the_sha_can_be_empty(rendered):
    checked = set()
    for name, pipeline in rendered["pipeline"].items():
        for task in _callers(pipeline):
            params = {p["name"]: p["value"] for p in task["params"]}
            where = f"{name}/{task['name']}"
            if params["SHA"] == "$(tasks.fetch-repository.results.commit)":
                checked.add("build")
                continue
            assert params["SHA"] == "$(params.gitsha)", where
            assert params.get("REVISION") == "$(params.git-source-revision)", where
            assert "git-source-revision" in {p["name"] for p in pipeline["spec"]["params"]}, where
            checked.add("review")

    assert checked == {"build", "review"}


def test_no_github_pipeline_or_task_names_ci_github(rendered):
    for kind in ("pipeline", "task"):
        for name, resource in rendered[kind].items():
            assert "ci-github" not in json.dumps(resource), name

    params = rendered["task"]["github-set-status"]["spec"]["params"]
    assert "GITHUB_TOKEN_SECRET_NAME" in {p["name"] for p in params}
