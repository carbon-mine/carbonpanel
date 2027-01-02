#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0

import os
from pathlib import Path
import shlex
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from . import module_build_scope as scope

ROOT = Path(__file__).resolve().parents[2]
BASE = "a" * 40
HEAD = "b" * 40
MERGE = "d" * 40


def workflow(name):
    import yaml
    path = ROOT / f".github/workflows/{name}.yml"
    return yaml.load(path.read_text(encoding="utf-8"), Loader=yaml.BaseLoader)


class ModuleBuildScopeTests(unittest.TestCase):
    def test_only_module_local_inputs_can_skip_the_launcher(self):
        for path, modules, skip_launcher in (
            ("cmd/geyser/main.go", ("geyser",), True),
            ("cmd/status/templates/index.tmpl", ("status",), True),
            ("gen/go/carbonpanel/v1/proxy.pb.go", ("status",), False),
            ("proto/carbonpanel/v1/proxy.proto", ("status",), False),
            ("deploy/geyser/Dockerfile.geyser.dockerignore", ("geyser",), True),
            ("deploy/status/Dockerfile.status", ("status",), True),
            ("web/vite.config.ts", (), False),
            ("future/unknown.txt", (), False),
            ("deploy/panel/Dockerfile.carbon-panel", (), False),
        ):
            with self.subTest(path=path):
                self.assertEqual(scope.scope_for_paths([path]), (modules, skip_launcher))
        self.assertEqual(scope.scope_for_paths([
            "cmd/geyser/main.go", "cmd/status/main.go",
        ]), (scope.MODULES, True))

    def test_binding_move_selects_status_and_launcher_on_either_side(self):
        triggers = workflow("build-inputs")["on"]
        moved = []
        for root in ("pkg/proto", "gen/go"):
            for event in ("pull_request", "push"):
                self.assertIn(f"{root}/**", triggers[event]["paths"])
            path = f"{root}/carbonpanel/v1/backup.pb.go"
            moved.append(path)
            self.assertEqual(scope.scope_for_paths([path]), (("status",), False))
        self.assertEqual(scope.scope_for_paths(moved), (("status",), False))
        for path in ("gen/gopher/main.go", "pkg/protocol/main.go", "internal/platform/files/file.go"):
            self.assertEqual(scope.scope_for_paths([path]), ((), False))

    def test_module_artifact_and_status_copy_use_current_bindings(self):
        self.assertEqual(scope.DOCKER_INPUTS["status"], ("go.mod", "go.sum", "cmd/status/", "gen/go/"))
        jobs = workflow("modules")["jobs"]
        for job, action in (("generate-proto", "upload"), ("build-modules", "download")):
            artifact, = [step["with"] for step in jobs[job]["steps"]
                         if step.get("uses", "").startswith(f"actions/{action}-artifact@")
                         and step["with"]["name"] == "proto-go"]
            self.assertEqual(artifact["path"], "gen/go")
            if action == "upload":
                self.assertEqual(artifact["if-no-files-found"], "error")

    def test_recipe_moves_preserve_module_selection_and_workflow_filters(self):
        triggers = workflow("build-inputs")["on"]
        for module in scope.MODULES:
            for suffix in ("", ".dockerignore"):
                moved = [f"{directory}/Dockerfile.{module}{suffix}" for directory in ("docker", f"deploy/{module}")]
                for path in moved:
                    for event in ("pull_request", "push"):
                        self.assertIn(path, triggers[event]["paths"])
                    self.assertEqual(scope.scope_for_paths([path]), ((module,), True))
                self.assertEqual(scope.scope_for_paths(moved), ((module,), True))
        for path in ("deploy/panel/Dockerfile.carbon-panel", "deploy/mcp/Dockerfile.mcp",
                     "deploy/release/Dockerfile.release", "deploy/status/README.md"):
            self.assertEqual(scope.scope_for_paths([path]), ((), False))

    def test_mock_recipe_triggers_mcp_not_browser_jobs(self):
        mock = "scripts/review/fixtures/mcp/Dockerfile.mcp-mock"
        for name in ("review-ownership", "modpacks-review", "showcase", "mcp-packaged-smoke", "toolchain-policy"):
            triggers = workflow(name)["on"]
            events = {"showcase": ("push",), "mcp-packaged-smoke": ("pull_request",)}
            for event in events.get(name, ("pull_request", "push")):
                paths = triggers[event]["paths"]
                if name in ("mcp-packaged-smoke", "toolchain-policy"):
                    self.assertIn(mock + "*", paths)
                else:
                    broad = "scripts/review/fixtures/**" if name == "showcase" else "scripts/review/**"
                    self.assertGreater(paths.index("!" + mock), paths.index(broad))

    def test_only_module_recipes_are_built_from_a_single_checkout_layout(self):
        steps = workflow("modules")["jobs"]["build-modules"]["steps"]
        build = next(step["run"] for step in steps if "docker buildx build" in step.get("run", ""))
        with tempfile.TemporaryDirectory() as directory:
            def rehearse():
                return subprocess.run([shutil.which("bash"), "-c", 'docker() { echo "CALL $*"; }\n'
                                       'MODULE_PUBLISH=false MODULE_VERSION=v1.2.3 DOCKER_HUB_PREFIX=local/\n' + build],
                                      cwd=directory, capture_output=True, text=True, check=False)

            def recipe(product, legacy=False):
                owner = "docker" if legacy else f"deploy/{product}"
                return Path(directory, owner, f"Dockerfile.{product}")

            for legacy in (True, False):
                for product in ("geyser", "status", "mcp", "release", "mcp-mock"):
                    path = recipe(product, legacy)
                    path.parent.mkdir(parents=True, exist_ok=True)
                    path.touch()
                result = rehearse()
                self.assertEqual(result.returncode, 0, result.stderr)
                calls = [line for line in result.stdout.splitlines() if line.startswith("CALL ")]
                self.assertEqual(calls, [
                    f"CALL buildx build --platform linux/amd64,linux/arm64 --file "
                    f"{recipe(name, legacy).relative_to(directory).as_posix()} --tag local/{name}:v1.2.3 ."
                    for name in ("geyser", "status")
                ])
                owners = ("docker",) if legacy else ("deploy", "deploy/geyser", "deploy/status")
                links = [Path(directory, owner) for owner in owners] + [recipe("status", legacy)]
                for link in links:
                    with self.subTest(link=link):
                        target = link.rename(link.with_name("linked"))
                        link.symlink_to(target.name, target_is_directory=target.is_dir())
                        result = rehearse()
                        link.unlink()
                        target.rename(link)
                        self.assertNotEqual(result.returncode, 0)
                        self.assertNotIn("CALL ", result.stdout)
                other = recipe("status", not legacy)
                other.parent.mkdir(parents=True, exist_ok=True)
                with self.subTest(dangling=other):
                    other.symlink_to("missing")
                    result = rehearse()
                    other.unlink()
                    self.assertNotEqual(result.returncode, 0)
                    self.assertNotIn("CALL ", result.stdout)
                other.touch()
                result = rehearse()
                self.assertNotEqual(result.returncode, 0)
                self.assertNotIn("CALL ", result.stdout)
                other.unlink()
                recipe("status", legacy).unlink()
                result = rehearse()
                self.assertNotEqual(result.returncode, 0)
                self.assertNotIn("CALL ", result.stdout)
                recipe("geyser", legacy).unlink()

    def test_panel_image_commands_keep_checkout_context_and_return_build_failures(self):
        with tempfile.TemporaryDirectory() as directory:
            docker = Path(directory, "docker")
            docker.write_text('#!/bin/sh\necho "CALL $*"\nexit 43\n', encoding="utf-8", newline="\n")
            docker.chmod(0o755)
            env = {**os.environ, "PATH": directory + os.pathsep + os.environ["PATH"],
                   "DOCKER_HUB_PASSWORD": "", "DOCKERHUB_TOKEN": "", "PUSH": "false",
                   "DOCKER_HUB_USERNAME": "fixture", "DOCKER_REGISTRY": "fixture"}
            for script, expected in (
                ("build", "build -t fixture/carbon-panel:sample -f deploy/panel/Dockerfile.carbon-panel ."),
                ("docker-cd", "build -f deploy/panel/Dockerfile.carbon-panel -t fixture/carbonpanel:sample ."),
            ):
                with self.subTest(script=script):
                    result = subprocess.run([shutil.which("bash"), f"scripts/{script}.sh", "sample"],
                                            cwd=ROOT, env=env, capture_output=True, text=True)
                    self.assertEqual(result.returncode, 43, result.stderr)
                    self.assertEqual(result.stdout.splitlines()[-1], "CALL " + expected)

    def test_shared_controls_require_both(self):
        for path in ("go.mod", "go.sum", ".dockerignore", ".gitattributes",
                     "cmd/status/.gitattributes", "toolchain-versions.json",
                     ".github/workflows/build-inputs.yml", "scripts/module_build_scope.py"):
            with self.subTest(path=path):
                self.assertEqual(scope.scope_for_paths([path]), (scope.MODULES, False))

    def test_selector_changes_trigger_both_images_and_the_launcher(self):
        triggers = workflow("build-inputs")["on"]
        for directory in ("scripts", "scripts/ci"):
            for file in ("__init__.py", "ci_scope.py", "module_build_scope.py", "test_module_build_scope.py"):
                path = f"{directory}/{file}"
                with self.subTest(path=path):
                    self.assertIn(path, triggers["pull_request"]["paths"])
                    self.assertIn(path, triggers["push"]["paths"])
                    self.assertEqual(scope.scope_for_paths([path]), (scope.MODULES, False))

    def test_docker_context_copy_inputs_match_the_guard(self):
        for module, expected in scope.DOCKER_INPUTS.items():
            sources = []
            recipe = ROOT / f"deploy/{module}/Dockerfile.{module}"
            for line in recipe.read_text(encoding="utf-8").splitlines():
                fields = shlex.split(line, comments=True)
                if not fields:
                    continue
                self.assertNotEqual(fields[0], "ADD", f"review context inputs for {recipe}")
                if fields[0] == "COPY" and not fields[1].startswith("--from="):
                    sources.extend(fields[1:-1])
            self.assertEqual(tuple(sources), expected, recipe)

    def test_exact_comparison_checks_every_changed_path(self):
        for other in ("scripts/dev.ts", "future/unknown.txt"):
            with self.subTest(other=other), patch.object(
                scope, "verified_pr_paths", return_value=["cmd/status/preflight.go", other],
            ) as lookup:
                self.assertEqual(
                    scope.select_scope("pull_request", MERGE, BASE, HEAD), (("status",), False),
                )
                lookup.assert_called_once_with(MERGE, BASE, HEAD)

    def test_ambiguous_or_empty_comparison_requires_both(self):
        for result in (None, [], [".."], ["cmd/status\\main.go"]):
            with self.subTest(result=result), patch.object(scope, "verified_pr_paths", return_value=result):
                self.assertEqual(
                    scope.select_scope("pull_request", MERGE, BASE, HEAD), (scope.MODULES, False),
                )

    def test_non_pr_does_not_inspect_paths(self):
        with patch.object(scope, "verified_pr_paths") as lookup:
            self.assertEqual(scope.select_scope("push", MERGE, BASE, HEAD), (scope.MODULES, False))
            lookup.assert_not_called()


if __name__ == "__main__":
    unittest.main()
