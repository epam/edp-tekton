import pytest
import yaml

from .helpers import helm_template

BASE = """
global:
  dnsWildCard: "example.com"
"""

DEFAULT = "ghcr.io/cyclonedx/cdxgen:v11.1.10@sha256:f600e2a51c8bf1f50cca8c8dd89e838daca62e2b94b7c6caf14595451f247e7c"
MIRROR = "123456789012.dkr.ecr.eu-central-1.amazonaws.com/cyclonedx/cdxgen:v11.1.10"

# task name -> param that carries the cdxgen image
TASKS = {"security": "BASE_IMAGE_CDXGEN", "cdxgen": "BASE_IMAGE"}


def param_default(task, name):
    return next(p["default"] for p in task["spec"]["params"] if p["name"] == name)


@pytest.mark.parametrize("task,param", sorted(TASKS.items()))
def test_default_image_is_unchanged(task, param):
    # Installs that set nothing must keep pulling the pinned ghcr.io image.
    tasks = helm_template(BASE)["task"]
    assert param_default(tasks[task], param) == DEFAULT


@pytest.mark.parametrize("task,param", sorted(TASKS.items()))
def test_override_repoints_task(task, param):
    config = BASE + f"\npipelines:\n  image:\n    cdxgen: {MIRROR}\n"
    tasks = helm_template(config)["task"]
    assert param_default(tasks[task], param) == MIRROR


def test_override_does_not_touch_other_images():
    # cdxgen has its own value; the shared registry must not move it, and
    # overriding it must not move the images that follow the shared registry.
    config = BASE + f"\npipelines:\n  image:\n    cdxgen: {MIRROR}\n"
    security = helm_template(config)["task"]["security"]
    assert param_default(security, "BASE_IMAGE_SEMGREP").startswith("docker.io/")

    config = BASE + "\npipelines:\n  image:\n    registry: registry.example.com\n"
    security = helm_template(config)["task"]["security"]
    assert param_default(security, "BASE_IMAGE_CDXGEN") == DEFAULT
    assert param_default(security, "BASE_IMAGE_SEMGREP").startswith("registry.example.com/")


def test_step_uses_the_param():
    security = helm_template(BASE)["task"]["security"]
    step = next(s for s in security["spec"]["steps"] if s["name"] == "cdxgen")
    assert step["image"] == "$(params.BASE_IMAGE_CDXGEN)"
