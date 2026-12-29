import csv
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
if os.environ["TKN_ERROR"]:
    sys.exit(os.environ["TKN_ERROR"])
print(os.environ["TKN_STDOUT"])
"""

# Output of `tkn pipeline start`: the script reads the run name from it.
STARTED = "tkn pipelinerun logs autotests-gradle-run-abc12 -f"

# pkg/gitserver builds the same URL: its test runs the same cases.
CLONE_URL_CASES = json.loads(Path("./pkg/gitserver/testdata/clone_url.json").read_text())


@pytest.fixture(scope="module")
def script():
    task = helm_template("")["task"]["init-autotests"]
    (step,) = task["spec"]["steps"]
    return step["script"]


def https_git_server(secret_name="team-a-app", url="https://git.example.com"):
    return {"url": url, "gitProvider": "gitlab", "secretRef": {"name": secret_name}}


def run_init_autotests(tmp_path, script, *git_servers, gate=None, git_url_path="/org/autotests",
                       tkn_error="", tkn_stdout=STARTED):
    """One autotests quality gate per GitServer. gate overrides fields of each gate."""
    resources = {"stages/flow-dev": {"qualityGates": [
        {"qualityGateType": "autotests", "autotestName": f"autotests-{i}",
         "branchName": "main", "stepName": f"step-{i}", **(gate or {})}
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
            "TKN_ERROR": tkn_error, "TKN_STDOUT": tkn_stdout,
            "DEPLOYMENT_FLOW": "flow", "ENVIRONMENT": "dev", "PARENT_PIPELINE_NAME": "parent",
            "CODEBASE_TAGS": "codebase_tags", "AUTOTEST_PIPELINES": str(tmp_path / "pipelines"),
        },
        stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=30,
    )
    calls = [json.loads(line) for line in log.read_text().splitlines()] if log.exists() else []
    return result, calls


def started_runs(tmp_path, script, *git_servers, **options):
    result, calls = run_init_autotests(tmp_path, script, *git_servers, **options)
    assert result.returncode == 0, result.stdout

    runs = []
    for args in calls:
        pairs = list(zip(args, args[1:]))
        run = dict(value.split("=", 1) for flag, value in pairs if flag == "-p")
        workspaces = [value for flag, value in pairs if flag == "--workspace"]
        run["git-creds"] = next(w for w in workspaces if w.startswith("name=git-creds,"))
        # tkn reads each --labels value as one CSV record.
        run["labels"] = [
            label for flag, value in pairs if flag == "--labels" for label in next(csv.reader([value]))
        ]
        runs.append(run)
    return runs


def source_and_creds(run):
    return run["git-source-url"], run["git-creds"]


@pytest.mark.parametrize("case", [case for case in CLONE_URL_CASES if "cloneUrl" in case], ids=lambda case: case["name"])
def test_clone_url_and_secret_follow_the_git_server(tmp_path, script, case):
    (run,) = started_runs(tmp_path, script, case["gitServer"], git_url_path=case["gitUrlPath"])

    assert source_and_creds(run) == (case["cloneUrl"], "name=git-creds,secret=ci-git-server")


@pytest.mark.parametrize("case", [case for case in CLONE_URL_CASES if "error" in case], ids=lambda case: case["name"])
def test_refused_git_server_starts_no_run(tmp_path, script, case):
    result, calls = run_init_autotests(tmp_path, script, https_git_server(), case["gitServer"])

    assert result.returncode == 1
    assert calls == []
    assert "GitServer server-1" in result.stdout
    assert case["error"] in result.stdout
    assert "see the GitServer status" in result.stdout
    assert "Traceback" not in result.stdout


def test_a_refused_url_is_not_in_the_log(tmp_path, script):
    result, calls = run_init_autotests(
        tmp_path, script, https_git_server(url="http://bot:s3cret@git.example.com"),
    )

    assert result.returncode == 1
    assert calls == []
    assert "s3cret" not in result.stdout


def test_each_autotest_follows_its_own_git_server(tmp_path, script):
    runs = started_runs(
        tmp_path, script, https_git_server(), https_git_server("ci-gitlab", "https://gitlab.example.com:8443"),
    )

    assert [source_and_creds(run) for run in runs] == [
        ("https://git.example.com/org/autotests.git", "name=git-creds,secret=team-a-app"),
        ("https://gitlab.example.com:8443/org/autotests.git", "name=git-creds,secret=ci-gitlab"),
    ]


def test_arguments_of_the_started_run(tmp_path, script):
    _, calls = run_init_autotests(tmp_path, script, https_git_server())

    assert calls == [[
        "pipeline", "start", "autotests-gradle",
        "--use-param-defaults",
        "--serviceaccount", "tekton-unprivileged",
        "-p", "git-source-url=https://git.example.com/org/autotests.git",
        "-p", "git-source-revision=main",
        "-p", "stage-name=dev",
        "-p", "cd-pipeline-name=flow",
        "-p", "base-image=gradle:8.11-jdk21",
        "-p", "step-name=flow-dev-step-0",
        "--labels", '"app.edp.epam.com/pipeline=flow"',
        "--labels", '"app.edp.epam.com/stage=dev"',
        "--labels", '"app.edp.epam.com/codebase=autotests-0"',
        "--labels", '"app.edp.epam.com/branch=main"',
        "--labels", '"app.edp.epam.com/parentPipelineRun=parent"',
        "--workspace", "name=git-creds,secret=team-a-app",
        "--workspace", "name=shared-workspace,volumeClaimTemplateFile=/var/configmap/volumeclaimtemplate.yaml",
    ]]
    assert (tmp_path / "pipelines").read_text().split() == ["autotests-gradle-run-abc12"]


@pytest.mark.parametrize("field, param, prefix", [
    ("branchName", "git-source-revision", ""),
    ("stepName", "step-name", "flow-dev-"),
])
@pytest.mark.parametrize("value", [
    "a;touch pwned", "a && touch pwned", "a|touch pwned", "$(touch pwned)", "`touch pwned`",
    "a\ntouch pwned", "a 'b' \"c\" > pwned", "a -p stage-name=prod",
])
def test_shell_metacharacters_are_passed_as_data(tmp_path, script, field, param, prefix, value):
    (run,) = started_runs(tmp_path, script, https_git_server(), gate={field: value})

    assert run[param] == prefix + value
    assert run["stage-name"] == "dev"
    assert not (tmp_path / "pwned").exists()


@pytest.mark.parametrize("branch", [
    "main,app.edp.epam.com/pipelinetype=review,app.edp.epam.com/codebase=other",
    'main","app.edp.epam.com/codebase=other',
])
def test_a_branch_name_does_not_add_a_label(tmp_path, script, branch):
    (run,) = started_runs(tmp_path, script, https_git_server(), gate={"branchName": branch})

    assert run["labels"] == [
        "app.edp.epam.com/pipeline=flow",
        "app.edp.epam.com/stage=dev",
        "app.edp.epam.com/codebase=autotests-0",
        f"app.edp.epam.com/branch={branch}",
        "app.edp.epam.com/parentPipelineRun=parent",
    ]


def test_a_quote_in_a_branch_name_is_a_quoted_csv_field(tmp_path, script):
    _, (args,) = run_init_autotests(tmp_path, script, https_git_server(), gate={"branchName": '"'})

    assert '"app.edp.epam.com/branch="""' in args


def test_failed_start_ends_the_step_with_the_tkn_error(tmp_path, script):
    result, calls = run_init_autotests(
        tmp_path, script, https_git_server(), https_git_server(),
        tkn_error="Error: Pipeline name autotests-gradle does not exist",
    )

    assert result.returncode == 1
    assert "Error: Pipeline name autotests-gradle does not exist" in result.stdout
    assert "Traceback" not in result.stdout
    assert len(calls) == 1
    assert not (tmp_path / "pipelines").exists()


def test_start_without_a_run_name_ends_the_step_with_the_tkn_output(tmp_path, script):
    result, _ = run_init_autotests(tmp_path, script, https_git_server(), tkn_stdout="unexpected output")

    assert result.returncode == 1
    assert "unexpected output" in result.stdout
    assert "Traceback" not in result.stdout
