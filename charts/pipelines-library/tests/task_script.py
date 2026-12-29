import http.server
import json
import os
import pathlib
import ssl
import subprocess
import sys
import threading
import urllib.parse

RUNNER = """
import http.client, json, os, runpy, sys

responses = json.loads(os.environ["FAKE_RESPONSES"])

class Response:
    def __init__(self, method):
        self.status, self.body = responses[method]

    def read(self):
        return self.body.encode()

def connection(scheme):
    class Connection:
        def __init__(self, host, timeout=None, context=None):
            self.host = host

        def request(self, method, url, body=None, headers=None):
            self.method = method
            with open(os.environ["REQUEST_LOG"], "a") as log:
                log.write(json.dumps({
                    "scheme": scheme, "host": self.host, "method": method,
                    "url": url, "headers": headers,
                }) + "\\n")

        def getresponse(self):
            return Response(self.method)

        def close(self):
            pass

    return Connection

http.client.HTTPSConnection = connection("https")
http.client.HTTPConnection = connection("http")
runpy.run_path(sys.argv[1], run_name="__main__")
"""


SHA = "a" * 40

# Task name: the param with the host, its value for a host, and the other params.
STATUS_TASKS = {
    "github-set-status": ("GIT_SOURCE_URL", "https://{}/org/repo.git", {
        "REPO_FULL_NAME": "org/repo", "SHA": SHA, "STATE": "success",
    }),
    "gitlab-set-status": ("GITLAB_HOST_URL", "https://{}/org/repo.git", {
        "REPO_FULL_NAME": "org/repo", "SHA": SHA, "STATE": "success",
    }),
    "gitlab-set-label": ("GITLAB_HOST_URL", "https://{}/org/repo.git", {
        "REPO_FULL_NAME": "org/repo", "MR_IID": "7", "ADD_LABELS": "passed",
    }),
    "bitbucket-set-status": ("BITBUCKET_HOST_URL", "{}", {
        "API_PATH_PREFIX": "/2.0/repositories/", "REPO_FULL_NAME": "org/repo", "SHA": SHA,
        "STATE": "SUCCESSFUL", "KEY": "build",
    }),
}

REPORT_TASKS = {
    **STATUS_TASKS,
    "gerrit-set-review": ("GIT_SOURCE_URL", "https://{}/repo", {
        "CHANGE_NUMBER": "7", "PATCHSET_NUMBER": "2", "MESSAGE": "Build Started",
    }),
}


def secret_mounts(tmp_path, **secrets):
    """None: the directory is absent."""
    mounts = {}
    for name, files in secrets.items():
        mounts[name] = tmp_path / name
        if files is not None:
            mounts[name].mkdir()
            for key, value in files.items():
                (mounts[name] / key).write_bytes(value if isinstance(value, bytes) else value.encode())
    return mounts


def step_script(task, params, workspace):
    spec = task["spec"]
    values = {f"params.{p['name']}": p.get("default", "") for p in spec["params"]}
    values.update({f"params.{key}": value for key, value in params.items()})
    values.update({"workspaces.git-creds.bound": str(workspace is not None).lower(),
                   "workspaces.git-creds.path": str(workspace or "")})

    def resolve(text):
        for key, value in values.items():
            text = text.replace(f"$({key})", value)
        return text

    step = spec["steps"][0]
    env = {e["name"]: resolve(e["value"]) for e in step.get("env", []) if "value" in e}
    script = resolve(step["script"])
    assert "$(params." not in script and "$(workspaces." not in script
    return script, env


def run_script(tmp_path, script, env=None, status=201, get=None):
    """status: of each response. get: status and body of a GET response, when they differ."""
    assert "$(params." not in script and "$(workspaces." not in script
    (tmp_path / "script.py").write_text(script)
    (tmp_path / "runner.py").write_text(RUNNER)
    log = tmp_path / "requests"
    fake = (status, '{"message": "fake"}')
    responses = {"GET": get or fake, "POST": fake, "PUT": fake}

    result = subprocess.run(
        [sys.executable, str(tmp_path / "runner.py"), str(tmp_path / "script.py")],
        cwd=tmp_path,
        env={"PATH": os.environ["PATH"], "REQUEST_LOG": str(log),
             "FAKE_RESPONSES": json.dumps(responses), **(env or {})},
        stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=30,
    )
    requests = [json.loads(line) for line in log.read_text().splitlines()] if log.exists() else []
    return result.returncode, result.stdout, requests


def run_step(tmp_path, script, env, cwd=None):
    (tmp_path / "script.py").write_text(script)
    result = subprocess.run(
        [sys.executable, str(tmp_path / "script.py")], cwd=cwd,
        env={"PATH": os.environ["PATH"], **env},
        stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=30,
    )
    return result.returncode, result.stdout


def make_certificates(directory, ca_name, strict=False):
    """ca.crt, and server.crt with server.key for localhost, signed by this CA.

    strict: the CA passes the strict X.509 check of Python 3.13, as a public root does.
    """
    def openssl(*args):
        subprocess.run(["openssl", *args], cwd=directory, check=True, capture_output=True)

    ca_extensions = ["-addext", "keyUsage=critical,keyCertSign,cRLSign"] if strict else []
    server_extensions = ["subjectAltName=DNS:localhost"]
    if strict:
        server_extensions.append("authorityKeyIdentifier=keyid")
    (directory / "server.ext").write_text("\n".join(server_extensions) + "\n")
    openssl("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "2",
            "-subj", f"/CN={ca_name}", *ca_extensions, "-keyout", "ca.key", "-out", "ca.crt")
    openssl("req", "-new", "-newkey", "rsa:2048", "-nodes",
            "-subj", "/CN=localhost", "-keyout", "server.key", "-out", "server.csr")
    openssl("x509", "-req", "-in", "server.csr", "-CA", "ca.crt", "-CAkey", "ca.key",
            "-set_serial", "1", "-days", "2", "-extfile", "server.ext", "-out", "server.crt")
    return directory


class LocalServer(http.server.ThreadingHTTPServer):
    """A server on a free port of 127.0.0.1. With certfile: HTTPS."""

    def __init__(self, handler, certfile=None, keyfile=None):
        super().__init__(("127.0.0.1", 0), handler)
        if certfile:
            context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
            context.load_cert_chain(certfile, keyfile)
            self.socket = context.wrap_socket(
                self.socket, server_side=True, do_handshake_on_connect=False
            )
        # shutdown() waits for the poll interval: 0.5 s by default.
        threading.Thread(target=self.serve_forever, args=(0.01,), daemon=True).start()

    def handle_error(self, request, client_address):
        pass

    def close(self):
        self.shutdown()
        self.server_close()


class GitProvider:
    """reply: gives the status and the body text for the request headers."""

    def __init__(self, certificate, answer=True, reply=lambda headers: (201, ")]}'\n{}")):
        self.requests = []
        self._closed = threading.Event()
        outer = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_POST(self):
                body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
                path, _, query = self.path.partition("?")
                outer.requests.append({
                    "method": self.command,
                    "path": path,
                    "query": dict(urllib.parse.parse_qsl(query, keep_blank_values=True)),
                    "body": json.loads(body or "{}"),
                })
                if not answer:
                    outer._closed.wait(30)
                    return
                status, text = reply(self.headers)
                self.send_response(status)
                self.end_headers()
                self.wfile.write(text.encode())

            do_GET = do_PUT = do_POST

            def log_message(self, *args):
                pass

        self._server = LocalServer(Handler, certificate / "server.crt", certificate / "server.key")
        self.host = f"localhost:{self._server.server_port}"

    def close(self):
        self._closed.set()
        self._server.close()


def process_table():
    """Arguments and environment of all processes. None: the system does not permit it."""
    proc = pathlib.Path("/proc")
    if (proc / "self" / "environ").exists():
        table = []
        for file in [*proc.glob("[0-9]*/cmdline"), *proc.glob("[0-9]*/environ")]:
            try:
                table.append(file.read_bytes().decode(errors="replace"))
            except OSError:
                continue
        return "\n".join(table)
    try:
        result = subprocess.run(
            ["ps", "axeww", "-o", "command"], capture_output=True, text=True
        )
    except PermissionError:
        return None
    return result.stdout if result.returncode == 0 else None
