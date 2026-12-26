import re
import shutil
import urllib.parse

import pytest

from .helpers import helm_template
from .task_script import (
    STATUS_TASKS, GitProvider, make_certificates, run_step, secret_mounts, step_script,
)

CONFIG = """
global:
  gitProviders:
    - bitbucket
    - gerrit
    - github
    - gitlab
"""

TOKEN = "fake-status-token"
EXAMPLE_URL = "https://<git-host>/<repository>.git"
HOSTILE = '''it's "quoted" \\ {0} """ + str(__import__("os").getpid()) + """ $HOME %s'''

TASKS = {
    **STATUS_TASKS,
    "gerrit-set-review": ("GIT_SOURCE_URL", "https://{}/repo", {
        "CHANGE_NUMBER": "7", "PATCHSET_NUMBER": "2", "MESSAGE": "Build Started",
    }),
}

needs_openssl = pytest.mark.skipif(
    shutil.which("openssl") is None, reason="The local HTTPS server needs openssl"
)


@pytest.fixture(scope="module")
def tasks():
    return helm_template(CONFIG, show_only=[f"templates/tasks/{name}.yaml" for name in TASKS])["task"]


@pytest.fixture(scope="module")
def certificate(tmp_path_factory):
    return make_certificates(tmp_path_factory.mktemp("certificate"), "private-ca")


@pytest.fixture
def provider(certificate):
    server = GitProvider(certificate)
    yield server
    server.close()


@pytest.fixture
def silent_provider(certificate):
    server = GitProvider(certificate, answer=False)
    yield server
    server.close()


@pytest.fixture
def run(tasks, tmp_path):
    def run_task(name, ca_file=None, edit=lambda script: script, **params):
        mounts = secret_mounts(
            tmp_path, creds={"username": "ci-user", "token": TOKEN},
            custom_ca={"ca.crt": ca_file.read_text()} if ca_file else None,
        )
        script, env = step_script(tasks[name], {**TASKS[name][2], **params}, mounts["creds"])
        script = edit(script.replace("/etc/custom-certs", str(mounts["custom_ca"])))
        code, log = run_step(tmp_path, script, env)
        assert TOKEN not in log
        return code, log

    return run_task


def test_the_default_source_url_of_each_pipeline_has_no_real_host():
    urls = {
        name: param["default"]
        for name, pipeline in helm_template(CONFIG)["pipeline"].items()
        for param in pipeline["spec"].get("params", [])
        if param["name"] == "git-source-url" and "default" in param
    }

    assert {name.partition("-")[0] for name in urls} >= {"bitbucket", "gerrit", "github", "gitlab"}
    assert set(urls.values()) == {EXAMPLE_URL}
    assert re.match(r"https://<[^<>/]+>/", EXAMPLE_URL)


@pytest.mark.parametrize("name", TASKS)
def test_the_script_has_no_param_text(tasks, name):
    _, *lines = tasks[name]["spec"]["steps"][0]["script"].splitlines()

    assert not [line for line in lines if "$(params." in line]


# bitbucket-set-status takes no source URL.
@pytest.mark.parametrize("name", [name for name in TASKS if name != "bitbucket-set-status"])
def test_the_default_source_url_fails_before_a_connection(run, name):
    param = TASKS[name][0]
    url = EXAMPLE_URL.replace("https://", "https://oauth2:url-password@")

    def without_network(script):
        shebang, _, rest = script.partition("\n")
        return f"{shebang}\nimport socket\nsocket.getaddrinfo = None\n{rest}"

    code, log = run(name, edit=without_network, **{param: url})

    assert code == 1
    assert f"{param} is an example, not a clone URL" in log
    assert "url-password" not in log
    assert "Traceback" not in log


@needs_openssl
@pytest.mark.parametrize("name, param, sent", [
    ("gitlab-set-status", "DESCRIPTION", lambda r: r["query"]["description"]),
    ("gitlab-set-status", "CONTEXT", lambda r: r["query"]["context"]),
    ("gitlab-set-status", "TARGET_URL", lambda r: r["query"]["target_url"]),
    ("gitlab-set-status", "STATE", lambda r: r["query"]["state"]),
    ("gitlab-set-status", "REF", lambda r: r["query"]["ref"]),
    ("gitlab-set-status", "REPO_FULL_NAME",
     lambda r: urllib.parse.unquote(r["path"].split("/projects/")[1].split("/")[0])),
    ("gitlab-set-label", "LABEL_PREFIX", lambda r: r["query"]["add_labels"].removesuffix("passed")),
    ("gitlab-set-label", "ADD_LABELS", lambda r: r["query"]["add_labels"].removeprefix("krci::")),
    ("gitlab-set-label", "REMOVE_LABELS", lambda r: r["query"]["remove_labels"].removeprefix("krci::")),
    ("gitlab-set-label", "REPO_FULL_NAME",
     lambda r: urllib.parse.unquote(r["path"].split("/projects/")[1].split("/")[0])),
    ("bitbucket-set-status", "DESCRIPTION", lambda r: r["body"]["description"]),
    ("bitbucket-set-status", "TARGET_URL", lambda r: r["body"]["url"]),
    ("bitbucket-set-status", "KEY", lambda r: r["body"]["key"]),
    ("bitbucket-set-status", "NAME", lambda r: r["body"]["name"]),
])
def test_a_param_value_arrives_unchanged(run, provider, certificate, name, param, sent):
    host_param, url, _ = TASKS[name]

    code, log = run(name, ca_file=certificate / "ca.crt",
                    **{host_param: url.format(provider.host), param: HOSTILE})

    assert code == 0, log
    (request,) = provider.requests
    assert sent(request) == HOSTILE


@pytest.mark.parametrize("name", ["gitlab-set-status", "gitlab-set-label", "bitbucket-set-status"])
def test_a_host_value_is_not_code(run, tmp_path, name):
    marker = tmp_path / "executed"
    code, _ = run(name, **{TASKS[name][0]: f'" + str(open("{marker}", "w")) + "'})

    assert code != 0
    assert not marker.exists()


@needs_openssl
@pytest.mark.parametrize("name", TASKS)
def test_a_server_without_an_answer_ends_the_step(run, silent_provider, certificate, name):
    host_param, url, _ = TASKS[name]

    def short_timeout(script):
        assert "timeout=60" in script
        return script.replace("timeout=60", "timeout=1")

    code, log = run(name, ca_file=certificate / "ca.crt", edit=short_timeout,
                    **{host_param: url.format(silent_provider.host)})

    assert code == 1
    assert len(silent_provider.requests) == 1
    assert "timed out" in log
    if name != "gerrit-set-review":
        assert f"Request to {silent_provider.host} failed: " in log
    assert "Traceback" not in log
