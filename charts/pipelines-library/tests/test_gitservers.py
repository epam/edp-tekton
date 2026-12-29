from subprocess import CalledProcessError

import pytest

from .helpers import helm_template


def git_server_values(provider, fields=""):
    return f"""
global:
  dnsWildCard: "example.com"
  gitProviders:
    - {provider}
gitServers:
  my-server:
    gitProvider: {provider}
    host: git.example.com
{fields}
    webhook:
      skipWebhookSSLVerification: false
    eventListener:
      enabled: false
      ingress:
        enabled: false
    """


def git_server_spec(r):
    return r["gitserver"]["my-server"]["spec"]


PROVIDERS = [
    ("github", "GitHub"), ("gitlab", "GitLab"), ("gerrit", "Gerrit"), ("bitbucket", "Bitbucket"),
]


@pytest.mark.parametrize("ssh_fields", [
    "",
    "    nameSshKeySecret: null\n    gitUser: null\n    sshPort: null",
])
@pytest.mark.parametrize("provider", [provider for provider, _ in PROVIDERS])
def test_git_server_renders_only_the_secret_ref(provider, ssh_fields):
    fields = f"    secretRef:\n      name: my-app-secret\n{ssh_fields}"

    r = helm_template(
        git_server_values(provider, fields),
        show_only=["templates/resources/gitservers/gitserver.yaml"],
    )

    assert git_server_spec(r) == {
        "gitHost": "git.example.com",
        "gitProvider": provider,
        "httpsPort": 443,
        "secretRef": {"name": "my-app-secret"},
        "skipWebhookSSLVerification": False,
    }


UPGRADE_GUIDE = (
    "https://docs.kuberocketci.io/docs/operator-guide/upgrade/upgrade-krci-3.18"
)


@pytest.mark.parametrize(
    "fields",
    [
        "",
        "    secretRef:",
        "    secretRef: {}",
        "    secretRef:\n      key: token",
        '    secretRef:\n      name: ""',
    ],
)
@pytest.mark.parametrize("provider, title", PROVIDERS)
def test_git_server_without_secret_ref_fails_the_render(provider, title, fields):
    with pytest.raises(CalledProcessError) as error:
        helm_template(git_server_values(provider, fields))

    message = error.value.stderr.decode()
    assert f"my-server: a {title} GitServer requires secretRef.name" in message
    assert UPGRADE_GUIDE in message


def ssh_field_error(provider, fields):
    with pytest.raises(CalledProcessError) as error:
        helm_template(git_server_values(provider, fields))
    return error.value.stderr.decode()


@pytest.mark.parametrize("field", ["nameSshKeySecret: ci-git", "gitUser: git", "sshPort: 22"])
@pytest.mark.parametrize("provider, title", PROVIDERS)
def test_git_server_with_an_ssh_field_fails_the_render(provider, title, field):
    message = ssh_field_error(provider, f"    secretRef:\n      name: ci-git\n    {field}")

    assert (
        f"gitServers.my-server: SSH is not supported: remove {field.split(':')[0]}. "
        f"A {title} GitServer requires secretRef.name. See the upgrade guide: {UPGRADE_GUIDE}"
    ) in message


def test_ssh_git_server_error_names_each_field_to_remove():
    message = ssh_field_error(
        "gitlab", "    sshPort: 0\n    gitUser: git\n    nameSshKeySecret: ci-git"
    )

    assert "remove nameSshKeySecret, gitUser, sshPort." in message


def test_github_git_server_of_a_disabled_provider_does_not_fail_the_render():
    values = git_server_values("github").replace("    - github", "    - gitlab")

    assert "gitserver" not in helm_template(values)


ROLES = ["tekton-triggers-edp-interceptor", "tekton-reporter"]


def role_secret_names(r, role):
    rules = [rule for rule in r["role"][role]["rules"] if "secrets" in rule["resources"]]
    # A rule without names grants every secret of the namespace.
    assert all(rule.get("resourceNames") for rule in rules)
    return {name for rule in rules for name in rule["resourceNames"]}


@pytest.mark.parametrize("role", ROLES)
def test_role_lists_the_secret_of_a_git_server_entry(role):
    r = helm_template(git_server_values("bitbucket", "    secretRef:\n      name: my-app-secret"))

    assert "my-app-secret" in role_secret_names(r, role)


@pytest.mark.parametrize("role", ROLES)
def test_role_lists_the_extra_git_server_secret_names(role):
    values = """
global:
  dnsWildCard: "example.com"
  gitProviders:
    - github
extraGitServerSecretNames:
  - app-secret-one
  - ci-github
    """

    r = helm_template(values)

    assert {"app-secret-one", "ci-github"} <= role_secret_names(r, role)


def test_interceptor_extra_secret_names_stay_out_of_the_reporter_role():
    values = """
global:
  dnsWildCard: "example.com"
extraGitServerSecretNames:
  - shared-secret
interceptor:
  extraSecretNames:
    - interceptor-secret
    """

    r = helm_template(values)

    interceptor = role_secret_names(r, "tekton-triggers-edp-interceptor")
    assert {"shared-secret", "interceptor-secret"} <= interceptor
    assert "interceptor-secret" not in role_secret_names(r, "tekton-reporter")
