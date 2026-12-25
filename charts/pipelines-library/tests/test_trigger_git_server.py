import json
import re
from subprocess import CalledProcessError

import pytest

from .helpers import helm_template

PROVIDERS = ["github", "gitlab", "bitbucket"]
# Gerrit has no stock interceptor and no webhook secret.
ALL_TEMPLATE_PROVIDERS = [*PROVIDERS, "gerrit"]

ALL_PROVIDERS = """
global:
  gitProviders:
    - github
    - gitlab
    - gerrit
    - bitbucket
"""

EVENT_TYPES = {
    "github-build": ["pull_request"],
    "github-review": ["pull_request", "issue_comment"],
    "gitlab-build": ["Merge Request Hook"],
    "gitlab-review": ["Merge Request Hook", "Note Hook"],
    "bitbucket-build": ["pullrequest:fulfilled"],
    "bitbucket-review": ["pullrequest:created", "pullrequest:comment_created", "pullrequest:updated"],
}
ALL_TRIGGERS = [*EVENT_TYPES, "gerrit-build", "gerrit-review"]

GIT_SERVERS = [
    ("team-a-app", "https://git.example.com/org/app.git"),
    ("team-b-app", "https://git.example.com:8443/org/app.git"),
    ("legacy-ssh", "ssh://git@git.example.com:2222/org/app"),
]


@pytest.fixture(scope="module")
def rendered():
    return helm_template(ALL_PROVIDERS)


def stock_params(trigger):
    return {p["name"]: p["value"] for p in trigger["spec"]["interceptors"][0]["params"]}


def binding_values(rendered, trigger, extensions):
    """A reference outside extensions stays as text."""

    def lookup(match):
        value = extensions
        for key in match.group(1).split("."):
            if not isinstance(value, dict) or key not in value:
                return match.group(0)
            value = value[key]
        return value

    return {
        param["name"]: re.sub(r"\$\(extensions\.([^)]+)\)", lookup, param["value"])
        for binding in trigger["spec"]["bindings"]
        for param in rendered["triggerbinding"][binding["ref"]]["spec"]["params"]
    }


def pipeline_run(trigger_template, values):
    """A param with no value stays as text, as in Tekton Triggers."""
    spec = trigger_template["spec"]
    declared = {p["name"]: p.get("default") for p in spec["params"]}

    def lookup(match):
        name = match.group(1)
        assert name in declared, f"{name} is not declared"
        value = values.get(name, declared[name])
        return match.group(0) if value is None else value

    def resolve(node):
        if isinstance(node, dict):
            return {key: resolve(value) for key, value in node.items()}
        if isinstance(node, list):
            return [resolve(item) for item in node]
        if isinstance(node, str):
            return re.sub(r"\$\(tt\.params\.([^)]+)\)", lookup, node)
        return node

    return resolve(spec["resourcetemplates"][0])


def git_creds_secret(run):
    (workspace,) = [w for w in run["spec"]["workspaces"] if w["name"] == "git-creds"]
    return workspace["secret"]["secretName"]


def source_url(run):
    (param,) = [p for p in run["spec"]["params"] if p["name"] == "git-source-url"]
    return param["value"]


@pytest.mark.parametrize("name", EVENT_TYPES)
def test_stock_interceptor_filters_event_types_only(rendered, name):
    trigger = rendered["trigger"][name]

    assert stock_params(trigger) == {"eventTypes": EVENT_TYPES[name]}


@pytest.mark.parametrize("name", ALL_TRIGGERS)
def test_edp_interceptor_runs_in_every_trigger(rendered, name):
    interceptors = [i["ref"] for i in rendered["trigger"][name]["spec"]["interceptors"]]

    assert {"name": "edp", "kind": "NamespacedInterceptor"} in interceptors


@pytest.mark.parametrize("secret_name, clone_url", GIT_SERVERS)
@pytest.mark.parametrize("name", ALL_TRIGGERS)
def test_run_uses_secret_and_url_of_the_resolved_git_server(rendered, name, secret_name, clone_url):
    trigger = rendered["trigger"][name]
    extensions = {"gitServer": {"name": "any", "secretName": secret_name, "cloneUrl": clone_url}}

    values = binding_values(rendered, trigger, extensions)
    run = pipeline_run(rendered["triggertemplate"][trigger["spec"]["template"]["ref"]], values)

    assert git_creds_secret(run) == secret_name
    assert source_url(run) == clone_url


@pytest.mark.parametrize("name", ["security-template", "run-autotests"])
@pytest.mark.parametrize("provider", ALL_TEMPLATE_PROVIDERS)
def test_template_without_a_trigger_binds_the_secret_param(rendered, provider, name):
    template = rendered["triggertemplate"][f"{provider}-{name}"]

    run = pipeline_run(template, {"gitSecretName": "team-a-app"})

    assert git_creds_secret(run) == "team-a-app"


@pytest.mark.parametrize("name", ["review-template", "build-template", "security-template", "run-autotests"])
@pytest.mark.parametrize("provider", ALL_TEMPLATE_PROVIDERS)
def test_secret_param_has_no_default(rendered, provider, name):
    params = rendered["triggertemplate"][f"{provider}-{name}"]["spec"]["params"]

    (param,) = [p for p in params if p["name"] == "gitSecretName"]
    assert "default" not in param


def test_gerrit_security_run_clones_the_given_url(rendered):
    template = rendered["triggertemplate"]["gerrit-security-template"]

    run = pipeline_run(
        template, {"gitrepositoryurl": "https://git.example.com/org/app.git", "gitSecretName": "team-a-app"}
    )

    assert source_url(run) == "https://git.example.com/org/app.git"


def test_gerrit_security_pipeline_clones_the_url_param(rendered):
    pipeline = rendered["pipeline"]["gerrit-security-scan"]["spec"]

    (fetch,) = [t for t in pipeline["tasks"] if t["name"] == "fetch-repository"]
    assert "git-source-url" in [p["name"] for p in pipeline["params"]]
    assert {"name": "url", "value": "$(params.git-source-url)"} in fetch["params"]


def test_gerrit_autotests_sample_url_is_https(rendered):
    run = pipeline_run(rendered["triggertemplate"]["gerrit-run-autotests"], {"gitSecretName": "team-a-app"})

    # The portal replaces a URL that holds "<".
    assert source_url(run) == "https://<gerrit-host>/autotests.git"


def test_github_autotests_sample_url_is_https(rendered):
    run = pipeline_run(rendered["triggertemplate"]["github-run-autotests"], {"gitSecretName": "team-a-app"})

    assert source_url(run) == "https://github.com/<org-or-account-name>/autotests.git"


def test_gitlab_autotests_sample_url_is_https(rendered):
    run = pipeline_run(rendered["triggertemplate"]["gitlab-run-autotests"], {"gitSecretName": "team-a-app"})

    assert source_url(run) == "https://gitlab.com/<org-or-account-name>/autotests.git"


def test_trigger_resources_have_no_fixed_secret_name(rendered):
    fixed = [
        f"{kind}/{name}"
        for kind in ("trigger", "triggerbinding", "triggertemplate")
        for name, resource in rendered[kind].items()
        if re.search(r"\bci-(github|gitlab|bitbucket|gerrit)\b|gerrit-ciuser", json.dumps(resource))
    ]

    assert fixed == []


def test_gerrit_trigger_resources_have_no_ssh_address(rendered):
    fixed = [
        f"{kind}/{name}"
        for kind in ("trigger", "triggerbinding", "triggertemplate")
        for name, resource in rendered[kind].items()
        if name.startswith("gerrit-") and "ssh://" in json.dumps(resource)
    ]

    assert fixed == []


def test_one_trigger_set_serves_several_git_servers(rendered):
    several = helm_template(
        ALL_PROVIDERS
        + """
gitServers:
  team-a:
    gitProvider: github
    host: github.com
    secretRef:
      name: team-a-app
    webhook:
      skipWebhookSSLVerification: false
    eventListener:
      enabled: false
      ingress:
        enabled: false
    quickLink:
      enabled: false
  team-b:
    gitProvider: github
    host: github.com
    secretRef:
      name: team-b-app
    webhook:
      skipWebhookSSLVerification: false
    eventListener:
      enabled: false
      ingress:
        enabled: false
    quickLink:
      enabled: false
"""
    )

    for kind in ("trigger", "triggerbinding", "triggertemplate"):
        assert several[kind] == rendered[kind], kind


def test_github_owners_check_names_its_secret():
    r = helm_template(
        ALL_PROVIDERS
        + """
githubOwners:
  enabled: true
  checkType: orgMembers
  secretName: team-a-app
"""
    )

    assert stock_params(r["trigger"]["github-review"]) == {
        "secretRef": {"secretName": "team-a-app", "secretKey": "secretString"},
        "eventTypes": EVENT_TYPES["github-review"],
        "githubOwners": {
            "enabled": True,
            "personalAccessToken": {"secretName": "team-a-app", "secretKey": "token"},
            "checkType": "orgMembers",
        },
    }
    assert stock_params(r["trigger"]["github-build"]) == {"eventTypes": EVENT_TYPES["github-build"]}


@pytest.mark.parametrize("secret_name", ["", '  secretName: ""', "  secretName: null"])
def test_github_owners_check_requires_the_secret_name(secret_name):
    with pytest.raises(CalledProcessError) as error:
        helm_template(ALL_PROVIDERS + "githubOwners:\n  enabled: true\n" + secret_name)

    assert "githubOwners.secretName is required" in error.value.stderr.decode()


TEMPLATE_LABEL_EXCEPTIONS = {"gerrit-helm-gitops-sys-build-semver": "gerrit-review-template"}


# The portal starts a Pipeline with the TriggerTemplate that the label names.
def test_pipelines_name_the_trigger_template_of_their_provider(rendered):
    label = "app.edp.epam.com/triggertemplate"
    wrong, checked = {}, set()

    for name, pipeline in rendered["pipeline"].items():
        labels = pipeline["metadata"].get("labels", {})
        kind = labels.get("app.edp.epam.com/pipelinetype")
        if kind not in ("build", "review"):
            continue
        provider = name.split("-")[0]
        checked.add((provider, kind))
        template = labels.get(label, "")
        if template != f"{provider}-{kind}-template":
            wrong[name] = template

    assert wrong == TEMPLATE_LABEL_EXCEPTIONS
    assert checked == {(p, k) for p in ALL_TEMPLATE_PROVIDERS for k in ("build", "review")}
    assert {f"{p}-{k}-template" for p, k in checked} <= rendered["triggertemplate"].keys()
