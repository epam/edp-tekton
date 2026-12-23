import shutil
from pathlib import Path
from subprocess import check_output

import pytest
import yaml

HELPERS = [
    "ansible-check-build-common",
    "bitbucket-build-start",
    "bitbucket-review-start",
    "build-pipeline-end",
    "build-pipeline-lib-end",
    "build-pipeline-rpm-end",
    "gerrit-build-start",
    "gerrit-review-start",
    "gerrit-review-vote",
    "github-build-start",
    "github-review-start",
    "gitlab-build-start",
    "gitlab-review-start",
    "helm-library-review-common",
    "opa-build-common",
    "terraform-check-build-common",
]

CONTEXTS = {
    "default": ".",
    "custom": '(dict "Values" .Values "gitCredsWorkspace" "git-creds")',
}


def bound_workspaces(node):
    if isinstance(node, list):
        return [name for item in node for name in bound_workspaces(item)]
    if not isinstance(node, dict):
        return []
    if node.get("name") == "ssh-directory" and "workspace" in node:
        return [node["workspace"]]
    return bound_workspaces(list(node.values()))


@pytest.fixture(scope="module")
def rendered_helpers(tmp_path_factory):
    chart = tmp_path_factory.mktemp("probe") / "pipelines-library"
    shutil.copytree("./charts/pipelines-library", chart)
    probe = ["apiVersion: v1", "kind: ConfigMap", "metadata:", "  name: probe", "data:"]
    for helper in HELPERS:
        for case, context in CONTEXTS.items():
            probe.append(f"  {helper}.{case}: |")
            probe.append(f'    {{{{- include "{helper}" {context} | nindent 4 }}}}')
    (Path(chart) / "templates" / "probe.yaml").write_text("\n".join(probe) + "\n")

    output = check_output(
        ["helm", "template", "release-name", str(chart), "--show-only", "templates/probe.yaml"]
    )
    return yaml.safe_load(output)["data"]


@pytest.mark.parametrize("helper", HELPERS)
@pytest.mark.parametrize("case,expected", [("default", "ssh-creds"), ("custom", "git-creds")])
def test_helper_binds_workspace_of_caller(rendered_helpers, helper, case, expected):
    bound = bound_workspaces(yaml.safe_load(rendered_helpers[f"{helper}.{case}"]))

    assert bound
    assert set(bound) == {expected}


def test_shared_helpers_have_no_fixed_workspace_name():
    helper_files = [
        *Path("./charts/common-library/templates").glob("_*"),
        *Path("./charts/pipelines-library/templates").rglob("_*"),
    ]

    fixed = [str(f) for f in helper_files if "workspace: ssh-creds" in f.read_text()]

    assert fixed == []
