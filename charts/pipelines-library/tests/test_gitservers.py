from subprocess import CalledProcessError

import pytest

from .helpers import helm_template


def git_server_values(provider, fields="", address="url: https://git.example.com"):
    return f"""
global:
  dnsWildCard: "example.com"
  gitProviders:
    - {provider}
gitServers:
  my-server:
    gitProvider: {provider}
    {address}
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


@pytest.mark.parametrize("old_fields", [
    "",
    "    nameSshKeySecret: null\n    gitUser: null\n    sshPort: null\n    host: null\n    httpsPort: null",
])
@pytest.mark.parametrize("provider", [provider for provider, _ in PROVIDERS])
def test_git_server_renders_only_the_url_and_the_secret_ref(provider, old_fields):
    fields = f"    secretRef:\n      name: my-app-secret\n{old_fields}"

    r = helm_template(
        git_server_values(provider, fields, address="url: https://git.example.com:8443"),
        show_only=["templates/resources/gitservers/gitserver.yaml"],
    )

    assert git_server_spec(r) == {
        "url": "https://git.example.com:8443",
        "gitProvider": provider,
        "secretRef": {"name": "my-app-secret"},
        "skipWebhookSSLVerification": False,
    }


@pytest.mark.parametrize("quick_link, want", [
    ("", "https://git.example.com:8443"),
    ("\n      host: null", "https://git.example.com:8443"),
    ("\n      host: git-external.example.com", "https://git-external.example.com"),
])
def test_quick_link_follows_the_url_or_its_own_host(quick_link, want):
    fields = f"    secretRef:\n      name: ci-git\n    quickLink:\n      enabled: true{quick_link}"

    r = helm_template(git_server_values("gitlab", fields, address="url: https://git.example.com:8443"))

    assert r["quicklink"]["my-server"]["spec"]["url"] == want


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
    message = render_error(provider, fields)

    assert f"my-server: a {title} GitServer requires secretRef.name" in message
    assert UPGRADE_GUIDE in message


def render_error(*args, **kwargs):
    with pytest.raises(CalledProcessError) as error:
        helm_template(git_server_values(*args, **kwargs))
    return error.value.stderr.decode()


SECRET_REF = "    secretRef:\n      name: ci-git"
URL_REQUIRED = (
    "GitServer requires url, for example https://git.example.com or https://git.example.com:8443. "
    f"See the upgrade guide: {UPGRADE_GUIDE}"
)


@pytest.mark.parametrize("address", ["", "url:", 'url: ""'])
def test_git_server_without_a_url_fails_the_render(address):
    message = render_error("gitlab", SECRET_REF, address=address)

    assert f"gitServers.my-server: a GitLab {URL_REQUIRED}" in message


@pytest.mark.parametrize("url", ["", "url: https://git.example.com\n    "])
@pytest.mark.parametrize("fields, names", [
    ("host: git.example.com", "host"),
    ("httpsPort: 443", "httpsPort"),
    ("httpsPort: 8443\n    host: git.example.com", "host, httpsPort"),
])
def test_git_server_with_an_old_address_field_fails_the_render(url, fields, names):
    message = render_error("gitlab", SECRET_REF, address=url + fields)

    assert f"gitServers.my-server: url replaces host and httpsPort: remove {names}. A GitLab {URL_REQUIRED}" in message


@pytest.mark.parametrize("field", ["nameSshKeySecret: ci-git", "gitUser: git", "sshPort: 22"])
@pytest.mark.parametrize("provider, title", PROVIDERS)
def test_git_server_with_an_ssh_field_fails_the_render(provider, title, field):
    message = render_error(provider, f"{SECRET_REF}\n    {field}")

    assert (
        f"gitServers.my-server: SSH is not supported: remove {field.split(':')[0]}. "
        f"A {title} GitServer requires secretRef.name. See the upgrade guide: {UPGRADE_GUIDE}"
    ) in message


def test_ssh_git_server_error_names_each_field_to_remove():
    message = render_error(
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
