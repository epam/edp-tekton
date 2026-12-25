import json
import os
import pathlib
import subprocess
import sys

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
        def __init__(self, host):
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
