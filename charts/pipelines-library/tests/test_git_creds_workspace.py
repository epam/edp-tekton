import shutil
import subprocess
from pathlib import Path

import pytest
import yaml

from .helpers import chart_dir

HELPERS = [
    "ansible-check-build-common",
    "bitbucket-build-start",
    "bitbucket-build-vote",
    "bitbucket-review-start",
    "bitbucket-review-vote",
    "build-pipeline-end",
    "build-pipeline-lib-end",
    "build-pipeline-rpm-end",
    "gerrit-build-start",
    "gerrit-review-start",
    "gerrit-review-vote",
    "github-build-start",
    "github-build-vote",
    "github-review-start",
    "github-review-vote",
    "gitlab-build-start",
    "gitlab-build-vote",
    "gitlab-review-start",
    "gitlab-review-vote",
    "helm-library-review-common",
    "opa-build-common",
    "terraform-check-build-common",
]

CALLER_CONTEXT = '(dict "Values" .Values "gitCredsWorkspace" "my-creds")'


def bound_workspaces(node):
    if isinstance(node, list):
        return [name for item in node for name in bound_workspaces(item)]
    if not isinstance(node, dict):
        return []
    if node.get("name") in ("ssh-directory", "git-creds") and "workspace" in node:
        return [node["workspace"]]
    return bound_workspaces(list(node.values()))


def render_probe(tmp_path, probe_lines):
    chart = tmp_path / "pipelines-library"
    shutil.copytree(chart_dir(), chart)
    header = ["apiVersion: v1", "kind: ConfigMap", "metadata:", "  name: probe", "data:"]
    (chart / "templates" / "probe.yaml").write_text("\n".join(header + probe_lines) + "\n")
    return subprocess.run(
        ["helm", "template", "release-name", str(chart), "--show-only", "templates/probe.yaml"],
        capture_output=True,
        text=True,
    )


@pytest.fixture(scope="module")
def rendered_helpers(tmp_path_factory):
    probe = []
    for helper in HELPERS:
        probe.append(f"  {helper}: |")
        probe.append(f'    {{{{- include "{helper}" {CALLER_CONTEXT} | nindent 4 }}}}')
    result = render_probe(tmp_path_factory.mktemp("probe"), probe)
    assert result.returncode == 0, result.stderr
    return yaml.safe_load(result.stdout)["data"]


@pytest.mark.parametrize("helper", HELPERS)
def test_helper_binds_workspace_of_caller(rendered_helpers, helper):
    bound = bound_workspaces(yaml.safe_load(rendered_helpers[helper]))

    assert bound
    assert set(bound) == {"my-creds"}


def test_helper_fails_without_workspace_name(tmp_path):
    result = render_probe(tmp_path, ['  build: |', '    {{- include "build-pipeline-end" . | nindent 4 }}'])

    assert result.returncode != 0
    assert "gitCredsWorkspace" in result.stderr


def test_chart_templates_have_no_ssh_creds():
    template_files = [
        *Path("./charts/common-library/templates").rglob("*"),
        *Path("./charts/pipelines-library/templates").rglob("*"),
    ]

    fixed = [str(f) for f in template_files if f.is_file() and "ssh-creds" in f.read_text()]

    assert fixed == []


def test_hack_and_guide_have_no_ssh_creds():
    files = [*Path("./hack").glob("*.sh"), Path("./CLAUDE.md")]

    fixed = [str(f) for f in files if "ssh-creds" in f.read_text()]

    assert fixed == []


def test_rendered_chart_has_no_ssh_creds():
    result = subprocess.run(
        ["helm", "template", "release-name", str(chart_dir())],
        capture_output=True,
        text=True,
    )

    assert result.returncode == 0, result.stderr
    assert "ssh-creds" not in result.stdout
