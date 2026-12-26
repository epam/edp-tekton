import ast
import shutil

import pytest

from .helpers import helm_template
from .task_script import (
    SHA, STATUS_TASKS, GitProvider, make_certificates, run_step, secret_mounts, step_script,
)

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

REQUESTS = {
    "github-set-status": ("POST", f"/api/v3/repos/org/repo/statuses/{SHA}"),
    "gitlab-set-status": ("POST", f"/api/v4/projects/org%2Frepo/statuses/{SHA}"),
    "gitlab-set-label": ("PUT", "/api/v4/projects/org%2Frepo/merge_requests/7"),
    "bitbucket-set-status": ("POST", f"/2.0/repositories/org/repo/commit/{SHA}/statuses/build"),
}


@pytest.fixture(scope="module")
def tasks():
    return helm_template(CONFIG, show_only=[f"templates/tasks/{name}.yaml" for name in STATUS_TASKS])["task"]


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


@pytest.fixture
def run(tasks, tmp_path):
    """Runs the step of a Task. Returns the exit code and the log."""

    def run_task(name, server, ca_file=None, system_roots=None):
        mounts = secret_mounts(
            tmp_path, creds={"token": TOKEN},
            custom_ca={"ca.crt": ca_file.read_text()} if ca_file else None,
        )
        host_param, url, params = STATUS_TASKS[name]
        script, env = step_script(
            tasks[name], {**params, host_param: url.format(server.host)}, mounts["creds"])
        volume_mounts = tasks[name]["spec"]["steps"][0]["volumeMounts"]
        ca_mount = next(m["mountPath"] for m in volume_mounts if m["name"] == "custom-ca")
        if system_roots:
            env["SSL_CERT_FILE"] = str(system_roots)
        code, log = run_step(tmp_path, script.replace(ca_mount, str(mounts["custom_ca"])), env)
        assert TOKEN not in log
        return code, log

    return run_task


@pytest.mark.parametrize("name", STATUS_TASKS)
def test_the_private_ca_is_trusted(run, provider, certificate, name):
    code, log = run(name, provider, ca_file=certificate / "ca.crt")

    assert code == 0, log
    assert [(r["method"], r["path"]) for r in provider.requests] == [REQUESTS[name]]


@pytest.mark.parametrize("name", STATUS_TASKS)
def test_without_the_ca_file_the_certificate_is_refused(run, provider, name):
    code, log = run(name, provider)

    assert code != 0, log
    assert "CERTIFICATE_VERIFY_FAILED" in log
    assert not provider.requests


@pytest.mark.parametrize("name", STATUS_TASKS)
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
    assert [(r["method"], r["path"]) for r in public_provider.requests] == [REQUESTS[name]]


@pytest.mark.parametrize("name", STATUS_TASKS)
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
