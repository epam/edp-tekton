"""A review compares the change with its target branch, so the clone has to hold that branch."""

import json

from .helpers import helm_template

CONFIG = """
global:
  gitProviders:
    - bitbucket
    - gerrit
    - github
    - gitlab
"""


def test_reviews_clone_with_the_target_branch_their_tasks_take():
    target_branch = {"name": "targetBranch", "value": "$(params.targetBranch)"}
    clones = {}
    for name, pipeline in helm_template(CONFIG)["pipeline"].items():
        labels = pipeline["metadata"].get("labels", {})
        if labels.get("app.edp.epam.com/pipelinetype") == "review":
            tasks = {t["taskRef"]["name"]: t for t in pipeline["spec"]["tasks"]}
            clone = tasks.pop("git-clone")
            if target_branch["value"] in json.dumps(tasks):
                clones[name] = clone

    assert clones
    assert [n for n, t in clones.items() if target_branch not in t["params"]] == []
