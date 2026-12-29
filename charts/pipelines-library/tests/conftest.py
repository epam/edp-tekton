import os
import tempfile

import pytest

from .helpers import RUN_DIR_ENV, copy_charts


def pytest_configure(config):
    # An xdist worker inherits the variable from the process that starts the run.
    if hasattr(config, "workerinput") and RUN_DIR_ENV in os.environ:
        return
    directory = tempfile.TemporaryDirectory(prefix="chart-tests-", ignore_cleanup_errors=True)
    config.add_cleanup(directory.cleanup)
    environment = pytest.MonkeyPatch()
    config.add_cleanup(environment.undo)
    environment.setenv(RUN_DIR_ENV, directory.name)
    copy_charts()
