import json
import os
import subprocess
import sys
from pathlib import Path

import pytest

from .helpers import helm_template

# The output keeps the quotes of -o=jsonpath='...'.
KUBECTL = """
import json, os, sys

resources = json.loads(os.environ["RESOURCES"])
kind, name = sys.argv[2], sys.argv[3]
key = kind.split(".")[0] + "/" + name
if key not in resources:
    sys.exit("not found: " + key)
spec = resources[key]
if sys.argv[4] == "-o=jsonpath='{.spec.gitServer}'":
    print("'" + spec["gitServer"] + "'", end="")
else:
    print("'" + json.dumps(spec) + "'", end="")
"""

TKN = """
import json, os, sys

with open(os.environ["TKN_LOG"], "a") as log:
    log.write(json.dumps(sys.argv[1:]) + "\\n")
print("tkn pipelinerun logs autotests-gradle-run-abc12 -f")
"""

# pkg/gitserver has the same URL rule: its test runs the same cases.
CLONE_URL_CASES = json.loads(Path("./pkg/gitserver/testdata/clone_url.json").read_text())


@pytest.fixture(scope="module")
def script():
    task = helm_template("")["task"]["init-autotests"]
    (step,) = task["spec"]["steps"]
    return step["script"]


def https_git_server(secret_name="team-a-app", host="git.example.com", **spec):
    return {"gitHost": host, "gitProvider": "gitlab", "gitUser": "git", "httpsPort": 443,
            "secretRef": {"name": secret_name}, **spec}


def ssh_git_server(**spec):
    return {"gitHost": "git.example.com", "gitProvider": "gitlab", "gitUser": "git", "httpsPort": 443,
            "sshPort": 2222, "nameSshKeySecret": "ci-gitlab", **spec}


def started_runs(tmp_path, script, *git_servers, git_url_path="/org/autotests"):
    resources = {"stages/flow-dev": {"qualityGates": [
        {"qualityGateType": "autotests", "autotestName": f"autotests-{i}",
         "branchName": "main", "stepName": f"step-{i}"}
        for i in range(len(git_servers))
    ]}}
    for i, git_server in enumerate(git_servers):
        resources[f"gitserver/server-{i}"] = git_server
        resources[f"codebase/autotests-{i}"] = {
            "gitServer": f"server-{i}", "gitUrlPath": git_url_path,
            "buildTool": "gradle", "framework": "java21",
        }

    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    for name, source in {"kubectl": KUBECTL, "tkn": TKN}.items():
        (bin_dir / name).write_text(f"#!{sys.executable}\n{source}")
        (bin_dir / name).chmod(0o755)
    (tmp_path / "script.py").write_text(script.replace("/tekton/results/", f"{tmp_path}/result-"))
    log = tmp_path / "tkn.log"

    result = subprocess.run(
        [sys.executable, str(tmp_path / "script.py")],
        cwd=tmp_path,
        env={
            "PATH": f"{bin_dir}{os.pathsep}{os.environ['PATH']}",
            "RESOURCES": json.dumps(resources), "TKN_LOG": str(log),
            "DEPLOYMENT_FLOW": "flow", "ENVIRONMENT": "dev", "PARENT_PIPELINE_NAME": "parent",
            "CODEBASE_TAGS": "codebase_tags", "AUTOTEST_PIPELINES": str(tmp_path / "pipelines"),
        },
        stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=30,
    )
    assert result.returncode == 0, result.stdout

    runs = []
    for line in log.read_text().splitlines():
        args = json.loads(line)
        options = list(zip(args, args[1:]))
        run = dict(value.split("=", 1) for flag, value in options if flag == "-p")
        workspaces = [value for flag, value in options if flag == "--workspace"]
        run["git-creds"] = next(w for w in workspaces if w.startswith("name=git-creds,"))
        runs.append(run)
    return runs


def source_and_creds(run):
    return run["git-source-url"], run["git-creds"]


@pytest.mark.parametrize("case", CLONE_URL_CASES, ids=lambda case: case["name"])
def test_clone_url_and_secret_follow_the_git_server(tmp_path, script, case):
    (run,) = started_runs(tmp_path, script, case["gitServer"], git_url_path=case["gitUrlPath"])

    assert source_and_creds(run) == (case["cloneUrl"], "name=git-creds,secret=ci-git-server")


def test_each_autotest_follows_its_own_git_server(tmp_path, script):
    runs = started_runs(tmp_path, script, https_git_server(), ssh_git_server())

    assert [source_and_creds(run) for run in runs] == [
        ("https://git.example.com/org/autotests.git", "name=git-creds,secret=team-a-app"),
        ("ssh://git@git.example.com:2222/org/autotests", "name=git-creds,secret=ci-gitlab"),
    ]
