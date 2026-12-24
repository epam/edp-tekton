"""GIT_INIT_BINARY=<path> replaces the git-init stand-in with a real git-init binary."""
import base64
import http.server
import os
import pathlib
import re
import shutil
import subprocess
import threading
import uuid

import pytest

from .helpers import helm_template
from .task_script import LocalServer, process_table

CONFIG = """
global:
  gitProviders:
    - github
"""

USERNAME = "x-access-token"

# Git calls of git-init v0.29.0.
GIT_INIT = """#!/usr/bin/env sh
set -eu
for arg in "$@"; do
  case "$arg" in
    -url=*) url="${arg#-url=}" ;;
    -revision=*) revision="${arg#-revision=}" ;;
    -path=*) path="${arg#-path=}" ;;
    -sslVerify=*) ssl_verify="${arg#-sslVerify=}" ;;
    -submodules=*) submodules="${arg#-submodules=}" ;;
    -depth=0) depth= ;;
    -depth=*) depth="--depth=${arg#-depth=}" ;;
  esac
done
git init "$path"
cd "$path"
git remote add origin "$url"
git config core.sshCommand "ssh -o StrictHostKeyChecking=accept-new"
git config http.sslVerify "$ssl_verify"
git fetch --recurse-submodules=yes $depth origin --update-head-ok --force "$revision"
git checkout -f FETCH_HEAD
[ "$submodules" != true ] || git submodule update --recursive --init $depth
"""

FAKE_SSH = """#!/usr/bin/env sh
echo "$@" >> "$FAKE_SSH_LOG"
for command in "$@"; do :; done
exec sh -c "$command"
"""

RECORDER = """#!/usr/bin/env sh
{{ printf 'command: {name} %s\\n' "$*"; env; }} >> "$COMMAND_LOG"
exec {path} "$@"
"""

pytestmark = pytest.mark.skipif(
    shutil.which("git") is None or shutil.which("openssl") is None,
    reason="Git task scripts need git and openssl",
)


def _git(*args, cwd=None):
    env = {
        "PATH": os.environ["PATH"],
        "HOME": "/nonexistent",
        "GIT_CONFIG_NOSYSTEM": "1",
        **{
            f"GIT_{role}_{field}": value
            for role in ("AUTHOR", "COMMITTER")
            for field, value in (("NAME", "test"), ("EMAIL", "test@example.com"))
        },
    }
    result = subprocess.run(
        ["git", *args], cwd=cwd, env=env, check=True, capture_output=True, text=True
    )
    return result.stdout.strip()


class Secret:
    """A mounted Kubernetes Secret: keys are links into ..data, an update swaps ..data."""

    def __init__(self, path, **keys):
        self.path = path
        path.mkdir()
        self.update(**keys)

    def update(self, **keys):
        data = self.path / f"..{uuid.uuid4().hex}"
        data.mkdir()
        for key, value in keys.items():
            (data / key).write_text(value)
        link = self.path / "..data_tmp"
        link.symlink_to(data.name)
        link.rename(self.path / "..data")
        for key in keys:
            if not (self.path / key).is_symlink():
                (self.path / key).symlink_to(f"..data/{key}")


class GitServer:
    """Git over HTTP(S). Accepts only the current content of the secret."""

    def __init__(self, root, secret, certificate=None):
        self.requests = []
        self.credentials = []
        self.process_tables = []
        self.record_processes = False
        self._secret = secret

        outer = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                outer._serve(self, root)

            do_POST = do_GET

            def log_message(self, *args):
                pass

        self._server = LocalServer(Handler, certificate)
        self.port = self._server.server_port

    def close(self):
        self._server.close()

    def _authorized(self, header):
        if not header:
            return False
        credentials = base64.b64decode(header.split()[1]).decode()
        self.credentials.append(credentials)
        username = (self._secret.path / "username").read_text().strip()
        token = (self._secret.path / "token").read_text().strip()
        return credentials == f"{username}:{token}"

    def _serve(self, request, root):
        self.requests.append(request.path)
        body = request.rfile.read(int(request.headers.get("Content-Length") or 0))
        if not request.path.startswith("/public") and not self._authorized(
            request.headers.get("Authorization")
        ):
            request.send_response(401)
            request.send_header("WWW-Authenticate", 'Basic realm="git"')
            request.send_header("Content-Length", "0")
            request.end_headers()
            return
        if self.record_processes:
            self.process_tables.append(process_table())
        path, _, query = request.path.partition("?")
        output = subprocess.run(
            ["git", "http-backend"],
            input=body,
            capture_output=True,
            env={
                "PATH": os.environ["PATH"],
                "GIT_CONFIG_NOSYSTEM": "1",
                "GIT_PROJECT_ROOT": str(root),
                "GIT_HTTP_EXPORT_ALL": "1",
                "REQUEST_METHOD": request.command,
                "PATH_INFO": path,
                "QUERY_STRING": query,
                "CONTENT_TYPE": request.headers.get("Content-Type", ""),
                "CONTENT_LENGTH": str(len(body)),
                "HTTP_CONTENT_ENCODING": request.headers.get("Content-Encoding", ""),
                "GIT_PROTOCOL": request.headers.get("Git-Protocol", ""),
                "REMOTE_USER": "test",
                "REMOTE_ADDR": "127.0.0.1",
            },
        ).stdout
        head, _, content = output.partition(b"\r\n\r\n")
        headers = dict(
            line.split(": ", 1) for line in head.decode().splitlines() if line
        )
        request.send_response(int(headers.pop("Status", "200").split()[0]))
        for name, value in headers.items():
            request.send_header(name, value)
        request.send_header("Content-Length", str(len(content)))
        request.end_headers()
        request.wfile.write(content)


@pytest.fixture(scope="module")
def tasks():
    return helm_template(CONFIG)["task"]


@pytest.fixture(scope="module")
def certificate(tmp_path_factory):
    directory = tmp_path_factory.mktemp("certificate")
    subprocess.run(
        ["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "2",
         "-subj", "/CN=localhost",
         "-addext", "subjectAltName=DNS:localhost,IP:127.0.0.1",
         "-keyout", str(directory / "key.pem"), "-out", str(directory / "ca.crt")],
        check=True, capture_output=True,
    )
    chain = directory / "server.pem"
    chain.write_text(
        (directory / "key.pem").read_text() + (directory / "ca.crt").read_text()
    )
    return directory


class Sandbox:
    def __init__(self, tasks, tmp_path, certificate):
        self._tasks = tasks
        self.root = tmp_path
        self.home = tmp_path / "home"
        self.home.mkdir()
        self.output = tmp_path / "output"
        self.output.mkdir()
        self.source = self.output / "source"
        self.token = f"token-{uuid.uuid4().hex}"
        self.secret = Secret(
            tmp_path / "git-secret",
            username=USERNAME, token=self.token, secretString="webhook-secret",
        )
        self.custom_ca = tmp_path / "custom-ca"
        self.custom_ca.mkdir()
        self.ssh_log = tmp_path / "ssh.log"
        self.repositories = tmp_path / "repositories"
        self.repositories.mkdir()
        self._certificate = certificate
        self._servers = []

        self._bin = tmp_path / "bin"
        self._bin.mkdir()
        self._git_init = os.environ.get("GIT_INIT_BINARY") or self._script("git-init", GIT_INIT)
        self._script("ssh", FAKE_SSH)
        self.command_log = tmp_path / "commands.log"
        for name in ("git", "cat", "tr", "cp", "chmod"):
            self._script(name, RECORDER.format(name=name, path=shutil.which(name)))

    def _script(self, name, content):
        path = self._bin / name
        path.write_text(content)
        path.chmod(0o755)
        return str(path)

    def close(self):
        for server in self._servers:
            server.close()

    def trust_certificate(self):
        shutil.copy(self._certificate / "ca.crt", self.custom_ca / "ca.crt")

    def ca_workspace(self):
        directory = self.root / "ssl-ca"
        directory.mkdir()
        shutil.copy(self._certificate / "ca.crt", directory / "ca-bundle.crt")
        return directory

    def server(self, tls=True):
        server = GitServer(
            self.repositories, self.secret,
            self._certificate / "server.pem" if tls else None,
        )
        self._servers.append(server)
        return server

    def repository(self, name="private.git", submodule=None):
        work = self.root / f"work-{uuid.uuid4().hex}"
        _git("init", "-b", "main", str(work))
        (work / "README.md").write_text("demo\n")
        _git("add", ".", cwd=work)
        if submodule:
            (work / ".gitmodules").write_text(
                f'[submodule "sub"]\n\tpath = sub\n\turl = {submodule}\n'
            )
            commit = _git("rev-parse", "main", cwd=self.repositories / "sub.git")
            _git("add", ".gitmodules", cwd=work)
            _git("update-index", "--add", "--cacheinfo", f"160000,{commit},sub", cwd=work)
        _git("commit", "-m", "demo", cwd=work)
        bare = self.repositories / name
        _git("clone", "--bare", str(work), str(bare))
        _git("config", "http.receivepack", "true", cwd=bare)
        return bare

    def checkout(self, origin=None):
        _git("init", "-b", "main", str(self.source))
        (self.source / "README.md").write_text("demo\n")
        _git("add", ".", cwd=self.source)
        _git("commit", "-m", "demo", cwd=self.source)
        if origin:
            _git("remote", "add", "origin", origin, cwd=self.source)

    def run(self, task, params, workspaces, **extra_env):
        spec = self._tasks[task]["spec"]
        step = spec["steps"][0]
        values = {
            f"params.{param['name']}": param.get("default", "") for param in spec["params"]
        }
        values.update({f"params.{name}": value for name, value in params.items()})
        values["params.userHome"] = values["params.USER_HOME"] = str(self.home)
        for workspace in spec["workspaces"]:
            name = workspace["name"]
            values[f"workspaces.{name}.bound"] = str(name in workspaces).lower()
            values[f"workspaces.{name}.path"] = str(workspaces.get(name, ""))
        for result in spec["results"]:
            values[f"results.{result['name']}.path"] = str(
                self.root / f"result-{result['name']}"
            )

        def resolve(text):
            text = re.sub(
                r"\$\(((?:params|workspaces|results)\.[\w.-]+)\)",
                lambda match: values.get(match[1], match[0]), text,
            )
            for mount in step.get("volumeMounts", []):
                text = text.replace(mount["mountPath"], str(self.custom_ca))
            return text.replace(
                "/ko-app/git-init",
                f"{self._git_init} -terminationMessagePath={self.root}/termination",
            )

        env = {
            "PATH": f"{self._bin}:{os.environ['PATH']}",
            "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_TERMINAL_PROMPT": "0",
            "FAKE_SSH_LOG": str(self.ssh_log),
            "COMMAND_LOG": str(self.command_log),
            **{item["name"]: resolve(item["value"]) for item in step["env"]},
            **extra_env,
        }
        script = self.root / "script"
        script.write_text(resolve(step["script"]))
        script.chmod(0o755)
        result = subprocess.run(
            [str(script)], cwd=resolve(step.get("workingDir", str(self.root))), env=env,
            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
            text=True, timeout=60,
        )
        return result.returncode, result.stdout

    def clone(self, url, workspaces=None, revision="main", target_branch="", **env):
        return self.run(
            "git-clone",
            {"url": url, "revision": revision, "targetBranch": target_branch,
             "subdirectory": "source"},
            {"output": self.output, "ssh-directory": self.secret.path, **(workspaces or {})},
            **env,
        )

    def cli(self, script, workspaces=None, **env):
        return self.run(
            "git-cli",
            {"GIT_SCRIPT": script, "GIT_USER_NAME": "ci", "GIT_USER_EMAIL": "ci@example.com"},
            {"source": self.source, "ssh-directory": self.secret.path, **(workspaces or {})},
            **env,
        )

    def result(self, name):
        return (self.root / f"result-{name}").read_text()


@pytest.fixture
def sandbox(tasks, tmp_path, certificate):
    sandbox = Sandbox(tasks, tmp_path, certificate)
    yield sandbox
    sandbox.close()


# Git reports the arguments of each child process and each HTTP header.
GIT_TRACING = {"GIT_TRACE": "1", "GIT_TRACE_CURL": "1"}


def _assert_no_token(text, token):
    assert token not in text
    assert base64.b64encode(f"{USERNAME}:{token}".encode()).decode() not in text


def _files_with(token, *directories):
    return [
        file for directory in directories for file in directory.rglob("*")
        if file.is_file() and token.encode() in file.read_bytes()
    ]


def test_clone_over_https_with_a_private_ca(sandbox):
    repository = sandbox.repository()
    server = sandbox.server()
    sandbox.trust_certificate()
    url = f"https://localhost:{server.port}/private.git"

    code, output = sandbox.clone(url, **GIT_TRACING)

    assert code == 0, output
    assert (sandbox.source / "README.md").read_text() == "demo\n"
    assert sandbox.result("commit") == _git("rev-parse", "main", cwd=repository)
    assert sandbox.result("url") == url
    _assert_no_token(output, sandbox.token)
    commands = sandbox.command_log.read_text()
    assert "command: tr -d \\r\\n" in commands, "the helper commands are recorded"
    _assert_no_token(commands, sandbox.token)
    assert not (sandbox.home / ".ssh").exists()
    assert not _files_with(sandbox.token, sandbox.home, sandbox.output)


def _clone_a_change(sandbox, target_branch):
    """The change has three commits, and main has moved on since it started."""
    repository = sandbox.repository()
    work = sandbox.root / "change"
    _git("clone", str(repository), str(work))

    def commit(file):
        (work / file).touch()
        _git("add", file, cwd=work)
        _git("commit", "-m", file, cwd=work)

    _git("checkout", "-b", "change", cwd=work)
    for file in ("a.txt", "b.txt", "c.txt"):
        commit(file)
    _git("checkout", "main", cwd=work)
    commit("other.txt")
    _git("push", "origin", "main", "change", cwd=work)

    server = sandbox.server()
    sandbox.trust_certificate()
    code, output = sandbox.clone(
        f"https://localhost:{server.port}/private.git", revision="change",
        target_branch=target_branch,
    )
    assert code == 0, output
    assert sandbox.result("commit") == _git("rev-parse", "change", cwd=repository)


def test_clone_with_a_target_branch_finds_the_files_of_the_change(sandbox):
    _clone_a_change(sandbox, target_branch="main")

    # Three dots compare with the merge base, as SonarQube and chart-testing do.
    changed = _git("diff", "--name-only", "origin/main...HEAD", cwd=sandbox.source)
    assert changed.split() == ["a.txt", "b.txt", "c.txt"]


def test_clone_without_a_target_branch_stays_shallow(sandbox):
    _clone_a_change(sandbox, target_branch="")

    assert _git("rev-list", "--count", "HEAD", cwd=sandbox.source) == "2"


def test_push_over_https_reads_the_secret_on_each_git_call(sandbox):
    repository = sandbox.repository()
    server = sandbox.server()
    sandbox.trust_certificate()
    sandbox.checkout(f"https://localhost:{server.port}/private.git")
    new_token = f"token-{uuid.uuid4().hex}"

    rotated = sandbox.root / "rotated"

    def rotate():
        while not (sandbox.root / "first-push").exists():
            if stop.wait(0.05):
                return
        sandbox.secret.update(username="other-user", token=new_token)
        rotated.touch()

    stop = threading.Event()
    thread = threading.Thread(target=rotate)
    thread.start()
    code, output = sandbox.cli(
        "git tag -a v1 -m one\n"
        "git push --tags\n"
        f"touch {sandbox.root}/first-push\n"
        f"while [ ! -e {rotated} ]; do sleep 0.1; done\n"
        "git tag -a v2 -m two\n"
        "git push --tags\n",
        **GIT_TRACING,
    )
    stop.set()
    thread.join()

    assert code == 0, output
    assert _git("tag", cwd=repository).split() == ["v1", "v2"]
    assert set(server.credentials) == {
        f"{USERNAME}:{sandbox.token}", f"other-user:{new_token}",
    }
    _assert_no_token(output, sandbox.token)
    _assert_no_token(output, new_token)
    commands = sandbox.command_log.read_text()
    assert "command: git push --tags" in commands
    _assert_no_token(commands, sandbox.token)
    _assert_no_token(commands, new_token)
    assert not (sandbox.home / ".ssh").exists()
    assert not _files_with(new_token, sandbox.home, sandbox.output)


@pytest.mark.parametrize("task", ["git-clone", "git-cli"])
def test_no_process_has_the_token_in_arguments_or_environment(sandbox, task):
    if process_table() is None:
        pytest.skip("the process table is not readable")
    sandbox.repository()
    server = sandbox.server()
    server.record_processes = True
    sandbox.trust_certificate()
    url = f"https://localhost:{server.port}/private.git"

    if task == "git-clone":
        code, output = sandbox.clone(url)
    else:
        sandbox.checkout(url)
        code, output = sandbox.cli("git fetch origin")

    assert code == 0, output
    assert server.process_tables
    for table in server.process_tables:
        # Without the Git client in the table, the token check proves nothing.
        assert "git-remote-http" in table or "remote-https" in table
        assert f"PARAM_USER_HOME={sandbox.home}" in table
        _assert_no_token(table, sandbox.token)


@pytest.mark.parametrize("host", ["127.0.0.1", "localhost"])
def test_a_submodule_on_another_host_or_port_gets_no_credentials(sandbox, host):
    server, other = sandbox.server(), sandbox.server()
    sandbox.repository("sub.git")
    sandbox.repository(submodule=f"https://{host}:{other.port}/sub.git")

    code, output = sandbox.clone(
        f"https://localhost:{server.port}/private.git",
        # Trusted for every host, so that the submodule host can ask for credentials.
        {"ssl-ca-directory": sandbox.ca_workspace()},
    )

    assert code != 0
    assert (sandbox.source / "README.md").exists(), output
    assert other.requests, output
    assert not other.credentials
    _assert_no_token(output, sandbox.token)


def test_a_submodule_on_the_clone_host_gets_the_credentials(sandbox):
    server = sandbox.server()
    sandbox.trust_certificate()
    sandbox.repository("sub.git")
    sandbox.repository(submodule=f"https://localhost:{server.port}/sub.git")

    code, output = sandbox.clone(f"https://localhost:{server.port}/private.git")

    assert code == 0, output
    assert (sandbox.source / "sub" / "README.md").exists()


def test_the_private_ca_is_not_trusted_for_another_host(sandbox):
    server, other = sandbox.server(), sandbox.server()
    sandbox.trust_certificate()
    sandbox.repository("sub.git")
    sandbox.repository(submodule=f"https://127.0.0.1:{other.port}/sub.git")

    code, output = sandbox.clone(f"https://localhost:{server.port}/private.git")

    assert code != 0
    assert (sandbox.source / "README.md").exists(), output
    assert "certificate" in output.lower()
    assert not other.requests


def test_the_clone_host_keeps_the_system_roots_next_to_the_private_ca(sandbox):
    system = next(
        (path for path in map(pathlib.Path, (
            "/etc/ssl/certs/ca-certificates.crt", "/etc/ssl/cert.pem",
            "/etc/pki/tls/certs/ca-bundle.crt",
        )) if path.exists()), None,
    )
    if system is None:
        pytest.skip("no system roots")
    sandbox.checkout("https://github.com/org/app.git")
    sandbox.trust_certificate()

    code, output = sandbox.cli(
        "git config --get-urlmatch http.sslCAInfo https://github.com/org/app.git > ../clone-host\n"
        "git config --get-urlmatch http.sslCAInfo https://example.com/app.git > ../other-host || true\n"
    )

    assert code == 0, output
    bundle = pathlib.Path((sandbox.output / "clone-host").read_text().strip()).read_text()
    assert system.read_text() in bundle
    assert (sandbox.custom_ca / "ca.crt").read_text() in bundle
    assert (sandbox.output / "other-host").read_text() == ""


@pytest.mark.parametrize(
    "origin, protocol, host, answered",
    [
        ("https://git.example.com/org/app.git", "https", "git.example.com", True),
        ("https://git.example.com/org/app.git", "https", "git.example.com:443", True),
        ("https://Git.Example.com:443/org/app.git", "https", "git.example.com", True),
        ("https://user@git.example.com/org/app.git", "https", "git.example.com", True),
        ("https://git.example.com:8443/org/app.git", "https", "git.example.com:8443", True),
        ("https://git.example.com/org/app.git", "http", "git.example.com", False),
        ("https://git.example.com/org/app.git", "https", "git.example.com:8443", False),
        ("https://git.example.com:8443/org/app.git", "https", "git.example.com", False),
        ("https://git.example.com/org/app.git", "https", "example.com", False),
        ("https://git.example.com/org/app.git", "https", "git.example.com.evil.io", False),
        ("https://git.example.com/org/app.git", "https", "gitxexample.com", False),
        ("https://git.example.com@evil.io/org/app.git", "https", "git.example.com", False),
        ("https://*.example.com/org/app.git", "https", "git.example.com", False),
    ],
)
def test_the_helper_answers_only_for_the_clone_url(sandbox, origin, protocol, host, answered):
    sandbox.checkout(origin)

    code, output = sandbox.cli(
        f'printf "protocol={protocol}\\nhost={host}\\n\\n" | git credential fill > ../answer || true'
    )

    assert code == 0, output
    answer = (sandbox.output / "answer").read_text().splitlines()
    if answered:
        assert f"username={USERNAME}" in answer
        assert f"password={sandbox.token}" in answer
    else:
        assert not answer
    _assert_no_token(output, sandbox.token)


def test_a_public_repository_needs_no_token_in_the_secret(sandbox):
    sandbox.repository("public.git")
    server = sandbox.server()
    sandbox.trust_certificate()
    sandbox.secret = Secret(sandbox.root / "legacy-secret", id_rsa="PRIVATE KEY")

    code, output = sandbox.clone(f"https://localhost:{server.port}/public.git")

    assert code == 0, output
    assert not (sandbox.home / ".ssh").exists()


def test_a_secret_without_a_token_is_reported(sandbox):
    sandbox.repository()
    server = sandbox.server()
    sandbox.trust_certificate()
    sandbox.secret = Secret(sandbox.root / "legacy-secret", id_rsa="PRIVATE KEY")

    code, output = sandbox.clone(f"https://localhost:{server.port}/private.git")

    assert code != 0
    assert "The Git secret has no username or token" in output
    assert not server.credentials


def test_basic_auth_workspace_works_without_the_git_secret(sandbox):
    sandbox.repository()
    server = sandbox.server()
    sandbox.trust_certificate()
    basic_auth = sandbox.root / "basic-auth"
    basic_auth.mkdir()
    (basic_auth / ".gitconfig").write_text("[credential]\n\thelper = store\n")
    (basic_auth / ".git-credentials").write_text(
        f"https://{USERNAME}:{sandbox.token}@localhost%3a{server.port}\n"
    )

    code, output = sandbox.run(
        "git-clone",
        {"url": f"https://localhost:{server.port}/private.git", "revision": "main",
         "subdirectory": "source"},
        {"output": sandbox.output, "basic-auth": basic_auth},
    )

    assert code == 0, output
    assert (sandbox.source / "README.md").exists()


def test_the_ca_of_the_basic_auth_workspace_has_priority(sandbox):
    sandbox.repository()
    server = sandbox.server()
    # An unrelated private CA must not replace the CA of the .gitconfig.
    (sandbox.custom_ca / "ca.crt").write_text("unrelated\n")
    basic_auth = sandbox.root / "basic-auth"
    basic_auth.mkdir()
    (basic_auth / ".git-credentials").write_text("")
    (basic_auth / ".gitconfig").write_text(
        f"[http]\n\tsslCAInfo = {sandbox.ca_workspace()}/ca-bundle.crt\n"
    )

    code, output = sandbox.clone(
        f"https://localhost:{server.port}/private.git", {"basic-auth": basic_auth}
    )

    assert code == 0, output


def test_spaces_around_an_https_url_do_not_select_ssh(sandbox):
    sandbox.trust_certificate()

    _, output = sandbox.clone(" https://localhost:1/private.git ")

    assert (sandbox.home / ".git-auth-helper").exists(), output
    assert not (sandbox.home / ".ssh").exists()


def test_credentials_in_the_origin_url_are_not_logged(sandbox):
    sandbox.checkout("https://user:origin-password@git.example.com/org/app.git")

    code, output = sandbox.cli("git status")

    assert code == 0, output
    assert "+ eval" in output, "command tracing is on"
    assert "origin-password" not in output


def _use_ssh_secret(sandbox, **keys):
    # Plain files: chmod -R does not follow the links of a mounted Secret on macOS.
    sandbox.secret.path = sandbox.root / "ssh-secret"
    sandbox.secret.path.mkdir()
    for key, value in {"id_rsa": "PRIVATE KEY", **keys}.items():
        (sandbox.secret.path / key).write_text(value)


def _assert_ssh_directory_copied(sandbox):
    ssh = sandbox.home / ".ssh"
    assert (ssh / "id_rsa").read_text() == "PRIVATE KEY\n"
    assert (ssh / "id_rsa").stat().st_mode & 0o777 == 0o400
    assert ssh.stat().st_mode & 0o777 == 0o700
    config = sandbox.home / ".gitconfig"
    assert not config.exists() or not re.search(r"credential|sslCAInfo", config.read_text())


@pytest.mark.parametrize("form", ["ssh://git@git.example.com:22{path}", "git@git.example.com:{path}"])
def test_clone_and_push_over_ssh(sandbox, form):
    repository = sandbox.repository()
    # A secret with both credential sets: the URL selects the transport.
    _use_ssh_secret(sandbox, username=USERNAME, token=sandbox.token)
    sandbox.trust_certificate()
    url = form.format(path=repository)

    code, output = sandbox.clone(url)
    assert code == 0, output
    assert sandbox.result("commit") == _git("rev-parse", "main", cwd=repository)
    _assert_ssh_directory_copied(sandbox)

    # git-cli runs in its own pod.
    sandbox.home = sandbox.root / "home-git-cli"
    sandbox.home.mkdir()
    code, output = sandbox.cli("git tag -a v1 -m one\ngit push --tags")
    assert code == 0, output
    assert _git("tag", cwd=repository) == "v1"
    _assert_ssh_directory_copied(sandbox)
    # core.sshCommand of git-init is used by git-clone, GIT_SSH_COMMAND by git-cli.
    calls = sandbox.ssh_log.read_text().splitlines()
    assert "StrictHostKeyChecking=accept-new" in calls[0]
    assert f"-i {sandbox.home}/.ssh/id_rsa -o StrictHostKeyChecking=no" in calls[-1]


def test_git_cli_without_origin_uses_the_ssh_directory(sandbox):
    sandbox.checkout()
    _use_ssh_secret(sandbox)

    code, output = sandbox.cli("git status")

    assert code == 0, output
    _assert_ssh_directory_copied(sandbox)


@pytest.mark.parametrize("task", [
    "git-clone", "git-cli", "gerrit-set-review", "github-set-status",
    "gitlab-set-status", "gitlab-set-label", "bitbucket-set-status",
])
def test_the_custom_ca_secret_is_optional(tasks, task):
    spec = tasks[task]["spec"]
    volume = next(v for v in spec["volumes"] if v["name"] == "custom-ca")
    assert volume["secret"] == {
        "secretName": "custom-ca-certificates",
        "optional": True,
        "items": [{"key": "ca.crt", "path": "ca.crt"}],
    }
    mount = next(m for m in spec["steps"][0]["volumeMounts"] if m["name"] == "custom-ca")
    assert mount["readOnly"] is True
