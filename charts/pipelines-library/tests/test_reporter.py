from .helpers import helm_template


def test_reporter_enabled_by_default():
    config = """
global:
  dnsWildCard: "example.com"
    """

    r = helm_template(config)

    assert "tekton-reporter" in r["deployment"]
    assert "tekton-reporter" in r["serviceaccount"]
    assert "tekton-reporter" in r["role"]
    assert "tekton-reporter" in r["rolebinding"]

    deployment = r["deployment"]["tekton-reporter"]
    container = deployment["spec"]["template"]["spec"]["containers"][0]

    assert container["command"] == ["/edpreporter"]
    assert container["image"].startswith("epamedp/edp-tekton:")

    env = {e["name"]: e.get("value") for e in container["env"]}
    assert env["REPORTER_TAIL_LINES"] == "100"
    assert env["REPORTER_LOGS_ENABLED"] == "false"
    assert env["REPORTER_COMMENT_STRATEGY"] == "update"
    assert env["PORTAL_BASE_URL"] == "https://krci-portal-ns.example.com/c/example/cicd/pipelineruns"

    assert deployment["spec"]["template"]["spec"]["serviceAccountName"] == "tekton-reporter"


def test_reporter_disabled():
    config = """
global:
  dnsWildCard: "example.com"
reporter:
  enabled: false
    """

    r = helm_template(config)

    assert "tekton-reporter" not in r.get("deployment", {})
    assert "tekton-reporter" not in r.get("serviceaccount", {})
    assert "tekton-reporter" not in r.get("role", {})
    assert "tekton-reporter" not in r.get("rolebinding", {})


def test_reporter_custom_configuration():
    config = """
global:
  dnsWildCard: "example.com"
clusterName: "prod-cluster"
image:
  repository: custom/reporter
  tag: 1.2.3
reporter:
  tailLines: 50
  commentStrategy: new
    """

    r = helm_template(config)

    container = r["deployment"]["tekton-reporter"]["spec"]["template"]["spec"]["containers"][0]

    assert container["image"] == "custom/reporter:1.2.3"

    env = {e["name"]: e.get("value") for e in container["env"]}
    assert env["REPORTER_TAIL_LINES"] == "50"
    assert env["REPORTER_COMMENT_STRATEGY"] == "new"
    assert env["PORTAL_BASE_URL"] == "https://krci-portal-ns.example.com/c/prod-cluster/cicd/pipelineruns"


def test_reporter_recreate_comment_strategy():
    config = """
global:
  dnsWildCard: "example.com"
reporter:
  commentStrategy: recreate
    """

    r = helm_template(config)

    container = r["deployment"]["tekton-reporter"]["spec"]["template"]["spec"]["containers"][0]

    env = {e["name"]: e.get("value") for e in container["env"]}
    assert env["REPORTER_COMMENT_STRATEGY"] == "recreate"


def test_reporter_custom_portal_host():
    config = """
global:
  dnsWildCard: "example.com"
portalHost: "portal.example.com"
    """

    r = helm_template(config)

    container = r["deployment"]["tekton-reporter"]["spec"]["template"]["spec"]["containers"][0]
    env = {e["name"]: e.get("value") for e in container["env"]}
    assert env["PORTAL_BASE_URL"] == "https://portal.example.com/c/example/cicd/pipelineruns"


def test_reporter_extra_volumes():
    config = """
global:
  dnsWildCard: "example.com"
reporter:
  extraVolumes:
    - name: git-ca
      configMap:
        name: git-ca
  extraVolumeMounts:
    - name: git-ca
      mountPath: /etc/ssl/certs/git-ca.crt
      subPath: ca.crt
      readOnly: true
    """

    r = helm_template(config)

    pod = r["deployment"]["tekton-reporter"]["spec"]["template"]["spec"]
    assert pod["volumes"][0]["configMap"]["name"] == "git-ca"

    mounts = pod["containers"][0]["volumeMounts"]
    assert mounts[0]["mountPath"] == "/etc/ssl/certs/git-ca.crt"
    assert mounts[0]["readOnly"] is True


def test_reporter_rbac_rules():
    config = """
global:
  dnsWildCard: "example.com"
    """

    r = helm_template(config)

    rules = r["role"]["tekton-reporter"]["rules"]
    by_resource = {}
    for rule in rules:
        for resource in rule["resources"]:
            by_resource[resource] = sorted(rule["verbs"])

    assert by_resource["pipelineruns"] == ["get", "list", "patch", "watch"]
    # Everything but the cached PipelineRun watch is a named read through an
    # uncached reader, so get alone is enough.
    assert by_resource["taskruns"] == ["get"]
    assert by_resource["secrets"] == ["get"]
    assert by_resource["codebases"] == ["get"]
    assert by_resource["gitservers"] == ["get"]
    assert "leases" in by_resource
    # Plain reads return status inline; subresource grants would be standing
    # access nothing exercises.
    assert "codebases/status" not in by_resource
    assert "codebases/finalizers" not in by_resource

    # The pods/log grant exists only when logsReporting is enabled.
    assert "pods/log" not in by_resource

    # Log fetching uses only the pods/log subresource; a grant on pods itself
    # would be standing access nothing reads.
    assert "pods" not in by_resource

    binding = r["rolebinding"]["tekton-reporter"]
    assert binding["roleRef"]["name"] == "tekton-reporter"
    assert binding["subjects"][0]["name"] == "tekton-reporter"


def test_gitserver_annotations_passthrough():
    # The reporter honors the app.edp.epam.com/reporter-logs annotation on a
    # GitServer; the chart must let values declare it (and any other
    # annotation) on GitServers it manages.
    config = """
global:
  dnsWildCard: "example.com"
  gitProviders:
    - github
gitServers:
  my-github:
    gitProvider: github
    host: github.com
    secretRef:
      name: ci-github-app
    annotations:
      app.edp.epam.com/reporter-logs: "false"
    webhook:
      skipWebhookSSLVerification: false
    eventListener:
      enabled: false
      ingress:
        enabled: false
    """

    r = helm_template(config)

    gitserver = r["gitserver"]["my-github"]
    assert gitserver["metadata"]["annotations"] == {
        "app.edp.epam.com/reporter-logs": "false"
    }


def test_gitserver_without_annotations_renders_none():
    config = """
global:
  dnsWildCard: "example.com"
  gitProviders:
    - github
gitServers:
  my-github:
    gitProvider: github
    host: github.com
    secretRef:
      name: ci-github-app
    webhook:
      skipWebhookSSLVerification: false
    eventListener:
      enabled: false
      ingress:
        enabled: false
    """

    r = helm_template(config)

    assert "annotations" not in r["gitserver"]["my-github"]["metadata"]


def test_reporter_logs_reporting_enabled():
    config = """
global:
  dnsWildCard: "example.com"
reporter:
  logsReporting: true
    """

    r = helm_template(config)

    container = r["deployment"]["tekton-reporter"]["spec"]["template"]["spec"]["containers"][0]
    env = {e["name"]: e.get("value") for e in container["env"]}
    assert env["REPORTER_LOGS_ENABLED"] == "true"

    rules = r["role"]["tekton-reporter"]["rules"]
    by_resource = {}
    for rule in rules:
        for resource in rule["resources"]:
            by_resource[resource] = sorted(rule["verbs"])
    assert by_resource["pods/log"] == ["get"]
    assert "pods" not in by_resource


def reporter_secret_rules(r):
    return [
        rule
        for rule in r["role"]["tekton-reporter"]["rules"]
        if "secrets" in rule["resources"]
    ]


def test_reporter_reads_only_named_secrets():
    config = """
global:
  dnsWildCard: "example.com"
    """

    r = helm_template(config)

    # Only the git server token it authenticates with: the reporter never reads
    # a pipeline's secrets, so nothing else belongs here.
    rules = reporter_secret_rules(r)
    assert len(rules) == 1
    assert rules[0]["resourceNames"] == [
        "ci-bitbucket",
        "ci-gerrit",
        "ci-github",
        "ci-gitlab",
        "gerrit-ciuser-sshkey",
    ]


def test_reporter_drops_secret_rule_when_no_names_are_known():
    config = """
global:
  dnsWildCard: "example.com"
  gitProviders: []
    """

    r = helm_template(config)

    assert reporter_secret_rules(r) == []
