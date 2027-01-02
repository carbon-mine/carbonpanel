#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Fail when a path or line range cited by the OSS-406 matrix is stale.

The acceptance matrix is the durable coverage index, and its maintenance rules
say a cited path must move with the table. This lint makes that mechanical:
every backticked repo path in the matrix table and the prioritized backlog must
exist, and every cited line range must fall inside the file.
"""

import argparse
import os
from pathlib import Path
import re
import sys

DEFAULT_MATRIX = Path("docs") / "testing" / "oss-406-acceptance-matrix.md"
# Only the evidence-bearing sections are linted; the refresh log is prose.
SECTIONS = ("Matrix", "Prioritized recurring-test backlog")
TOKEN_RE = re.compile(r"`([^`\n]+)`")
# `path`, `path:12`, `path:12-34`, `path:12,34-56`.
CITE_RE = re.compile(
    r"^(?P<path>[^:\s]+?)(?::(?P<lines>\d+(?:-\d+)?(?:,\d+(?:-\d+)?)*))?$"
)
EXT_RE = re.compile(r"\.[A-Za-z][A-Za-z0-9]{0,7}$")
PRUNE_DIRS = {".git", "node_modules", "vendor", "build", "dist", ".svelte-kit"}


def _cited_tokens(text):
    """Yield (matrix line number, backticked token) from the linted sections."""
    in_section = False
    for number, line in enumerate(text.splitlines(), 1):
        if line.startswith("## "):
            title = line[3:].strip()
            in_section = any(title.startswith(name) for name in SECTIONS)
            continue
        if not in_section:
            continue
        for match in TOKEN_RE.finditer(line):
            yield number, match.group(1)


def _is_candidate(cited):
    """True for tokens shaped like repo paths, not issue keys, commands or ids."""
    if not cited or cited.startswith(("#", "http://", "https://")):
        return False
    return "/" in cited or bool(EXT_RE.search(cited))


def _walk_files(root):
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames[:] = sorted(name for name in dirnames if name not in PRUNE_DIRS)
        for name in sorted(filenames):
            yield Path(dirpath) / name


def _basename_index(root):
    index = {}
    for path in _walk_files(root):
        index.setdefault(path.name, []).append(path)
    return index


def _resolve(root, cited, index):
    """Return (resolved path, None) or (None, failure reason)."""
    direct = root / cited
    if direct.is_file():
        return direct, None
    if "/" not in cited:
        matches = index.get(cited, [])
        if len(matches) == 1:
            return matches[0], None
        if len(matches) > 1:
            rendered = ", ".join(str(path.relative_to(root)) for path in matches)
            return None, f"ambiguous bare filename (matches {rendered})"
    return None, "path does not exist"


def _line_problems(path, spec):
    total = len(path.read_text(encoding="utf-8", errors="replace").splitlines())
    problems = []
    for part in spec.split(","):
        start, _, end = part.partition("-")
        low = int(start)
        high = int(end) if end else low
        if low < 1 or high < low or high > total:
            problems.append(f"line range {part} is outside 1-{total}")
    return problems


def lint(root, matrix=DEFAULT_MATRIX):
    """Return (checked citation count, human-readable problems)."""
    root = Path(root).resolve()
    matrix_path = Path(matrix)
    if not matrix_path.is_absolute():
        matrix_path = root / matrix_path
    if not matrix_path.is_file():
        return 0, [f"{matrix}: matrix file not found"]

    relative = matrix_path.relative_to(root).as_posix()
    index = _basename_index(root)
    checked = 0
    problems = []
    for number, token in _cited_tokens(matrix_path.read_text(encoding="utf-8")):
        cite = CITE_RE.match(token)
        if not cite:
            continue
        cited = cite.group("path")
        if not _is_candidate(cited):
            continue
        checked += 1
        resolved, failure = _resolve(root, cited, index)
        if failure:
            problems.append(f"{relative}:{number}: `{token}`: {failure}")
            continue
        if cite.group("lines"):
            for detail in _line_problems(resolved, cite.group("lines")):
                problems.append(f"{relative}:{number}: `{token}`: {detail}")
    if not checked:
        problems.append(
            f"{relative}: no cited repo paths found; "
            "is the matrix or backlog section missing or renamed?"
        )
    return checked, problems


def check(root, matrix=DEFAULT_MATRIX):
    """Return a list of human-readable problems; an empty list means fresh."""
    return lint(root, matrix)[1]


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", type=Path, default=Path("."),
                        help="repository root (default: current directory)")
    parser.add_argument("--matrix", type=Path, default=DEFAULT_MATRIX,
                        help=f"matrix document (default: {DEFAULT_MATRIX.as_posix()})")
    args = parser.parse_args(argv)
    checked, problems = lint(args.root, args.matrix)
    if problems:
        print("acceptance matrix freshness check failed: "
              f"{len(problems)} stale citation(s)", file=sys.stderr)
        for problem in problems:
            print(f"  {problem}", file=sys.stderr)
        return 1
    print(f"acceptance matrix freshness check passed: "
          f"{checked} cited path(s) resolve")
    return 0


if __name__ == "__main__":
    sys.exit(main())
