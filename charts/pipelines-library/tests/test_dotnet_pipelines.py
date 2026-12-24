import re
import xml.etree.ElementTree as ET

from .helpers import helm_template

ALL_PROVIDERS = """
global:
  gitProviders:
    - bitbucket
    - gerrit
    - github
    - gitlab
pipelines:
  deployableResources:
    cs:
      dotnet10.0: true
"""


def test_nuget_sources_allow_a_nexus_over_http():
    """The .NET SDK refuses an HTTP package source that does not allow it, and
    the Nexus inside the cluster answers over HTTP.
    """
    rendered = helm_template(ALL_PROVIDERS)
    nuget_config = rendered["configmap"]["custom-nuget-settings"]["data"]["nuget.config"]

    sources = ET.fromstring(nuget_config).findall("./packageSources/add")
    assert sources, "nuget.config has no package source, the test is vacuous"
    for source in sources:
        assert source.get("allowInsecureConnections") == "true", source.get("key")


def test_dotnet_pack_takes_the_configuration_of_the_build():
    """With --no-build the package is made from the output of the build task.
    `dotnet build` makes Debug and `dotnet pack` looks for Release unless told
    otherwise, so the pack command names the configuration of the build.
    """
    rendered = helm_template(ALL_PROVIDERS)

    build = rendered["task"]["edp-dotnet"]["spec"]["steps"][0]["script"]
    assert re.search(r"^\s*dotnet build$", build, re.MULTILINE), "the build is no longer the default Debug"

    packs = {
        name: param["value"]
        for name, pipeline in rendered["pipeline"].items()
        for task in pipeline["spec"]["tasks"]
        for param in task.get("params", [])
        if param["name"] == "EXTRA_COMMANDS" and "dotnet pack" in param["value"]
    }
    assert packs, "no pipeline packs a project, the test is vacuous"
    for name, script in packs.items():
        assert " -c Debug " in script, name


def test_dotnet_pipelines_harbor_gerrit():
    config = """
global:
  gitProviders:
    - gerrit
pipelines:
  deployableResources:
    cs:
      dotnet10.0: true
    """

    ht = helm_template(config)

    buildtool = "dotnet"

    for framework in ['dotnet-10.0']:
        for cbtype in ['app', 'lib']:

            review = f"gerrit-{buildtool}-{framework}-{cbtype}-review"
            build_default = f"gerrit-{buildtool}-{framework}-{cbtype}-build-default"
            build_edp = f"gerrit-{buildtool}-{framework}-{cbtype}-build-semver"

            assert review in ht["pipeline"]
            assert build_default in ht["pipeline"]
            assert build_edp in ht["pipeline"]

            r = ht["pipeline"][review]["spec"]["tasks"]
            if cbtype == "lib":
                assert "fetch-repository" in r[0]["name"]
                assert "gerrit-notify" in r[1]["name"]
                assert "init-values" in r[2]["name"]
                assert "get-cache" in r[3]["name"]
                assert "build" in r[4]["name"]
                assert "sonar" in r[5]["name"]
                assert "save-cache" in r[6]["name"]
            if cbtype == "app":
                assert "fetch-repository" in r[0]["name"]
                assert "gerrit-notify" in r[1]["name"]
                assert "init-values" in r[2]["name"]
                assert "helm-docs" in r[3]["name"]
                assert "get-cache" in r[4]["name"]
                assert "build" in r[5]["name"]
                assert "sonar" in r[6]["name"]
                assert "dotnet-publish" in r[7]["name"]
                assert "dockerfile-lint" in r[8]["name"]
                assert "dockerbuild-verify" in r[9]["name"]
                assert "helm-lint" in r[10]["name"]
                assert "save-cache" in r[11]["name"]

            assert "gerrit-vote-success" in ht["pipeline"][review]["spec"]["finally"][0]["name"]
            assert "gerrit-vote-failure" in ht["pipeline"][review]["spec"]["finally"][1]["name"]

            # build with default versioning
            bd = ht["pipeline"][build_default]["spec"]["tasks"]
            assert "fetch-repository" in bd[0]["name"]
            assert "gerrit-notify" in bd[1]["name"]
            assert "init-values" in bd[2]["name"]
            assert "get-version" in bd[3]["name"]
            assert f"get-version-dotnet-default" == bd[3]["taskRef"]["name"]
            assert "get-cache" in bd[4]["name"]
            assert "build" in bd[5]["name"]
            assert "sonar" in bd[6]["name"]
            assert "push" in bd[7]["name"]
            assert buildtool == bd[7]["taskRef"]["name"]
            if cbtype == "app":
                assert "dotnet-publish" in bd[8]["name"]
                assert "container-build" in bd[9]["name"]
                assert "save-cache" in bd[10]["name"]
                assert "git-tag" in bd[11]["name"]
                assert "update-cbis" in bd[12]["name"]
            if cbtype == "lib":
                assert "save-cache" in bd[8]["name"]
                assert "git-tag" in bd[9]["name"]

            # build with semver versioning
            bedp = ht["pipeline"][build_edp]["spec"]["tasks"]
            assert "fetch-repository" in bedp[0]["name"]
            assert "gerrit-notify" in bedp[1]["name"]
            assert "init-values" in bedp[2]["name"]
            assert "get-version" in bedp[3]["name"]
            assert "get-version-edp" == bedp[3]["taskRef"]["name"]
            assert "get-cache" in bedp[4]["taskRef"]["name"]
            assert "update-build-number" in bedp[5]["taskRef"]["name"]
            assert f"update-build-number-csharp" == bedp[5]["taskRef"]["name"]
            assert "build" in bedp[6]["name"]
            assert "sonar" in bedp[7]["name"]
            assert "push" in bedp[8]["name"]
            assert buildtool == bedp[8]["taskRef"]["name"]
            if cbtype == "app":
                assert "dotnet-publish" in bedp[9]["name"]
                assert "container-build" in bedp[10]["name"]
                assert "save-cache" in bedp[11]["name"]
                assert "git-tag" in bedp[12]["name"]
                assert "update-cbis" in bedp[13]["name"]
            if cbtype == "lib":
                assert "save-cache" in bedp[9]["name"]
                assert "git-tag" in bedp[10]["name"]
            assert "update-cbb" in ht["pipeline"][build_edp]["spec"]["finally"][0]["name"]


def test_dotnet_pipelines_harbor_gitlab():
    config = """
global:
  gitProviders:
    - gitlab
pipelines:
  deployableResources:
    cs:
      dotnet10.0: true
    """

    ht = helm_template(config)

    buildtool = "dotnet"

    for framework in ['dotnet-10.0']:
        for cbtype in ['app', 'lib']:

            review = f"gitlab-{buildtool}-{framework}-{cbtype}-review"
            build_default = f"gitlab-{buildtool}-{framework}-{cbtype}-build-default"
            build_edp = f"gitlab-{buildtool}-{framework}-{cbtype}-build-semver"

            assert review in ht["pipeline"]
            assert build_default in ht["pipeline"]
            assert build_edp in ht["pipeline"]

            r = ht["pipeline"][review]["spec"]["tasks"]
            if cbtype == "lib":
                assert "report-pipeline-start-to-gitlab" in r[0]["name"]
                assert "fetch-repository" in r[1]["name"]
                assert "init-values" in r[2]["name"]
                assert "get-cache" in r[3]["name"]
                assert "build" in r[4]["name"]
                assert "sonar" in r[5]["name"]
                assert "save-cache" in r[6]["name"]
            if cbtype == "app":
                assert "report-pipeline-start-to-gitlab" in r[0]["name"]
                assert "fetch-repository" in r[1]["name"]
                assert "init-values" in r[2]["name"]
                assert "helm-docs" in r[3]["name"]
                assert "get-cache" in r[4]["name"]
                assert "build" in r[5]["name"]
                assert "sonar" in r[6]["name"]
                assert "dotnet-publish" in r[7]["name"]
                assert "dockerfile-lint" in r[8]["name"]
                assert "dockerbuild-verify" in r[9]["name"]
                assert "helm-lint" in r[10]["name"]
                assert "save-cache" in r[11]["name"]

            assert "gitlab-report-pipeline-status" in ht["pipeline"][review]["spec"]["finally"][0]["name"]

            # build with default versioning
            bd = ht["pipeline"][build_default]["spec"]["tasks"]
            assert "fetch-repository" in bd[0]["name"]
            assert "report-pipeline-start-to-gitlab" in bd[1]["name"]
            assert "init-values" in bd[2]["name"]
            assert "get-version" in bd[3]["name"]
            assert f"get-version-dotnet-default" == bd[3]["taskRef"]["name"]
            assert "get-cache" in bd[4]["name"]
            assert "build" in bd[5]["name"]
            assert "sonar" in bd[6]["name"]
            assert "push" in bd[7]["name"]
            assert buildtool == bd[7]["taskRef"]["name"]
            if cbtype == "app":
                assert "dotnet-publish" in bd[8]["name"]
                assert "container-build" in bd[9]["name"]
                assert "save-cache" in bd[10]["name"]
                assert "git-tag" in bd[11]["name"]
                assert "update-cbis" in bd[12]["name"]
            if cbtype == "lib":
                assert "save-cache" in bd[8]["name"]
                assert "git-tag" in bd[9]["name"]
            assert "gitlab-report-pipeline-status" in ht["pipeline"][build_default]["spec"]["finally"][0]["name"]

            # build with semver versioning
            bedp = ht["pipeline"][build_edp]["spec"]["tasks"]
            assert "fetch-repository" in bedp[0]["name"]
            assert "report-pipeline-start-to-gitlab" in bedp[1]["name"]
            assert "init-values" in bedp[2]["name"]
            assert "get-version" in bedp[3]["name"]
            assert "get-version-edp" == bedp[3]["taskRef"]["name"]
            assert "get-cache" in bedp[4]["taskRef"]["name"]
            assert "update-build-number" in bedp[5]["taskRef"]["name"]
            assert f"update-build-number-csharp" == bedp[5]["taskRef"]["name"]
            assert "build" in bedp[6]["name"]
            assert "sonar" in bedp[7]["name"]
            assert "push" in bedp[8]["name"]
            assert buildtool == bedp[8]["taskRef"]["name"]
            if cbtype == "app":
                assert "dotnet-publish" in bedp[9]["name"]
                assert "container-build" in bedp[10]["name"]
                assert "save-cache" in bedp[11]["name"]
                assert "git-tag" in bedp[12]["name"]
                assert "update-cbis" in bedp[13]["name"]
            if cbtype == "lib":
                assert "save-cache" in bedp[9]["name"]
                assert "git-tag" in bedp[10]["name"]
            assert "update-cbb" in ht["pipeline"][build_edp]["spec"]["finally"][0]["name"]
            assert "gitlab-report-pipeline-status" in ht["pipeline"][build_edp]["spec"]["finally"][1]["name"]


def test_dotnet_pipelines_harbor_github():
    config = """
global:
  gitProviders:
    - github
pipelines:
  deployableResources:
    cs:
      dotnet10.0: true
    """

    ht = helm_template(config)

    buildtool = "dotnet"

    for framework in ['dotnet-10.0']:
        for cbtype in ['app', 'lib']:

            review = f"github-{buildtool}-{framework}-{cbtype}-review"
            build_default = f"github-{buildtool}-{framework}-{cbtype}-build-default"
            build_edp = f"github-{buildtool}-{framework}-{cbtype}-build-semver"

            assert review in ht["pipeline"]
            assert build_default in ht["pipeline"]
            assert build_edp in ht["pipeline"]

            r = ht["pipeline"][review]["spec"]["tasks"]
            if cbtype == "lib":
                assert "github-set-pending-status" in r[0]["name"]
                assert "fetch-repository" in r[1]["name"]
                assert "init-values" in r[2]["name"]
                assert "get-cache" in r[3]["name"]
                assert "build" in r[4]["name"]
                assert "sonar" in r[5]["name"]
                assert "save-cache" in r[6]["name"]
            if cbtype == "app":
                assert "github-set-pending-status" in r[0]["name"]
                assert "fetch-repository" in r[1]["name"]
                assert "init-values" in r[2]["name"]
                assert "helm-docs" in r[3]["name"]
                assert "get-cache" in r[4]["name"]
                assert "build" in r[5]["name"]
                assert "sonar" in r[6]["name"]
                assert "dotnet-publish" in r[7]["name"]
                assert "dockerfile-lint" in r[8]["name"]
                assert "dockerbuild-verify" in r[9]["name"]
                assert "helm-lint" in r[10]["name"]
                assert "save-cache" in r[11]["name"]

            assert "github-report-pipeline-status" in ht["pipeline"][review]["spec"]["finally"][0]["name"]

            # build with default versioning
            bd = ht["pipeline"][build_default]["spec"]["tasks"]
            assert "fetch-repository" in bd[0]["name"]
            assert "github-set-pending-status" in bd[1]["name"]
            assert "init-values" in bd[2]["name"]
            assert "get-version" in bd[3]["name"]
            assert f"get-version-dotnet-default" == bd[3]["taskRef"]["name"]
            assert "get-cache" in bd[4]["name"]
            assert "build" in bd[5]["name"]
            assert "sonar" in bd[6]["name"]
            assert "push" in bd[7]["name"]
            assert buildtool == bd[7]["taskRef"]["name"]
            if cbtype == "app":
                assert "dotnet-publish" in bd[8]["name"]
                assert "container-build" in bd[9]["name"]
                assert "save-cache" in bd[10]["name"]
                assert "git-tag" in bd[11]["name"]
                assert "update-cbis" in bd[12]["name"]
            if cbtype == "lib":
                assert "save-cache" in bd[8]["name"]
                assert "git-tag" in bd[9]["name"]
            assert "github-report-pipeline-status" in ht["pipeline"][build_default]["spec"]["finally"][0]["name"]

            # build with semver versioning
            bedp = ht["pipeline"][build_edp]["spec"]["tasks"]
            assert "fetch-repository" in bedp[0]["name"]
            assert "github-set-pending-status" in bedp[1]["name"]
            assert "init-values" in bedp[2]["name"]
            assert "get-version" in bedp[3]["name"]
            assert "get-version-edp" == bedp[3]["taskRef"]["name"]
            assert "get-cache" in bedp[4]["taskRef"]["name"]
            assert "update-build-number" in bedp[5]["taskRef"]["name"]
            assert f"update-build-number-csharp" == bedp[5]["taskRef"]["name"]
            assert "build" in bedp[6]["name"]
            assert "sonar" in bedp[7]["name"]
            assert "push" in bedp[8]["name"]
            assert buildtool == bedp[8]["taskRef"]["name"]
            if cbtype == "app":
                assert "dotnet-publish" in bedp[9]["name"]
                assert "container-build" in bedp[10]["name"]
                assert "save-cache" in bedp[11]["name"]
                assert "git-tag" in bedp[12]["name"]
                assert "update-cbis" in bedp[13]["name"]
            if cbtype == "lib":
                assert "save-cache" in bedp[9]["name"]
                assert "git-tag" in bedp[10]["name"]
            assert "update-cbb" in ht["pipeline"][build_edp]["spec"]["finally"][0]["name"]
            assert "github-report-pipeline-status" in ht["pipeline"][build_edp]["spec"]["finally"][1]["name"]

def test_dotnet_pipelines_harbor_bitbucket():
    config = """
global:
  gitProviders:
    - bitbucket
pipelines:
  deployableResources:
    cs:
      dotnet10.0: true
    """

    ht = helm_template(config)

    buildtool = "dotnet"

    for framework in ['dotnet-10.0']:
        for cbtype in ['app', 'lib']:

            review = f"bitbucket-{buildtool}-{framework}-{cbtype}-review"
            build_default = f"bitbucket-{buildtool}-{framework}-{cbtype}-build-default"
            build_edp = f"bitbucket-{buildtool}-{framework}-{cbtype}-build-semver"

            assert review in ht["pipeline"]
            assert build_default in ht["pipeline"]
            assert build_edp in ht["pipeline"]

            r = ht["pipeline"][review]["spec"]["tasks"]
            if cbtype == "lib":
                assert "bitbucket-set-pending-status" in r[0]["name"]
                assert "fetch-repository" in r[1]["name"]
                assert "init-values" in r[2]["name"]
                assert "get-cache" in r[3]["name"]
                assert "build" in r[4]["name"]
                assert "sonar" in r[5]["name"]
                assert "save-cache" in r[6]["name"]
            if cbtype == "app":
                assert "bitbucket-set-pending-status" in r[0]["name"]
                assert "fetch-repository" in r[1]["name"]
                assert "init-values" in r[2]["name"]
                assert "helm-docs" in r[3]["name"]
                assert "get-cache" in r[4]["name"]
                assert "build" in r[5]["name"]
                assert "sonar" in r[6]["name"]
                assert "dotnet-publish" in r[7]["name"]
                assert "dockerfile-lint" in r[8]["name"]
                assert "dockerbuild-verify" in r[9]["name"]
                assert "helm-lint" in r[10]["name"]
                assert "save-cache" in r[11]["name"]

            assert "bitbucket-report-pipeline-status" in ht["pipeline"][review]["spec"]["finally"][0]["name"]

            # build with default versioning
            bd = ht["pipeline"][build_default]["spec"]["tasks"]
            assert "fetch-repository" in bd[0]["name"]
            assert "bitbucket-set-pending-status" in bd[1]["name"]
            assert "init-values" in bd[2]["name"]
            assert "get-version" in bd[3]["name"]
            assert f"get-version-dotnet-default" == bd[3]["taskRef"]["name"]
            assert "get-cache" in bd[4]["name"]
            assert "build" in bd[5]["name"]
            assert "sonar" in bd[6]["name"]
            assert "push" in bd[7]["name"]
            assert buildtool == bd[7]["taskRef"]["name"]
            if cbtype == "app":
                assert "dotnet-publish" in bd[8]["name"]
                assert "container-build" in bd[9]["name"]
                assert "save-cache" in bd[10]["name"]
                assert "git-tag" in bd[11]["name"]
                assert "update-cbis" in bd[12]["name"]
            if cbtype == "lib":
                assert "save-cache" in bd[8]["name"]
                assert "git-tag" in bd[9]["name"]
            assert "bitbucket-report-pipeline-status" in ht["pipeline"][build_default]["spec"]["finally"][0]["name"]

            # build with semver versioning
            bedp = ht["pipeline"][build_edp]["spec"]["tasks"]
            assert "fetch-repository" in bedp[0]["name"]
            assert "bitbucket-set-pending-status" in bedp[1]["name"]
            assert "init-values" in bedp[2]["name"]
            assert "get-version" in bedp[3]["name"]
            assert "get-version-edp" == bedp[3]["taskRef"]["name"]
            assert "get-cache" in bedp[4]["taskRef"]["name"]
            assert "update-build-number" in bedp[5]["taskRef"]["name"]
            assert f"update-build-number-csharp" == bedp[5]["taskRef"]["name"]
            assert "build" in bedp[6]["name"]
            assert "sonar" in bedp[7]["name"]
            assert "push" in bedp[8]["name"]
            assert buildtool == bedp[8]["taskRef"]["name"]
            if cbtype == "app":
                assert "dotnet-publish" in bedp[9]["name"]
                assert "container-build" in bedp[10]["name"]
                assert "save-cache" in bedp[11]["name"]
                assert "git-tag" in bedp[12]["name"]
                assert "update-cbis" in bedp[13]["name"]
            if cbtype == "lib":
                assert "save-cache" in bedp[9]["name"]
                assert "git-tag" in bedp[10]["name"]
            assert "update-cbb" in ht["pipeline"][build_edp]["spec"]["finally"][0]["name"]
            assert "bitbucket-report-pipeline-status" in ht["pipeline"][build_edp]["spec"]["finally"][1]["name"]
