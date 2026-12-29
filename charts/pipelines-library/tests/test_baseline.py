from .helpers import helm_template


def test_required_resources():
    config = """
kaniko:
  roleArn: AWSIRSARoleKaniko
    """

    r = helm_template(config)

    assert "tekton" in r["serviceaccount"]
    assert "AWSIRSARoleKaniko" in r["serviceaccount"]["tekton"]["metadata"]["annotations"]["eks.amazonaws.com/role-arn"]

    assert "tekton-triggers-sa-ns" in r["serviceaccount"]

    assert "tekton-triggers-eventlistener-binding-ns" in r["rolebinding"]
    assert "ns" in r["rolebinding"]["tekton-triggers-eventlistener-binding-ns"]["metadata"]["namespace"]
    assert "ns" in r["rolebinding"]["tekton-triggers-eventlistener-binding-ns"]["subjects"][0]["namespace"]

    cluster_role = r["clusterrole"]["edp-tekton-eventlistener-ns"]
    assert cluster_role["rules"] == [
        {
            "apiGroups": ["triggers.tekton.dev"],
            "resources": ["clustertriggerbindings", "clusterinterceptors"],
            "verbs": ["get", "list", "watch"],
        }
    ]

    crb = r["clusterrolebinding"]["edp-tekton-eventlistener-ns"]
    assert crb["roleRef"]["name"] == "edp-tekton-eventlistener-ns"
    assert crb["subjects"][0]["name"] == "tekton-triggers-sa-ns"
    assert crb["subjects"][0]["namespace"] == "ns"

    assert not any("secrets" in rule.get("resources", []) for rule in cluster_role["rules"])


def test_ingress_for_gitlab_el():
    config = """
global:
  dnsWildCard: "example.com"
  gitProviders:
    - gitlab
gitServers:
  my-gitlab:
    gitProvider: gitlab
    url: https://gitlab.com
    secretRef:
      name: ci-gitlab
    quickLink:
      enabled: true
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

    el_Name = "event-listener-my-gitlab"
    r = helm_template(config)

    assert el_Name in r["ingress"]
    assert "el-my-gitlab-ns.example.com" in r["ingress"][el_Name]["spec"]["rules"][0]["host"]
    assert "el-edp-my-gitlab" in r["ingress"][el_Name]["spec"]["rules"][0]["http"]["paths"][0]["backend"]["service"]["name"]


def test_ingress_for_github_el():
    config = """
global:
  dnsWildCard: "example.com"
  gitProviders:
    - github
gitServers:
  my-github:
    gitProvider: github
    url: https://github.com
    secretRef:
      name: ci-github-app
    quickLink:
      enabled: true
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

    el_Name = "event-listener-my-github"
    r = helm_template(config)

    assert el_Name in r["ingress"]
    assert "el-my-github-ns.example.com" in r["ingress"][el_Name]["spec"]["rules"][0]["host"]
    assert "el-edp-my-github" in r["ingress"][el_Name]["spec"]["rules"][0]["http"]["paths"][0]["backend"]["service"]["name"]


def test_ingress_for_gerrit_el():
    config = """
global:
  dnsWildCard: "example.com"
  gitProviders:
    - gerrit
gitServers:
  my-gerrit:
    gitProvider: gerrit
    url: https://gerrit.com
    secretRef:
      name: ci-gerrit
    quickLink:
      enabled: true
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

    el_Name = "event-listener-my-gerrit"
    r = helm_template(config)

    assert el_Name in r["ingress"]
    assert "el-my-gerrit-ns.example.com" in r["ingress"][el_Name]["spec"]["rules"][0]["host"]
    assert "el-edp-my-gerrit" in r["ingress"][el_Name]["spec"]["rules"][0]["http"]["paths"][0]["backend"]["service"]["name"]


def test_pipeline_url_uses_cluster_name():
    config = """
global:
  gitProviders:
    - github
  dnsWildCard: "apps.example.com"
clusterName: "my-cluster"
    """

    r = helm_template(config)
    params = r["pipeline"]["github-maven-java17-app-build-default"]["spec"]["params"]
    param = next(p for p in params if p["name"] == "pipelineUrl")

    assert "krci-portal-ns.apps.example.com" in param["default"]
    assert "/c/my-cluster/" in param["default"]


def test_pipeline_url_falls_back_to_dns_wildcard_first_segment():
    config = """
global:
  gitProviders:
    - github
  dnsWildCard: "apps.example.com"
    """

    r = helm_template(config)
    params = r["pipeline"]["github-maven-java17-app-build-default"]["spec"]["params"]
    param = next(p for p in params if p["name"] == "pipelineUrl")

    assert "krci-portal-ns.apps.example.com" in param["default"]
    assert "/c/apps/" in param["default"]


def test_httproute_for_github_el():
    config = """
global:
  dnsWildCard: "example.com"
  gitProviders:
    - github
gitServers:
  my-github:
    gitProvider: github
    url: https://github.com
    secretRef:
      name: ci-github-app
    quickLink:
      enabled: true
    webhook:
      skipWebhookSSLVerification: false
    eventListener:
      enabled: true
      resources:
        requests:
          memory: "64Mi"
          cpu: "50m"
        limits:
          memory: "128Mi"
          cpu: "500m"
      nodeSelector: {}
      tolerations: []
      affinity: {}
      httproute:
        enabled: true
        annotations: {}
    """

    el_Name = "event-listener-my-github"
    r = helm_template(config)

    assert el_Name in r["httproute"]
    spec = r["httproute"][el_Name]["spec"]
    assert spec["parentRefs"][0]["name"] == "main-gateway"
    assert spec["parentRefs"][0]["namespace"] == "envoy-gateway-system"
    assert spec["hostnames"][0] == "el-my-github-ns.example.com"
    assert spec["rules"][0]["backendRefs"][0]["name"] == "el-edp-my-github"
    assert spec["rules"][0]["backendRefs"][0]["port"] == 8080


def test_httproute_for_gitlab_el():
    config = """
global:
  dnsWildCard: "example.com"
  gitProviders:
    - gitlab
gitServers:
  my-gitlab:
    gitProvider: gitlab
    url: https://gitlab.com
    secretRef:
      name: ci-gitlab
    quickLink:
      enabled: true
    webhook:
      skipWebhookSSLVerification: false
    eventListener:
      enabled: true
      resources:
        requests:
          memory: "64Mi"
          cpu: "50m"
        limits:
          memory: "128Mi"
          cpu: "500m"
      nodeSelector: {}
      tolerations: []
      affinity: {}
      httproute:
        enabled: true
        annotations: {}
    """

    el_Name = "event-listener-my-gitlab"
    r = helm_template(config)

    assert el_Name in r["httproute"]
    spec = r["httproute"][el_Name]["spec"]
    assert spec["parentRefs"][0]["name"] == "main-gateway"
    assert spec["parentRefs"][0]["namespace"] == "envoy-gateway-system"
    assert spec["hostnames"][0] == "el-my-gitlab-ns.example.com"
    assert spec["rules"][0]["backendRefs"][0]["name"] == "el-edp-my-gitlab"
    assert spec["rules"][0]["backendRefs"][0]["port"] == 8080


def test_httproute_for_gerrit_el():
    config = """
global:
  dnsWildCard: "example.com"
  gitProviders:
    - gerrit
gitServers:
  my-gerrit:
    gitProvider: gerrit
    url: https://gerrit.com
    secretRef:
      name: ci-gerrit
    quickLink:
      enabled: true
    webhook:
      skipWebhookSSLVerification: false
    eventListener:
      enabled: true
      resources:
        requests:
          memory: "64Mi"
          cpu: "50m"
        limits:
          memory: "128Mi"
          cpu: "500m"
      nodeSelector: {}
      tolerations: []
      affinity: {}
      httproute:
        enabled: true
        annotations: {}
    """

    el_Name = "event-listener-my-gerrit"
    r = helm_template(config)

    assert el_Name in r["httproute"]
    spec = r["httproute"][el_Name]["spec"]
    assert spec["parentRefs"][0]["name"] == "main-gateway"
    assert spec["parentRefs"][0]["namespace"] == "envoy-gateway-system"
    assert spec["hostnames"][0] == "el-my-gerrit-ns.example.com"
    assert spec["rules"][0]["backendRefs"][0]["name"] == "el-edp-my-gerrit"
    assert spec["rules"][0]["backendRefs"][0]["port"] == 8080


def test_httproute_disabled_by_default():
    # HTTPRoute is opt-in: with only the Ingress enabled, no HTTPRoute is rendered
    # and the existing Ingress keeps working (backward compatibility).
    config = """
global:
  dnsWildCard: "example.com"
  gitProviders:
    - github
gitServers:
  my-github:
    gitProvider: github
    url: https://github.com
    secretRef:
      name: ci-github-app
    quickLink:
      enabled: true
    webhook:
      skipWebhookSSLVerification: false
    eventListener:
      enabled: true
      resources:
        requests:
          memory: "64Mi"
          cpu: "50m"
        limits:
          memory: "128Mi"
          cpu: "500m"
      nodeSelector: {}
      tolerations: []
      affinity: {}
      ingress:
        enabled: true
        annotations: {}
        tls: []
    """

    r = helm_template(config)

    assert "httproute" not in r
    assert "event-listener-my-github" in r["ingress"]
