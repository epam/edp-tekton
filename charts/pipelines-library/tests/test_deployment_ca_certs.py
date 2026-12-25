import pytest

from .helpers import helm_template

# Values key: Deployment name.
DEPLOYMENTS = {"interceptor": "tekton-interceptor", "reporter": "tekton-reporter"}

SYSTEM_AND_CUSTOM_CERTS = "/etc/ssl/certs:/etc/ssl/custom-certs"


def pod_spec(component, values=""):
    config = f"""
global:
  dnsWildCard: "example.com"
{component}:
  enabled: true
{values}
    """
    chart = helm_template(config, show_only=[f"templates/{component}/deployment.yaml"])
    return chart["deployment"][DEPLOYMENTS[component]]["spec"]["template"]["spec"]


def env(pod):
    return {e["name"]: e.get("value") for e in pod["containers"][0]["env"]}


@pytest.mark.parametrize("component", DEPLOYMENTS)
# `helm upgrade --reuse-values` keeps values that have no caCerts.
@pytest.mark.parametrize("values", ["", "  caCerts: null\n"])
def test_the_ca_is_off_by_default(component, values):
    pod = pod_spec(component, values)

    assert "volumes" not in pod
    assert "volumeMounts" not in pod["containers"][0]
    assert "SSL_CERT_DIR" not in env(pod)


@pytest.mark.parametrize("component", DEPLOYMENTS)
@pytest.mark.parametrize(
    "secret_value, secret_name",
    [
        ("", "custom-ca-certificates"),
        # Values that `helm upgrade --reuse-values` keeps have no secret.
        ("    secret: null\n", "custom-ca-certificates"),
        ("    secret: corp-ca\n", "corp-ca"),
    ],
)
def test_the_ca_secret_is_mounted_next_to_the_system_roots(component, secret_value, secret_name):
    pod = pod_spec(component, f"  caCerts:\n    enabled: true\n{secret_value}")

    assert pod["volumes"] == [{"name": "ca-certs", "secret": {"secretName": secret_name}}]
    assert pod["containers"][0]["volumeMounts"] == [
        {"name": "ca-certs", "mountPath": "/etc/ssl/custom-certs", "readOnly": True}
    ]
    assert env(pod)["SSL_CERT_DIR"] == SYSTEM_AND_CUSTOM_CERTS


@pytest.mark.parametrize("component", DEPLOYMENTS)
def test_the_ca_and_the_extra_volumes_are_both_rendered(component):
    pod = pod_spec(component, """
  caCerts:
    enabled: true
  extraVolumes:
    - name: extra
      emptyDir: {}
  extraVolumeMounts:
    - name: extra
      mountPath: /extra
""")

    assert [v["name"] for v in pod["volumes"]] == ["ca-certs", "extra"]
    assert [m["name"] for m in pod["containers"][0]["volumeMounts"]] == ["ca-certs", "extra"]


@pytest.mark.parametrize("component, other", [("interceptor", "reporter"), ("reporter", "interceptor")])
def test_the_value_of_one_deployment_does_not_change_the_other(component, other):
    pod = pod_spec(other, f"{component}:\n  caCerts:\n    enabled: true\n")

    assert "volumes" not in pod
    assert "SSL_CERT_DIR" not in env(pod)
