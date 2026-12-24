"""A review compares the change with its target branch, so the clone has to hold that branch."""

import json
import os
import re
import shutil
import subprocess

import pytest

from .helpers import helm_template

RENDERED = helm_template("""
global:
  gitProviders:
    - bitbucket
    - gerrit
    - github
    - gitlab
""")

# git-init of Tekton, reduced to the arguments that matter here
GIT_INIT = """
set -eu
for argument; do
  value=${argument#*=}
  case $argument in
    -url=*) url=$value ;;
    -revision=*) revision=$value ;;
    -path=*) path=$value ;;
    -depth=0) limit= ;;
    -depth=*) limit=--depth=$value ;;
  esac
done
git init -q "$path"
cd "$path"
git remote add origin "$url"
git fetch -q $limit origin "$revision"
git checkout -q FETCH_HEAD
"""


def test_reviews_clone_with_the_target_branch_their_tasks_take():
    target_branch = {"name": "targetBranch", "value": "$(params.targetBranch)"}
    clones = {}
    for name, pipeline in RENDERED["pipeline"].items():
        labels = pipeline["metadata"].get("labels", {})
        if labels.get("app.edp.epam.com/pipelinetype") == "review":
            tasks = {t["taskRef"]["name"]: t for t in pipeline["spec"]["tasks"]}
            clone = tasks.pop("git-clone")
            if target_branch["value"] in json.dumps(tasks):
                clones[name] = clone

    assert clones
    assert [n for n, t in clones.items() if target_branch not in t["params"]] == []


def git(directory, *arguments):
    identity = ["-c", "user.name=ci", "-c", "user.email=ci@example.com"]
    command = ["git", "-C", str(directory), *identity, *arguments]
    return subprocess.run(command, check=True, capture_output=True, text=True).stdout


@pytest.fixture
def origin(tmp_path):
    """A change of three commits whose target branch has moved on."""
    if not shutil.which("git"):
        pytest.skip("the clone step needs git")

    directory = tmp_path / "origin"
    directory.mkdir()
    git(directory, "init", "-q", "-b", "main")

    def commit(file, times=1):
        for number in range(times):
            (directory / file).write_text(f"{number}\n")
            git(directory, "add", file)
            git(directory, "commit", "-q", "-m", f"{file} {number}")

    commit("main.go", times=3)
    git(directory, "checkout", "-q", "-b", "change")
    commit("README.md", times=3)
    git(directory, "checkout", "-q", "main")
    commit("other.go")
    return directory


def run_clone(tmp_path, origin, target_branch):
    """Run the rendered script of the clone step and return the working copy."""
    git_init = tmp_path / "git-init.sh"
    git_init.write_text(GIT_INIT)

    spec = RENDERED["task"]["git-clone"]["spec"]
    params = {p["name"]: p.get("default", "") for p in spec["params"]}
    params |= {
        "url": origin.as_uri(),
        "revision": "change",
        "targetBranch": target_branch,
        "userHome": str(tmp_path),
    }
    variables = {f"params.{name}": value for name, value in params.items()} | {
        "workspaces.output.path": str(tmp_path / "clone"),
        "results.commit.path": str(tmp_path / "commit"),
        "results.url.path": str(tmp_path / "url"),
    }

    def resolve(text):
        return re.sub(r"\$\(([\w.-]+)\)", lambda m: variables.get(m[1], m[0]), text)

    step = spec["steps"][0]
    script = resolve(step["script"]).replace("/ko-app/git-init", f"sh '{git_init}'")
    env = {e["name"]: resolve(e["value"]) for e in step["env"]}
    subprocess.run(["sh", "-c", script], env={**os.environ, **env}, check=True)
    return tmp_path / "clone"


def test_clone_with_the_target_branch_finds_the_files_of_the_change(tmp_path, origin):
    clone = run_clone(tmp_path, origin, target_branch="main")
    # three dots compare with the merge base, as SonarQube and chart-testing do
    changed = git(clone, "diff", "--name-only", "origin/main...HEAD")
    assert changed.split() == ["README.md"]


def test_clone_without_a_target_branch_stays_shallow(tmp_path, origin):
    clone = run_clone(tmp_path, origin, target_branch="")
    assert git(clone, "rev-list", "--count", "HEAD").strip() == "2"
