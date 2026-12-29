import fcntl
import functools
import hashlib
import os
import pathlib
import pickle
import re
import shutil
import yaml
from subprocess import PIPE, check_output

# The C loader is absent when PyYAML is built without libyaml.
LOADER = getattr(yaml, "CSafeLoader", yaml.SafeLoader)

DOCUMENT_START = re.compile(rb"^---\s*$", re.MULTILINE)

# Environment variable, set by conftest.py: a directory that all processes of one test run share.
RUN_DIR_ENV = "CHART_TESTS_RUN_DIR"


def run_dir():
    return pathlib.Path(os.environ[RUN_DIR_ENV])


def chart_dir():
    """The chart copy of this run. Give Helm this directory or a copy of it."""
    return run_dir() / "pipelines-library"


def copy_charts():
    charts = pathlib.Path("charts")
    shutil.copytree(
        charts / "pipelines-library", chart_dir(),
        ignore=shutil.ignore_patterns("tests", ".pytest_cache", "edp-tekton-common-library*"),
    )
    # The packaged common-library can be older than the working tree.
    shutil.copytree(charts / "common-library", chart_dir() / "charts" / "edp-tekton-common-library")


def kind_builder(helm_chart):
    results = {}
    for resource in helm_chart:
        if resource:
            kind = resource["kind"].lower()
            if kind not in results:
                results[kind] = {}
            results[kind][resource["metadata"]["name"]] = resource
    return results


def once_per_run(function):
    @functools.wraps(function)
    def once(*args):
        key = hashlib.sha256(repr((function.__name__, args)).encode()).hexdigest()
        path = run_dir() / key
        with open(f"{path}.lock", "w") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            if not path.exists():
                new = path.with_suffix(".new")
                new.write_bytes(pickle.dumps(function(*args)))
                new.replace(path)
        # A new copy for each call: a test can change it.
        return pickle.loads(path.read_bytes())

    return once


@once_per_run
def parse(document):
    return yaml.load(document, Loader=LOADER)


@once_per_run
def render(config, show_only):
    helm_cmd = ["helm", "template", "release-name", "-f", "-", str(chart_dir()), "--namespace=ns"]
    for template in show_only:
        helm_cmd += ["--show-only", template]
    output = check_output(helm_cmd, input=config.encode(), stderr=PIPE)

    return kind_builder(parse(document) for document in DOCUMENT_START.split(output))


def helm_template(config, show_only=()):
    return render(config, tuple(show_only))


def container_env(container):
    return {e["name"]: e.get("value") for e in container["env"]}
