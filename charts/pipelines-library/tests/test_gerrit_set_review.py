import base64
import http.server
import json
import os
import shutil
import ssl
import subprocess
import sys
import threading

import pytest

from .helpers import helm_template
from .task_script import process_table, secret_mounts

CONFIG = """
global:
  gitProviders:
    - gerrit
"""

USERNAME = "ci-user"
TOKEN = "fake/gerrit+token="
BASIC = base64.b64encode(f"{USERNAME}:{TOKEN}".encode()).decode()
SECRET = {"username": USERNAME, "token": TOKEN, "secretString": "webhook-secret"}
MESSAGE = "Build Started https://portal.example.com/run/1"

pytestmark = pytest.mark.skipif(
    shutil.which("openssl") is None, reason="The local HTTPS server needs openssl"
)


@pytest.fixture(scope="module")
def spec():
    return helm_template(CONFIG)["task"]["gerrit-set-review"]["spec"]


@pytest.fixture(scope="module")
def certificate(tmp_path_factory):
    directory = tmp_path_factory.mktemp("certificate")

    def openssl(*args):
        subprocess.run(["openssl", *args], cwd=directory, check=True, capture_output=True)

    (directory / "server.ext").write_text("subjectAltName=DNS:localhost\n")
    openssl("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "2",
            "-subj", "/CN=private-ca", "-keyout", "ca.key", "-out", "ca.crt")
    openssl("req", "-new", "-newkey", "rsa:2048", "-nodes",
            "-subj", "/CN=localhost", "-keyout", "server.key", "-out", "server.csr")
    openssl("x509", "-req", "-in", "server.csr", "-CA", "ca.crt", "-CAkey", "ca.key",
            "-set_serial", "1", "-days", "2", "-extfile", "server.ext", "-out", "server.crt")
    return directory


class Gerrit:
    def __init__(self, certificate):
        self.status, self.body = 200, ')]}\'\n{"labels": {}}'
        self.requests = []
        self.record_processes = False
        self.process_tables = []
        outer = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_POST(self):
                body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
                outer.requests.append({
                    "path": self.path,
                    "authorization": self.headers.get("Authorization"),
                    "content_type": self.headers.get("Content-Type"),
                    "body": json.loads(body),
                })
                if outer.record_processes:
                    outer.process_tables.append(process_table())
                self.send_response(outer.status)
                self.end_headers()
                self.wfile.write(outer.body.encode())

            def log_message(self, *args):
                pass

        self._server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self._server.handle_error = lambda *args: None
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(certificate / "server.crt", certificate / "server.key")
        self._server.socket = context.wrap_socket(
            self._server.socket, server_side=True, do_handshake_on_connect=False
        )
        self.host = f"localhost:{self._server.server_address[1]}"
        threading.Thread(target=self._server.serve_forever, args=(0.01,), daemon=True).start()

    def close(self):
        self._server.shutdown()
        self._server.server_close()


@pytest.fixture
def gerrit(certificate):
    server = Gerrit(certificate)
    yield server
    server.close()


@pytest.fixture
def review(spec, gerrit, certificate, tmp_path):
    """Runs the step of the Task. Returns the exit code and the log."""

    def run(secret=SECRET, custom_ca=True, **params):
        mounts = secret_mounts(
            tmp_path, creds=secret,
            custom_ca={"ca.crt": (certificate / "ca.crt").read_text()} if custom_ca else {},
        )
        values = {f"params.{p['name']}": p.get("default", "") for p in spec["params"]}
        values.update({
            "params.GIT_SOURCE_URL": f"https://{gerrit.host}/demo",
            "params.CHANGE_NUMBER": "7",
            "params.PATCHSET_NUMBER": "2",
            "params.MESSAGE": MESSAGE,
            "workspaces.git-creds.path": str(mounts["creds"]),
        })
        values.update({f"params.{name}": value for name, value in params.items()})

        def resolve(text):
            for name, value in values.items():
                text = text.replace(f"$({name})", value)
            assert "$(" not in text
            return text

        step = spec["steps"][0]
        ca_mount = next(m["mountPath"] for m in step["volumeMounts"] if m["name"] == "custom-ca")
        script = tmp_path / "script.py"
        script.write_text(step["script"].replace(ca_mount, str(mounts["custom_ca"])))
        result = subprocess.run(
            [sys.executable, str(script)],
            env={"PATH": os.environ["PATH"], **{e["name"]: resolve(e["value"]) for e in step["env"]}},
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=30,
        )
        assert "Traceback" not in result.stdout
        for secret_value in (TOKEN, BASIC):
            assert secret_value not in result.stdout
        return result.returncode, result.stdout

    return run


def test_vote_and_message_are_sent_to_the_patch_set(gerrit, review):
    code, log = review(VERIFIED="+1")

    assert code == 0, log
    assert gerrit.requests == [{
        "path": "/a/changes/demo~7/revisions/2/review",
        "authorization": f"Basic {BASIC}",
        "content_type": "application/json",
        "body": {"message": MESSAGE, "labels": {"Verified": 1}},
    }]


@pytest.mark.parametrize(
    "vote, labels",
    [("", {}), ("0", {"labels": {"Verified": 0}}),
     ("-1", {"labels": {"Verified": -1}})],
)
def test_vote_is_optional(gerrit, review, vote, labels):
    code, log = review(VERIFIED=vote)

    assert code == 0, log
    assert [r["body"] for r in gerrit.requests] == [{"message": MESSAGE, **labels}]


@pytest.mark.parametrize(
    "path, project",
    [
        ("group/team/demo.git", "group%2Fteam%2Fdemo"),
        ("group/demo", "group%2Fdemo"),
        ("group/demo.git/", "group%2Fdemo"),
        ("my.github.app.git", "my.github.app"),
        ("my%20group/demo", "my%20group%2Fdemo"),
    ],
)
def test_project_is_taken_from_the_clone_url(gerrit, review, path, project):
    code, log = review(GIT_SOURCE_URL=f"https://{gerrit.host}/{path}")

    assert code == 0, log
    assert [r["path"] for r in gerrit.requests] == [f"/a/changes/{project}~7/revisions/2/review"]


def test_values_of_the_secret_can_end_with_a_new_line(gerrit, review):
    code, log = review(secret={"username": f"{USERNAME}\n", "token": f"{TOKEN}\n"})

    assert code == 0, log
    assert gerrit.requests[0]["authorization"] == f"Basic {BASIC}"


def test_message_is_sent_unchanged(gerrit, review):
    message = "Build 'Started' \"\u2713\" $HOME \\n\nhttps://portal.example.com/run/1"

    code, log = review(MESSAGE=message)

    assert code == 0, log
    assert gerrit.requests[0]["body"]["message"] == message


ERROR_MODES = pytest.mark.parametrize("ignore_errors, exit_code", [("false", 1), ("true", 0)])


@ERROR_MODES
@pytest.mark.parametrize(
    "status, body",
    [
        (401, "Unauthorized"),
        (404, "Not found: demo~7"),
        (302, ""),
        (500, "Internal server error"),
        (200, "<html>Sign in</html>"),
    ],
)
def test_unexpected_answer_is_logged_with_the_status(gerrit, review, status, body, ignore_errors, exit_code):
    gerrit.status, gerrit.body = status, body

    code, log = review(VERIFIED="+1", IGNORE_ERRORS=ignore_errors)

    assert code == exit_code, log
    assert f"HTTP {status}" in log
    assert body in log
    assert len(gerrit.requests) == 1


@pytest.mark.parametrize("header", [f"Basic {BASIC}", f"basic  {BASIC}", BASIC])
def test_credentials_in_the_answer_are_not_logged(gerrit, review, header):
    gerrit.status, gerrit.body = 400, f"Bad request: Authorization: {header}"

    code, log = review()

    assert code == 1
    assert "Bad request" in log


@ERROR_MODES
def test_untrusted_certificate_is_an_error(gerrit, review, ignore_errors, exit_code):
    code, log = review(custom_ca=False, IGNORE_ERRORS=ignore_errors)

    assert code == exit_code, log
    assert "CERTIFICATE_VERIFY_FAILED" in log
    assert not gerrit.requests


@ERROR_MODES
@pytest.mark.parametrize(
    "secret, error",
    [
        ({"id_rsa": "PRIVATE KEY"}, "No usable username"),
        ({"username": "\n", "token": TOKEN}, "No usable username"),
        ({"username": USERNAME}, "No usable token"),
        ({"username": USERNAME, "token": f"{TOKEN}\n{TOKEN}"}, "No usable token"),
        ({"username": b"\xff", "token": TOKEN}, "can't decode"),
        ({"username": USERNAME, "token": b"\xff"}, "can't decode"),
    ],
)
def test_unusable_secret_fails_before_the_request(
    gerrit, review, secret, error, ignore_errors, exit_code
):
    code, log = review(secret=secret, IGNORE_ERRORS=ignore_errors)

    assert code == exit_code, log
    assert error in log
    assert not gerrit.requests


@pytest.mark.parametrize(
    "param, value",
    [
        ("GIT_SOURCE_URL", ""),
        ("GIT_SOURCE_URL", "https:///demo.git"),
        ("GIT_SOURCE_URL", "https://localhost/"),
        ("GIT_SOURCE_URL", "ssh://ci-user@localhost:30022/demo"),
        ("GIT_SOURCE_URL", "http://localhost/demo.git"),
        ("GIT_SOURCE_URL", "https://[localhost/demo.git"),
        ("CHANGE_NUMBER", ""),
        ("CHANGE_NUMBER", "7/../8"),
        ("PATCHSET_NUMBER", ""),
        ("PATCHSET_NUMBER", "current"),
        ("VERIFIED", "+2"),
        ("VERIFIED", "yes"),
    ],
)
def test_unusable_param_fails_before_the_request(gerrit, review, param, value):
    code, log = review(**{param: value})

    assert code == 1, log
    assert param in log
    assert not gerrit.requests


def test_host_that_does_not_answer_is_an_error(review):
    code, log = review(GIT_SOURCE_URL="https://localhost:1/demo.git")

    assert code == 1
    assert "localhost:1" in log


def test_no_process_has_the_credentials_in_arguments_or_environment(gerrit, review):
    gerrit.record_processes = True

    code, log = review(VERIFIED="+1")

    assert code == 0, log
    [table] = gerrit.process_tables
    if table is None:
        pytest.skip("The process table is not readable")
    assert [text for text in (MESSAGE, TOKEN, BASIC) if text in table] == [MESSAGE]
