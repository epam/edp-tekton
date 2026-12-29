import json
import pathlib
import re

import pytest
import yaml

from .helpers import helm_template
from .task_script import REPORT_TASKS as TASKS, run_script, secret_mounts, step_script

PROVIDERS = ["bitbucket", "gerrit", "github", "gitlab"]
CONFIG = json.dumps({"global": {"gitProviders": PROVIDERS}})

NO_HOST = {
    "github-set-status": "No API host: GIT_SOURCE_URL and GITHUB_HOST_URL are empty",
    "gitlab-set-status": "No usable host in GITLAB_HOST_URL",
    "gitlab-set-label": "No usable host in GITLAB_HOST_URL",
    "bitbucket-set-status": "No API host: BITBUCKET_HOST_URL is empty",
    "gerrit-set-review": "No usable host in GIT_SOURCE_URL",
}


@pytest.fixture(scope="module")
def rendered():
    return helm_template(CONFIG)


@pytest.mark.parametrize("host", [None, "", " "])
@pytest.mark.parametrize("name", TASKS)
def test_without_a_host_no_request_leaves_the_task(rendered, tmp_path, name, host):
    host_param, _, params = TASKS[name]
    mounts = secret_mounts(tmp_path, creds={"username": "ci-user", "token": "fake-token"})
    given = dict(params) if host is None else {**params, host_param: host}
    script, env = step_script(rendered["task"][name], given, mounts["creds"])

    code, log, requests = run_script(tmp_path, script, env)

    assert code == 1
    assert NO_HOST[name] in log
    assert "Traceback" not in log
    assert not requests


def test_no_param_default_of_a_status_task_names_a_public_host(rendered):
    public = re.compile(r"github\.com|gitlab\.com|bitbucket\.org")

    assert not [
        f"{name}/{param['name']}"
        for name in TASKS
        for param in rendered["task"][name]["spec"]["params"]
        if public.search(param.get("default", ""))
    ]


def _enabled(resources):
    return {key: _enabled(value) if isinstance(value, dict) else True for key, value in resources.items()}


def test_each_pipeline_gives_the_host(rendered):
    values = yaml.safe_load(pathlib.Path("charts/pipelines-library/values.yaml").read_text())
    pipelines = helm_template(json.dumps({
        "global": {"gitProviders": PROVIDERS},
        "pipelines": {"deployableResources": _enabled(values["pipelines"]["deployableResources"])},
    }))["pipeline"]
    assert pipelines.keys() > rendered["pipeline"].keys()

    checked = set()
    for name, pipeline in pipelines.items():
        spec = pipeline["spec"]
        for task in spec.get("tasks", []) + spec.get("finally", []):
            status_task = task.get("taskRef", {}).get("name")
            if status_task not in TASKS:
                continue
            where = f"{name}/{task['name']}"
            params = {p["name"]: p["value"] for p in task["params"]}
            if status_task == "bitbucket-set-status":
                assert params[TASKS[status_task][0]] == "api.bitbucket.org", where
            else:
                assert params[TASKS[status_task][0]] == "$(params.git-source-url)", where
                assert "git-source-url" in {p["name"] for p in spec["params"]}, where
            checked.add(status_task)

    # The chart has no pipeline with gitlab-set-label.
    assert checked == TASKS.keys() - {"gitlab-set-label"}


@pytest.mark.parametrize("kind", ["build-template", "review-template", "security-template", "run-autotests"])
@pytest.mark.parametrize("provider", PROVIDERS)
def test_each_trigger_template_gives_the_source_url(rendered, provider, kind):
    template = rendered["triggertemplate"][f"{provider}-{kind}"]["spec"]

    (run,) = template["resourcetemplates"]
    (url,) = [p["value"] for p in run["spec"]["params"] if p["name"] == "git-source-url"]

    if kind == "run-autotests":
        # The portal replaces a URL that holds "<". The Tasks refuse it.
        assert "<" in url
        return
    assert url == "$(tt.params.gitrepositoryurl)"
    (param,) = [p for p in template["params"] if p["name"] == "gitrepositoryurl"]
    assert "default" not in param


def test_each_trigger_template_is_checked(rendered):
    names = {f"{provider}-{kind}" for provider in PROVIDERS
             for kind in ("build-template", "review-template", "security-template", "run-autotests")}

    assert {name for name in rendered["triggertemplate"] if name.split("-")[0] in PROVIDERS} == names
