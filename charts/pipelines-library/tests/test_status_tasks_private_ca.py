import ast
import http.server
import os
import shutil
import subprocess
import sys

import pytest

from .helpers import helm_template
from .task_script import LocalServer, make_certificates, secret_mounts

pytestmark = pytest.mark.skipif(
    shutil.which("openssl") is None, reason="The local HTTPS server needs openssl"
)

CONFIG = """
global:
  gitProviders:
    - github
    - gitlab
    - bitbucket
"""

TOKEN = "fake-status-token"
SHA = "a" * 40

# Task name: params that point the Task at the server, and the expected request.
TASKS = {
    "github-set-status": (
        lambda host: {
            "GIT_SOURCE_URL": f"https://{host}/org/repo.git",
            "REPO_FULL_NAME": "org/repo",
            "SHA": SHA,
            "STATE": "success",
        },
        ("POST", f"/api/v3/repos/org/repo/statuses/{SHA}"),
    ),
    "gitlab-set-status": (
        lambda host: {
            "GITLAB_HOST_URL": f"https://{host}/org/repo.git",
            "REPO_FULL_NAME": "org/repo",
            "SHA": SHA,
            "STATE": "success",
        },
        ("POST", f"/api/v4/projects/org%2Frepo/statuses/{SHA}"),
    ),
    "gitlab-set-label": (
        lambda host: {
            "GITLAB_HOST_URL": f"https://{host}/org/repo.git",
            "REPO_FULL_NAME": "org/repo",
            "MR_IID": "7",
            "ADD_LABELS": "passed",
        },
        ("PUT", "/api/v4/projects/org%2Frepo/merge_requests/7"),
    ),
    "bitbucket-set-status": (
        lambda host: {
            "BITBUCKET_HOST_URL": host,
            "API_PATH_PREFIX": "/2.0/repositories/",
            "REPO_FULL_NAME": "org/repo",
            "SHA": SHA,
            "STATE": "SUCCESSFUL",
            "KEY": "build",
        },
        ("POST", f"/2.0/repositories/org/repo/commit/{SHA}/statuses/build"),
    ),
}


@pytest.fixture(scope="module")
def tasks():
    return helm_template(CONFIG, show_only=[f"templates/tasks/{name}.yaml" for name in TASKS])["task"]


@pytest.fixture(scope="module")
def certificate(tmp_path_factory):
    return make_certificates(tmp_path_factory.mktemp("certificate"), "private-ca")


@pytest.fixture(scope="module")
def public_certificate(tmp_path_factory):
    return make_certificates(tmp_path_factory.mktemp("public-certificate"), "public-ca", strict=True)


@pytest.fixture(scope="module")
def other_ca(tmp_path_factory):
    """A CA that did not sign the certificate of the server."""
    return make_certificates(tmp_path_factory.mktemp("other-ca"), "other-ca", strict=True) / "ca.crt"


class GitProvider:
    def __init__(self, certificate):
        self.requests = []
        outer = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_POST(self):
                self.rfile.read(int(self.headers.get("Content-Length") or 0))
                outer.requests.append((self.command, self.path.split("?")[0]))
                self.send_response(201)
                self.end_headers()
                self.wfile.write(b"{}")

            do_PUT = do_POST

            def log_message(self, *args):
                pass

        self._server = LocalServer(Handler, certificate / "server.crt", certificate / "server.key")
        self.host = f"localhost:{self._server.server_port}"

    def close(self):
        self._server.close()


@pytest.fixture
def provider(certificate):
    server = GitProvider(certificate)
    yield server
    server.close()


@pytest.fixture
def public_provider(public_certificate):
    server = GitProvider(public_certificate)
    yield server
    server.close()


def step_script(tasks, name, params, workspace):
    spec = tasks[name]["spec"]
    values = {f"params.{p['name']}": p.get("default", "") for p in spec["params"]}
    values.update({f"params.{key}": value for key, value in params.items()})
    values.update({"workspaces.git-creds.bound": "true",
                   "workspaces.git-creds.path": str(workspace)})

    def resolve(text):
        for key, value in values.items():
            text = text.replace(f"$({key})", value)
        return text

    step = spec["steps"][0]
    env = {e["name"]: resolve(e["value"]) for e in step.get("env", []) if "value" in e}
    script = resolve(step["script"])
    assert "$(params." not in script and "$(workspaces." not in script
    return script, env


@pytest.fixture
def run(tasks, tmp_path):
    """Runs the step of a Task. Returns the exit code and the log."""

    def run_task(name, server, ca_file=None, system_roots=None):
        mounts = secret_mounts(
            tmp_path, creds={"token": TOKEN},
            custom_ca={"ca.crt": ca_file.read_text()} if ca_file else None,
        )
        params, _ = TASKS[name]
        script, env = step_script(tasks, name, params(server.host), mounts["creds"])
        volume_mounts = tasks[name]["spec"]["steps"][0]["volumeMounts"]
        ca_mount = next(m["mountPath"] for m in volume_mounts if m["name"] == "custom-ca")
        (tmp_path / "script.py").write_text(script.replace(ca_mount, str(mounts["custom_ca"])))
        if system_roots:
            env["SSL_CERT_FILE"] = str(system_roots)
        result = subprocess.run(
            [sys.executable, str(tmp_path / "script.py")],
            env={"PATH": os.environ["PATH"], **env},
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=30,
        )
        assert TOKEN not in result.stdout
        return result.returncode, result.stdout

    return run_task


@pytest.mark.parametrize("name", TASKS)
def test_the_private_ca_is_trusted(run, provider, certificate, name):
    code, log = run(name, provider, ca_file=certificate / "ca.crt")

    assert code == 0, log
    assert provider.requests == [TASKS[name][1]]


@pytest.mark.parametrize("name", TASKS)
def test_without_the_ca_file_the_certificate_is_refused(run, provider, name):
    code, log = run(name, provider)

    assert code != 0, log
    assert "CERTIFICATE_VERIFY_FAILED" in log
    assert not provider.requests


@pytest.mark.parametrize("name", TASKS)
@pytest.mark.parametrize("ca", ["absent", "empty", "other"])
def test_the_system_roots_stay_trusted(
    run, public_provider, public_certificate, other_ca, tmp_path, name, ca
):
    empty = tmp_path / "empty.crt"
    empty.touch()

    code, log = run(name, public_provider,
                    ca_file={"absent": None, "empty": empty, "other": other_ca}[ca],
                    system_roots=public_certificate / "ca.crt")

    assert code == 0, log
    assert public_provider.requests == [TASKS[name][1]]


@pytest.mark.parametrize("name", TASKS)
def test_a_ca_file_without_a_certificate_is_an_error(run, provider, tmp_path, name):
    invalid = tmp_path / "invalid.crt"
    invalid.write_text("not a certificate\n")

    code, log = run(name, provider, ca_file=invalid)

    assert code != 0
    assert "No usable CA certificate in" in log
    assert "Traceback" not in log
    assert not provider.requests


@pytest.mark.parametrize("name", ["gitlab-set-status", "gitlab-set-label"])
def test_the_gitlab_script_parses_as_python_3_6(tasks, name):
    ast.parse(tasks[name]["spec"]["steps"][0]["script"], feature_version=(3, 6))
