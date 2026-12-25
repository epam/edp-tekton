import http.server
import json
import os
import pathlib
import ssl
import subprocess
import sys
import threading

RUNNER = """
import http.client, io, json, os, runpy, sys, urllib.parse, urllib.request

responses = json.loads(os.environ["FAKE_RESPONSES"])

class Response:
    def __init__(self, method):
        self.status, self.body = responses[method]

    def read(self):
        return self.body.encode()

def connection(scheme):
    class Connection:
        def __init__(self, host, context=None):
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

def urlopen(request, context=None):
    url = urllib.parse.urlsplit(request.full_url)
    conn = connection(url.scheme)(url.netloc)
    conn.request(request.get_method(), request.selector, request.data, dict(request.header_items()))
    return io.BytesIO(conn.getresponse().read())

http.client.HTTPSConnection = connection("https")
http.client.HTTPConnection = connection("http")
urllib.request.urlopen = urlopen
runpy.run_path(sys.argv[1], run_name="__main__")
"""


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
