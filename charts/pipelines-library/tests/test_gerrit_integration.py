import json

import pytest

from .helpers import helm_template


def test_gerrit_is_disabled():
    config = """
global:
  gitProviders:
    - unsupported
    """

    r = helm_template(config)

    assert "eventlistener" not in r
    assert "triggerbinding" not in r
    assert "deploy" in r["pipeline"]
    assert "deploy-with-autotests" in r["pipeline"]
    assert "gitserver" not in r


def test_gerrit_is_enabled():
    config = """
global:
  gitProviders:
    - gerrit
gitServers:
  my-gerrit:
    gitProvider: gerrit
    host: gerrit.com
    secretRef:
      name: ci-gerrit
    quickLink:
      enabled: true
      host: gerrit-external.com
    webhook:
      skipWebhookSSLVerification: false
    eventListener:
      # -- Enable EventListener
      enabled: true
      # -- EventListener resources
      resources:
        requests:
          memory: "64Mi"
          cpu: "50m"
        limits:
          memory: "128Mi"
          cpu: "500m"
      # -- Node labels for EventListener pod assignment
      nodeSelector: {}
      # -- Tolerations for EventListener pod assignment
      tolerations: []
      # -- Affinity for EventListener pod assignment
      affinity: {}

      ingress:
        # -- Enable ingress controller resource
        enabled: true
        # -- Ingress annotations
        annotations: {}
        # -- Ingress TLS configuration
        tls: []
    """

    r = helm_template(config)

    gitserver = r["gitserver"]["my-gerrit"]["spec"]

    assert "gerrit.com" == gitserver["gitHost"]
    assert "gerrit" == gitserver["gitProvider"]
    assert 443 == gitserver["httpsPort"]
    assert {"name": "ci-gerrit"} == gitserver["secretRef"]

    guicklink = r["quicklink"]["my-gerrit"]["spec"]
    assert "default" == guicklink["type"]
    assert "https://gerrit-external.com" == guicklink["url"]


CONFIG = """
global:
  gitProviders:
    - gerrit
"""

PATCH_SET = {
    "GIT_SOURCE_URL": "$(params.git-source-url)",
    "CHANGE_NUMBER": "$(params.changeNumber)",
    "PATCHSET_NUMBER": "$(params.patchsetNumber)",
}


@pytest.fixture(scope="module")
def rendered():
    return helm_template(CONFIG)


def _reviews(pipeline, section):
    return {
        task["name"]: {
            "params": {p["name"]: p["value"] for p in task["params"]},
            "workspaces": task["workspaces"],
            "when": task.get("when"),
        }
        for task in pipeline["spec"].get(section, [])
        if task.get("taskRef", {}).get("name") == "gerrit-set-review"
    }


def _review(message, when=None, **params):
    return {
        "params": {**PATCH_SET, "MESSAGE": f"{message} $(params.pipelineUrl)", **params},
        "workspaces": [{"name": "git-creds", "workspace": "git-creds"}],
        "when": when and [{"input": "$(tasks.status)", "operator": "in", "values": [when]}],
    }


def test_review_pipelines_vote_on_the_patch_set(rendered):
    pipelines = [p for name, p in rendered["pipeline"].items()
                 if name.startswith("gerrit-") and name.endswith("-review")]
    assert pipelines

    for pipeline in pipelines:
        name = pipeline["metadata"]["name"]
        assert _reviews(pipeline, "tasks") == {
            "gerrit-notify": _review("Build Started", VERIFIED="0"),
        }, name
        assert _reviews(pipeline, "finally") == {
            "gerrit-vote-success": _review("Build Successful", "Succeeded", VERIFIED="+1"),
            "gerrit-vote-failure": _review("Build Failed", "Failed", VERIFIED="-1"),
        }, name


def test_start_message_of_a_build_is_best_effort(rendered):
    pipelines = [p for name, p in rendered["pipeline"].items()
                 if name.startswith("gerrit-") and "-build-" in name]
    assert pipelines

    for pipeline in pipelines:
        name = pipeline["metadata"]["name"]
        assert _reviews(pipeline, "tasks") == {
            "gerrit-notify": _review("Build Started", IGNORE_ERRORS="true"),
        }, name
        assert _reviews(pipeline, "finally") == {}, name


def test_chart_has_no_gerrit_ssh_parts(rendered):
    chart = json.dumps(rendered)

    ssh_parts = ("gerrit-ssh-cmd", "GERRIT_PORT", "tekton-openssh-client", "gerrit-ciuser-sshkey")

    assert [text for text in ssh_parts if text in chart] == []
