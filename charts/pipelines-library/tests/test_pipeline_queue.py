from .helpers import helm_template

ALL_PROVIDERS = """
global:
  gitProviders:
    - gitlab
    - github
    - bitbucket
    - gerrit
"""


def get_edp_interceptor(trigger):
    for interceptor in trigger["spec"]["interceptors"]:
        if interceptor["ref"]["name"] == "edp":
            return interceptor
    raise AssertionError("edp interceptor not found")


def get_params(interceptor):
    return {p["name"]: p["value"] for p in interceptor.get("params", [])}


def get_pipelinerun(trigger_template):
    return trigger_template["spec"]["resourcetemplates"][0]


def test_queue_disabled_by_default():
    r = helm_template(ALL_PROVIDERS)

    for provider in ["gitlab", "github", "bitbucket", "gerrit"]:
        for kind in ["review", "build"]:
            edp = get_edp_interceptor(r["trigger"][f"{provider}-{kind}"])
            assert get_params(edp) == {"pipelineType": kind}, provider

        run = get_pipelinerun(r["triggertemplate"][f"{provider}-review-template"])
        assert "status" not in run["spec"], provider


def test_queue_param_injected_into_review_triggers():
    r = helm_template(
        ALL_PROVIDERS
        + """
pipelines:
  queue:
    enabled: true
    """
    )

    for provider in ["gitlab", "github", "bitbucket"]:
        edp = get_edp_interceptor(r["trigger"][f"{provider}-review"])
        assert get_params(edp) == {"pipelineType": "review", "queuedStatusReporting": True}, provider

        build = get_edp_interceptor(r["trigger"][f"{provider}-build"])
        assert get_params(build) == {"pipelineType": "build"}, provider

    # Gerrit review reporting is vote-based, the flag must not reach its trigger.
    gerrit = get_edp_interceptor(r["trigger"]["gerrit-review"])
    assert get_params(gerrit) == {"pipelineType": "review"}

    # queue.enabled alone is status reporting only: the run lifecycle stays as-is.
    for provider in ["gitlab", "github", "bitbucket", "gerrit"]:
        review = get_pipelinerun(r["triggertemplate"][f"{provider}-review-template"])
        assert "status" not in review["spec"], provider


def test_queue_creates_review_pipelineruns_pending():
    r = helm_template(
        ALL_PROVIDERS
        + """
pipelines:
  queue:
    pendingPipelineRun: true
    """
    )

    # All providers, Gerrit included: queueing is VCS-agnostic, only the
    # commit status reporting is not.
    for provider in ["gitlab", "github", "bitbucket", "gerrit"]:
        review = get_pipelinerun(r["triggertemplate"][f"{provider}-review-template"])
        assert review["spec"]["status"] == "PipelineRunPending", provider

        build = get_pipelinerun(r["triggertemplate"][f"{provider}-build-template"])
        assert "status" not in build["spec"], provider


def get_gitlab_review_start_state(r, pipeline_name):
    pipeline = r["pipeline"][pipeline_name]
    start = pipeline["spec"]["tasks"][0]
    assert start["name"] == "report-pipeline-start-to-gitlab", pipeline_name

    return {p["name"]: p["value"] for p in start["params"]}["STATE"]


def test_gitlab_review_start_status_always_running():
    # GitLab has a true `running` state, and it also avoids the pending -> pending
    # transition GitLab rejects when the queue interceptor has already posted a
    # pending/QUEUED status in the same context — so start tasks always post
    # `running`, with or without the queue.
    pipelines = ["gitlab-go-gin-app-review", "gitlab-helm-charts-lib-review"]

    for values in (
        """
global:
  gitProviders:
    - gitlab
    """,
        """
global:
  gitProviders:
    - gitlab
pipelines:
  queue:
    enabled: true
    """,
    ):
        rendered = helm_template(values)
        for pipeline_name in pipelines:
            assert get_gitlab_review_start_state(rendered, pipeline_name) == "running", pipeline_name


def test_queue_combines_with_cancel_in_progress():
    r = helm_template(
        """
global:
  gitProviders:
    - gitlab
    - gerrit
pipelines:
  cancelInProgress: true
  queue:
    enabled: true
    """
    )

    edp = get_edp_interceptor(r["trigger"]["gitlab-review"])
    assert get_params(edp) == {
        "pipelineType": "review",
        "cancelInProgress": True,
        "queuedStatusReporting": True,
    }

    gerrit = get_edp_interceptor(r["trigger"]["gerrit-review"])
    assert get_params(gerrit) == {"pipelineType": "review", "cancelInProgress": True}
