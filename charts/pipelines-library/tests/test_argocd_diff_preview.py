import http.server
import json
import shutil

import pytest

from .helpers import helm_template
from .task_script import LocalServer, make_certificates, run_script, run_step, secret_mounts

GITOPS_PIPELINE = "gitlab-helm-gitops-sys-review"
DIFF_PREVIEW_TASK = "argocd-diff-preview"

BASE = """
global:
  dnsWildCard: "example.com"
  gitProviders:
    - gitlab
"""

ENABLED = (
    BASE
    + """
pipelines:
  argocdDiffPreview:
    enabled: true
"""
)

# The feature flag on, but the tasks themselves not installed. The pipeline
# references the diff preview Task by name, so rendering the step here would
# leave an unresolvable taskRef and fail the whole review pipeline - the
# opposite of the step's best-effort contract.
ENABLED_WITHOUT_TASKS = (
    BASE
    + """
pipelines:
  argocdDiffPreview:
    enabled: true
  deployableResources:
    tasks: false
"""
)


def _pipeline_task_names(config):
    chart = helm_template(config)
    pipeline = chart["pipeline"][GITOPS_PIPELINE]
    return chart, {task["name"] for task in pipeline["spec"]["tasks"]}


def test_diff_preview_absent_by_default():
    chart, task_names = _pipeline_task_names(BASE)

    assert DIFF_PREVIEW_TASK not in chart.get("task", {})
    assert DIFF_PREVIEW_TASK not in task_names


def test_diff_preview_wired_when_enabled():
    chart, task_names = _pipeline_task_names(ENABLED)

    assert DIFF_PREVIEW_TASK in chart["task"]
    assert DIFF_PREVIEW_TASK in task_names


def test_diff_preview_not_rendered_without_tasks():
    chart, task_names = _pipeline_task_names(ENABLED_WITHOUT_TASKS)

    assert DIFF_PREVIEW_TASK not in chart.get("task", {})
    assert DIFF_PREVIEW_TASK not in task_names


def test_diff_preview_rbac_follows_the_step():
    """RBAC is granted only when the step that uses it actually renders."""
    enabled = helm_template(ENABLED)
    without_tasks = helm_template(ENABLED_WITHOUT_TASKS)

    kubeconfig_role = "tekton-argocd-diff-preview-kubeconfig"
    assert kubeconfig_role in enabled["role"]
    assert kubeconfig_role not in without_tasks.get("role", {})

    def reaches_applications(chart):
        rules = chart["role"]["tekton-pipeline-role"]["rules"]
        return any("applications" in rule.get("resources", []) for rule in rules)

    assert reaches_applications(enabled)
    assert not reaches_applications(without_tasks)


def test_refspec_default_follows_the_step():
    """Branch heads are fetched only when the step needs them as a diff base."""

    def refspec(config):
        chart = helm_template(config)
        params = chart["pipeline"][GITOPS_PIPELINE]["spec"]["params"]
        return next(p for p in params if p["name"] == "git-refspec")["default"]

    assert refspec(ENABLED) == "+refs/heads/*:refs/remotes/origin/*"
    assert refspec(BASE) == ""
    assert refspec(ENABLED_WITHOUT_TASKS) == ""


@pytest.mark.parametrize("config", [BASE, ENABLED], ids=["default", "enabled"])
def test_gitops_review_taskrefs_all_resolve(config):
    """Guards the general failure this feature hit: a pipeline step referencing
    a Task whose own render condition is narrower than the step's.

    ENABLED_WITHOUT_TASKS is deliberately excluded: `deployableResources.tasks`
    is a chart-wide switch that renders no Tasks at all, so every pipeline's
    taskRefs dangle in that configuration - asserting otherwise would encode a
    promise the chart has never made.
    """
    chart = helm_template(config)
    rendered_tasks = set(chart.get("task", {}))

    for task in chart["pipeline"][GITOPS_PIPELINE]["spec"]["tasks"]:
        ref = task.get("taskRef")
        if ref and ref.get("kind", "Task") == "Task":
            assert ref["name"] in rendered_tasks, (
                f"pipeline {GITOPS_PIPELINE} step '{task['name']}' references "
                f"Task '{ref['name']}' which is not rendered"
            )


TOKEN = "glpat-fake-token"


@pytest.fixture(scope="module")
def enabled():
    return helm_template(ENABLED)


def _comment_script(enabled, tmp_path, source_url, workspace=None, fallback=None):
    spec = enabled["task"][DIFF_PREVIEW_TASK]["spec"]
    step = next(s for s in spec["steps"] if s["name"] == "comment-mr")
    mounts = secret_mounts(tmp_path, workspace=workspace, fallback=fallback)
    (tmp_path / "output").mkdir()
    (tmp_path / "output" / "diff.md").write_text("the diff")

    params = {p["name"]: p.get("default", "") for p in spec["params"]}
    params.update(GITOPS_URL=source_url, REPO_FULL_NAME="group/gitops", CHANGE_NUMBER="5")
    values = {f"params.{name}": value for name, value in params.items()}
    values["workspaces.git-creds.bound"] = str(workspace is not None).lower()
    values["workspaces.git-creds.path"] = str(mounts["workspace"]) if workspace is not None else ""

    def resolve(text):
        for name, value in values.items():
            text = text.replace(f"$({name})", value)
        return text

    env = {e["name"]: resolve(e["value"]) for e in step["env"] if "value" in e}
    script = resolve(step["script"]).replace("/etc/argocd-diff-preview", str(mounts["fallback"]))
    return script, env


def _comment(enabled, tmp_path, source_url, workspace=None, fallback=None):
    """Runs the comment step for a merge request that already has the preview note 7."""
    script, env = _comment_script(enabled, tmp_path, source_url, workspace, fallback)
    note = {"id": 7, "body": "<!-- argocd-diff-preview -->\nold"}
    return run_script(tmp_path, script, env=env, status=200, get=(200, json.dumps([note])))


@pytest.mark.parametrize(
    "source_url, host",
    [
        ("https://git.example.com/group/gitops.git", "git.example.com"),
        ("https://git.example.com:8443/group/gitops.git", "git.example.com:8443"),
    ],
)
def test_comment_goes_to_the_clone_host_with_the_token_of_its_git_server(
    enabled, tmp_path, source_url, host
):
    code, output, requests = _comment(
        enabled, tmp_path, source_url,
        workspace={"token": f"{TOKEN}\n"}, fallback={"token": "other-token"},
    )

    assert code == 0, output
    notes = "/api/v4/projects/group%2Fgitops/merge_requests/5/notes"
    assert [(r["method"], r["scheme"], r["host"], r["url"]) for r in requests] == [
        ("GET", "https", host, f"{notes}?per_page=100&page=1"),
        ("PUT", "https", host, f"{notes}/7"),
    ]
    assert {r["headers"]["PRIVATE-TOKEN"] for r in requests} == {TOKEN}
    assert all(r["headers"].get("User-Agent") for r in requests)
    assert TOKEN not in output


def test_comment_for_an_ssh_url_sends_no_request(enabled, tmp_path):
    code, output, requests = _comment(
        enabled, tmp_path, "ssh://git@git.example.com:2222/group/gitops",
        workspace={"token": TOKEN},
    )

    assert code == 1
    assert "No usable host in GITOPS_URL" in output
    assert not requests


def test_comment_uses_the_named_secret_without_the_workspace(enabled, tmp_path):
    code, output, requests = _comment(
        enabled, tmp_path, "https://git.example.com/group/gitops.git", fallback={"token": TOKEN}
    )

    assert code == 0, output
    assert requests[0]["headers"]["PRIVATE-TOKEN"] == TOKEN


def test_comment_without_a_usable_token_sends_no_request(enabled, tmp_path):
    code, output, requests = _comment(
        enabled, tmp_path, "https://git.example.com/group/gitops.git",
        workspace={"id_rsa": "PRIVATE KEY"}, fallback={"token": TOKEN},
    )

    assert code == 1
    assert "No usable token" in output
    assert not requests


def test_pipeline_binds_the_git_secret_of_the_run(enabled):
    tasks = enabled["pipeline"][GITOPS_PIPELINE]["spec"]["tasks"]
    preview = next(t for t in tasks if t["name"] == DIFF_PREVIEW_TASK)

    assert {"name": "git-creds", "workspace": "git-creds"} in preview["workspaces"]
    assert "ci-gitlab" not in json.dumps(enabled["task"][DIFF_PREVIEW_TASK])


class GitLab:
    def __init__(self, certificate, notes=(), redirected=None, location=None):
        self.requests = []
        outer = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                self.rfile.read(int(self.headers.get("Content-Length") or 0))
                outer.requests.append((self.command, self.headers.get("PRIVATE-TOKEN")))
                body = json.dumps(notes if self.command == "GET" else {"id": 8}).encode()
                if self.command == redirected:
                    self.send_response(302)
                    self.send_header("Location", location)
                    body = b""
                else:
                    self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            do_POST = do_PUT = do_GET

            def log_message(self, *args):
                pass

        files = (certificate / "server.crt", certificate / "server.key") if certificate else ()
        self._server = LocalServer(Handler, *files)
        self.host = f"localhost:{self._server.server_port}"
        self.close = self._server.close


@pytest.fixture(scope="module")
def certificate(tmp_path_factory):
    if shutil.which("openssl") is None:
        pytest.skip("The local HTTPS server needs openssl")
    return make_certificates(tmp_path_factory.mktemp("certificate"), "private-ca", strict=True)


@pytest.fixture(scope="module")
def certificate_not_strict(tmp_path_factory):
    if shutil.which("openssl") is None:
        pytest.skip("The local HTTPS server needs openssl")
    return make_certificates(tmp_path_factory.mktemp("not-strict"), "private-ca")


def _run_comment_step(enabled, tmp_path, gitlab, ca_file, **extra_env):
    script, env = _comment_script(
        enabled, tmp_path, f"https://{gitlab.host}/group/gitops.git", workspace={"token": TOKEN}
    )
    return run_step(
        tmp_path, script.replace("/etc/custom-certs/ca.crt", str(ca_file)), {**env, **extra_env},
        cwd=tmp_path,
    )


def test_a_private_ca_that_git_accepts_is_trusted(enabled, tmp_path, certificate_not_strict):
    gitlab = GitLab(certificate_not_strict)
    try:
        code, log = _run_comment_step(enabled, tmp_path, gitlab, certificate_not_strict / "ca.crt")
    finally:
        gitlab.close()

    assert code == 0, log
    assert gitlab.requests == [("GET", TOKEN), ("POST", TOKEN)]


def test_an_empty_ca_file_is_ignored(enabled, tmp_path, certificate):
    empty = tmp_path / "empty.crt"
    empty.touch()
    gitlab = GitLab(certificate)
    try:
        code, log = _run_comment_step(
            enabled, tmp_path, gitlab, empty, SSL_CERT_FILE=str(certificate / "ca.crt"))
    finally:
        gitlab.close()

    assert code == 0, log
    assert gitlab.requests == [("GET", TOKEN), ("POST", TOKEN)]


@pytest.mark.parametrize("scheme", ["https", "http"])
@pytest.mark.parametrize("notes, sent", [
    ([{"id": 7, "body": "<!-- argocd-diff-preview -->\nold"}], ["GET", "PUT"]),
    ([], ["GET", "POST"]),
    ([], ["GET"]),
], ids=["update", "create", "read"])
def test_a_redirect_is_not_followed(enabled, tmp_path, certificate, scheme, notes, sent):
    other = GitLab(certificate if scheme == "https" else None)
    gitlab = GitLab(certificate, notes, redirected=sent[-1],
                    location=f"{scheme}://{other.host}/moved?key=redirect-key")
    try:
        code, log = _run_comment_step(enabled, tmp_path, gitlab, certificate / "ca.crt")
    finally:
        gitlab.close()
        other.close()

    assert not other.requests
    assert code == 1, log
    assert gitlab.requests == [(method, TOKEN) for method in sent]
    assert f"{gitlab.host} answered {sent[-1]} with HTTP 302" in log
    assert "Traceback" not in log
    assert TOKEN not in log
    assert "redirect-key" not in log
