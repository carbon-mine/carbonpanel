#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Select module image and launcher checks for an exact pull request comparison."""

import json
import os
from pathlib import Path

from .ci_scope import verified_pr_paths

MODULES = ("geyser", "status")
# Repository context copied by the two Dockerfiles. Container-stage copies do
# not add checkout inputs. Common controls below also force both rehearsals.
DOCKER_INPUTS = {
    "geyser": ("go.mod", "go.sum", "cmd/geyser/"),
    "status": ("go.mod", "go.sum", "cmd/status/", "gen/go/"),
}
SHARED = {
    ".dockerignore", ".github/workflows/build-inputs.yml", "toolchain-versions.json",
    "go.work", "go.work.sum", "scripts/__init__.py", "scripts/ci/__init__.py",
    # A move or deletion can report either side of the selector path change.
    "scripts/module_build_scope.py", "scripts/test_module_build_scope.py", "scripts/ci_scope.py",
    "scripts/ci/module_build_scope.py", "scripts/ci/test_module_build_scope.py", "scripts/ci/ci_scope.py",
}
# A move/deletion may be reported under either recipe path.
RECIPES = {
    module: tuple(f"{directory}/Dockerfile.{module}{suffix}"
                  for directory in ("docker", f"deploy/{module}") for suffix in ("", ".dockerignore"))
    for module in MODULES
}
# Shared checkout and toolchain controls keep the launcher even under a module directory.
LAUNCHER_SKIP_INPUTS = ("cmd/geyser/", "cmd/status/", *RECIPES["geyser"], *RECIPES["status"])


def matches(path, inputs):
    return any(path.startswith(item) if item.endswith("/") else path == item for item in inputs)


def scope_for_paths(paths):
    if not paths or any(
        not path or "\\" in path or any(piece in ("", ".", "..") for piece in path.split("/"))
        for path in paths
    ):
        return MODULES, False
    if any(path in SHARED or path.rsplit("/", 1)[-1] == ".gitattributes" for path in paths):
        return MODULES, False
    modules = tuple(
        module for module in MODULES
        if any(matches(path, DOCKER_INPUTS[module] + RECIPES[module]) or (
            module == "status"
            # The deleted side of the bindings move is a trigger, not a COPY source.
            and (matches(path, ("pkg/proto/", "proto/", "buf.yaml", "buf.gen.yaml", "buf.lock"))
                 or path.startswith("scripts/proto-generate"))
        ) for path in paths)
    )
    skip_launcher = all(matches(path, LAUNCHER_SKIP_INPUTS) for path in paths)
    return modules, skip_launcher


def select_scope(event, merge, base, head):
    if event != "pull_request":
        return MODULES, False
    return scope_for_paths(verified_pr_paths(merge, base, head))


if __name__ == "__main__":
    modules, skip_launcher = select_scope(
        os.environ.get("GITHUB_EVENT_NAME", ""),
        os.environ.get("GITHUB_SHA", ""),
        os.environ.get("PR_BASE_SHA", ""),
        os.environ.get("PR_HEAD_SHA", ""),
    )
    with Path(os.environ["GITHUB_OUTPUT"]).open("a", encoding="utf-8") as output:
        print("modules=" + json.dumps(modules, separators=(",", ":")), file=output)
        print("skip_launcher=" + json.dumps(skip_launcher), file=output)
