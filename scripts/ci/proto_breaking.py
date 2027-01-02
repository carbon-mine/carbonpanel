#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Run Buf FILE checks, accounting for the one OSS-616 Go import transition."""

import argparse
import json
from pathlib import Path
import re
import subprocess
import sys
import tempfile
from zipfile import ZipFile


# 7ba08086d:proto pins names, modes and bytes, not just the number of files.
# Remove the transition comparison once main carries the new bindings.
PRIOR_TREE = "e4052491f355058b689c6da6b1db3093727744fa"
OLD = "github.com/athNdev/carbon-panel/pkg/proto/carbonpanel/v1;carbonpanelv1"
NEW = "carbonmine.dev/panel/gen/go/carbonpanel/v1;carbonpanelv1"
OLD_LINE = f'option go_package = "{OLD}";'.encode()
NEW_LINE = f'option go_package = "{NEW}";'.encode()


def git_id(revision):
    return subprocess.check_output(
        ["git", "rev-parse", "--verify", "--end-of-options", revision], text=True
    ).strip()


def compare(buf, against):
    # Docker consumes Linux paths even when Python runs on Windows.
    result = subprocess.run([*buf, "breaking", "--against", Path(against).as_posix(), "--error-format=json"],
                            capture_output=True, encoding="utf-8")
    print(result.stdout, end="", flush=True)
    print(result.stderr, end="", file=sys.stderr)
    # Buf 1.50 prints findings on stdout and exits 100; neither a build
    # error nor an empty/partial invocation qualifies for normalization.
    if result.stderr or result.returncode != (100 if result.stdout else 0):
        raise ValueError(f"unexpected Buf output or exit status ({result.returncode})")
    return result.stdout


def check_findings(output, expected):
    for line in output.splitlines():
        finding = json.loads(line)
        if not isinstance(finding, dict) or not isinstance(finding.get("path"), str):
            raise ValueError("malformed Buf diagnostic")
        path = finding["path"].replace("\\", "/")
        number = expected.pop(path, None)
        if number is None or finding != {
            "path": finding["path"], "start_line": number, "end_line": number,
            "start_column": 1, "end_column": len(NEW_LINE) + 1,
            "type": "FILE_SAME_GO_PACKAGE",
            "message": f'File option "go_package" changed from "{OLD}" to "{NEW}".',
        }:
            raise ValueError(f"unexpected Buf diagnostic for {path}")
    if expected:
        raise ValueError("missing FILE_SAME_GO_PACKAGE diagnostics")


def normalize(base, normalized, files):
    # Include untracked and non-proto entries: Buf itself can ignore them.
    paths = [Path("proto"), *Path("proto").rglob("*")]
    entries = {"proto", "proto/carbonpanel", "proto/carbonpanel/v1", *files}
    if any(p.is_symlink() for p in paths) or {p.as_posix() for p in paths} != entries:
        raise ValueError("unexpected proto tree entries")
    expected = {}
    with ZipFile(normalized, "w") as target:
        for name in ("buf.yaml", "buf.lock"):
            source = base.read(name)
            # Dropping the stale optional module name does not change FILE policy.
            config = source.replace(b"    name: github.com/athNdev/carbon-panel\n", b"") if name == "buf.yaml" else source
            if Path(name).is_symlink() or Path(name).read_bytes() not in (source, config):
                raise ValueError(f"unexpected transition change to {name}")
            target.writestr(name, source)
        for name in files:
            source = base.read(name)
            lines = source.split(b"\n")
            if lines.count(OLD_LINE) != 1:
                raise ValueError(f"missing or duplicate old go_package in {name}")
            index = lines.index(OLD_LINE)
            lines[index] = NEW_LINE
            updated = b"\n".join(lines)
            path = Path(name)
            if not path.is_file() or path.stat().st_mode & 0o111 or path.read_bytes() != updated:
                raise ValueError(f"not the exact OSS-616 go_package change in {name}")
            expected[name] = index + 1
            target.writestr(name, updated)
    return expected


def check(base, buf):
    revision = git_id(f"{base}^{{commit}}")
    if not base.startswith("refs/") and revision != base:
        raise ValueError("queued base SHA is not a commit")
    print(f"Buf comparison base: {revision}", flush=True)
    # A relative archive is visible in the Makefile's Docker mount even for a
    # linked worktree whose Git object database lives outside that mount.
    with tempfile.TemporaryDirectory(dir=Path.cwd(), prefix=".buf-breaking-") as directory:
        raw = Path(directory).relative_to(Path.cwd()) / "base.zip"
        subprocess.run(["git", "-c", "core.autocrlf=false", "archive", "--format=zip", "-o", raw, revision,
                        "--", "proto", "buf.yaml", "buf.lock"], check=True)
        output = compare(buf, raw)
        if git_id(f"{revision}:proto") != PRIOR_TREE:
            if output:
                raise ValueError("Buf breaking changes")
            return
        with ZipFile(raw) as archive:
            files = [name for name in archive.namelist() if name.endswith(".proto")]
            if len(files) != 31:
                raise ValueError("incomplete prior proto tree")
            if not output and all(OLD_LINE in Path(name).read_bytes().splitlines() for name in files):
                return
            normalized = raw.with_name("normalized.zip")
            expected = normalize(archive, normalized, files)
            check_findings(output, expected)
        print("OSS-616: rechecking FILE against the 31 normalized Go options", flush=True)
        if compare(buf, normalized):
            raise ValueError("Buf breaking changes after normalization")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    group = parser.add_mutually_exclusive_group(required=True)
    group.add_argument("--base", choices=("refs/heads/main", "refs/remotes/origin/main"))
    group.add_argument("--base-sha")
    parser.add_argument("buf", nargs="*", default=["buf"])
    args = parser.parse_args()
    if args.base_sha is not None and not re.fullmatch(r"[0-9a-f]{40}", args.base_sha):
        parser.error("expected a full queued base SHA")
    if args.buf != ["buf"] and args.buf[:2] != ["docker", "run"]:
        parser.error("expected buf or the Makefile Docker runner")
    try:
        check(args.base or args.base_sha, args.buf)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        sys.exit(f"Proto breaking check failed: {error}")


if __name__ == "__main__":
    main()
