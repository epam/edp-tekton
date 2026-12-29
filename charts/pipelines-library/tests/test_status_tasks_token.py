import shutil
import urllib.parse

import pytest

from .helpers import helm_template
from .task_script import (
    REPORT_TASKS as TASKS, GitProvider, make_certificates, run_step, secret_mounts, step_script,
)

CONFIG = "global: {gitProviders: [bitbucket, gerrit, github, gitlab]}"

# "=", "/" and "+" have JSON and percent escapes.
TOKEN = "fake/status+token=1A2B"
USERNAME = "ci-user"

needs_openssl = pytest.mark.skipif(
    shutil.which("openssl") is None, reason="The local HTTPS server needs openssl"
)


@pytest.fixture(scope="module")
def rendered():
    return helm_template(CONFIG)


@pytest.fixture(scope="module")
def certificate(tmp_path_factory):
    return make_certificates(tmp_path_factory.mktemp("certificate"), "private-ca")


def _escaped(text, form):
    return "".join(char if char.isalnum() else form(char) for char in text)


ESCAPES = {
    "plain": str,
    "JSON unicode": lambda text: _escaped(text, lambda char: f"\\u{ord(char):04X}"),
    "JSON solidus": lambda text: text.replace("/", "\\/"),
    "percent": lambda text: urllib.parse.quote(text, safe=""),
}


@needs_openssl
@pytest.mark.parametrize("status, message", [
    (401, "Unauthorized"), (302, "Moved"), (400, "Cannot transition status"),
])
@pytest.mark.parametrize("escape", ESCAPES)
@pytest.mark.parametrize("name", TASKS)
def test_the_token_of_an_error_body_is_masked(rendered, certificate, tmp_path, name, escape, status, message):
    credentials = []

    def reply(headers):
        credentials.append(headers["Authorization"].split()[1])
        returned = " ".join(ESCAPES[escape](value) for value in (credentials[0], TOKEN))
        return status, f'{{"message": "{message}", "returned": "{returned}"}}'

    server = GitProvider(certificate, reply=reply)
    try:
        mounts = secret_mounts(tmp_path, creds={"username": USERNAME, "token": TOKEN},
                               custom_ca={"ca.crt": (certificate / "ca.crt").read_text()})
        host_param, url, params = TASKS[name]
        script, env = step_script(
            rendered["task"][name], {**params, host_param: url.format(server.host)}, mounts["creds"])
        code, log = run_step(tmp_path, script.replace("/etc/custom-certs", str(mounts["custom_ca"])), env)
    finally:
        server.close()

    # gitlab-set-status takes this answer as already reported.
    assert code == (0 if (name, status) == ("gitlab-set-status", 400) else 1), log
    assert "Traceback" not in log
    assert str(status) in log or code == 0
    assert message in log
    assert "***" in log
    for secret in (TOKEN, credentials[0]):
        for form in ESCAPES.values():
            assert form(secret).lower() not in log.lower()


@needs_openssl
def test_the_token_is_masked_when_the_revision_is_not_resolved(rendered, certificate, tmp_path):
    server = GitProvider(certificate, reply=lambda headers: (404, f"Not Found: {headers['Authorization']}"))
    try:
        mounts = secret_mounts(tmp_path, creds={"token": TOKEN},
                               custom_ca={"ca.crt": (certificate / "ca.crt").read_text()})
        script, env = step_script(rendered["task"]["github-set-status"], {
            "REPO_FULL_NAME": "org/repo", "SHA": "", "REVISION": "main", "STATE": "success",
            "GIT_SOURCE_URL": f"https://{server.host}/org/repo.git",
        }, mounts["creds"])
        code, log = run_step(tmp_path, script.replace("/etc/custom-certs", str(mounts["custom_ca"])), env)
    finally:
        server.close()

    assert code == 1
    assert "Cannot resolve revision 'main' of org/repo: HTTP 404\nNot Found: Bearer ***" in log
    assert TOKEN not in log
