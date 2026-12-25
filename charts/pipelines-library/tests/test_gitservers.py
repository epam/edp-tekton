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


def test_git_server_with_secret_ref_renders_it_without_ssh_fields():
    fields = """
    secretRef:
      name: my-app-secret
    gitUser: ci-user
    sshPort: 30022
    nameSshKeySecret: ssh-secret
    """

    spec = git_server_spec(helm_template(git_server_values("github", fields)))

    assert spec["secretRef"] == {"name": "my-app-secret"}
    assert "nameSshKeySecret" not in spec
    assert "sshPort" not in spec
    assert "gitUser" not in spec


def test_gerrit_git_server_with_secret_ref_renders():
    fields = "    secretRef:\n      name: ci-gerrit"

    spec = git_server_spec(helm_template(git_server_values("gerrit", fields)))

    assert spec == {
        "gitHost": "git.example.com",
        "gitProvider": "gerrit",
        "httpsPort": 443,
        "secretRef": {"name": "ci-gerrit"},
        "skipWebhookSSLVerification": False,
    }


def test_git_server_without_secret_ref_keeps_the_ssh_fields():
    fields = """
    nameSshKeySecret: my-ssh-secret
    gitUser: ci-user
    sshPort: 30022
    """

    spec = git_server_spec(helm_template(git_server_values("bitbucket", fields)))

    assert spec["nameSshKeySecret"] == "my-ssh-secret"
    assert spec["gitUser"] == "ci-user"
    assert spec["sshPort"] == 30022
    assert "secretRef" not in spec


UPGRADE_GUIDE = (
    "https://docs.kuberocketci.io/docs/operator-guide/upgrade/upgrade-krci-3.18"
)


@pytest.mark.parametrize(
    "fields",
    [
        "",
        "    nameSshKeySecret: my-ssh-secret",
        "    secretRef:",
        "    secretRef: {}",
        "    secretRef:\n      key: token",
        '    secretRef:\n      name: ""',
    ],
)
@pytest.mark.parametrize("provider, title", [("github", "GitHub"), ("gitlab", "GitLab"), ("gerrit", "Gerrit")])
def test_git_server_without_secret_ref_fails_the_render(provider, title, fields):
    with pytest.raises(CalledProcessError) as error:
        helm_template(git_server_values(provider, fields))

    message = error.value.stderr.decode()
    assert f"my-server: a {title} GitServer requires secretRef.name" in message
    assert UPGRADE_GUIDE in message


def test_gitlab_git_server_with_both_secret_fields_fails_the_render():
    fields = """
    secretRef:
      name: ci-gitlab
    nameSshKeySecret: ci-gitlab
    """

    with pytest.raises(CalledProcessError) as error:
        helm_template(git_server_values("gitlab", fields))

    assert (
        "gitServers.my-server: exactly one of secretRef and nameSshKeySecret must be set: "
        "remove nameSshKeySecret"
    ) in error.value.stderr.decode()


def test_gitlab_git_server_with_a_nulled_ssh_secret_renders():
    fields = """
    secretRef:
      name: ci-gitlab
    nameSshKeySecret: null
    """

    spec = git_server_spec(helm_template(git_server_values("gitlab", fields)))

    assert spec == {
        "gitHost": "git.example.com",
        "gitProvider": "gitlab",
        "httpsPort": 443,
        "secretRef": {"name": "ci-gitlab"},
        "skipWebhookSSLVerification": False,
    }


def test_bitbucket_git_server_with_secret_ref_fails_the_render():
    fields = "    secretRef:\n      name: my-app-secret"

    with pytest.raises(CalledProcessError) as error:
        helm_template(git_server_values("bitbucket", fields))

    message = error.value.stderr.decode()
    assert "my-server" in message
    assert "secretRef is not supported with gitProvider bitbucket" in message


def test_bitbucket_git_server_with_the_ssh_secret_renders():
    fields = "    nameSshKeySecret: my-ssh-secret"

    spec = git_server_spec(helm_template(git_server_values("bitbucket", fields)))

    assert spec["nameSshKeySecret"] == "my-ssh-secret"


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
@pytest.mark.parametrize(
    "provider, fields, secret",
    [
        ("gitlab", "    secretRef:\n      name: my-app-secret", "my-app-secret"),
        ("bitbucket", "    nameSshKeySecret: my-ssh-secret", "my-ssh-secret"),
    ],
)
def test_role_lists_the_secret_of_a_git_server_entry(role, provider, fields, secret):
    r = helm_template(git_server_values(provider, fields))

    assert secret in role_secret_names(r, role)


@pytest.mark.parametrize("role", ROLES)
def test_role_ignores_the_ssh_secret_of_an_entry_with_secret_ref(role):
    fields = """
    secretRef:
      name: my-app-secret
    nameSshKeySecret: unused-secret
    """

    r = helm_template(git_server_values("github", fields))

    assert "unused-secret" not in role_secret_names(r, role)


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
