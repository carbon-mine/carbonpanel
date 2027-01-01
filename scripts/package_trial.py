# SPDX-License-Identifier: MPL-2.0
"""Temporary PR-only OSS-595 matrix. Revert after collecting the paired samples."""

import json
import os
from pathlib import Path
import subprocess
import sys

from scripts.race_matrix import race_matrix


# Three blocks, alternating order within a block to limit order bias. Rerun
# the entire workflow only: individual retries must reuse their original rows.
BLOCK = ((1, 1), (2, 1), (2, 2), (3, 1), (3, 2))
# The fourth block is reserved for replacing explained partial retries.
# Never count an incomplete attempt; stop after three complete paired blocks.
TRIALS = BLOCK + BLOCK[::-1] + BLOCK[2:] + BLOCK[:2] + BLOCK


def matrix(env):
    if (env.get('GITHUB_EVENT_NAME') != 'pull_request'
            or env.get('GITHUB_HEAD_REF') != 'ci/oss-595-package-experiment'
            or env.get('GITHUB_BASE_REF') != 'ci/oss-588-reviewed-base'):
        return race_matrix()
    attempt = int(env['GITHUB_RUN_ATTEMPT'])
    if not 1 <= attempt <= len(TRIALS):
        return race_matrix()
    count, parallel = TRIALS[attempt - 1]
    return [dict(row, trial=True, parallel=parallel) for row in race_matrix(packages=count)]


def tree_rss(root, snapshot):
    """Sum resident KiB for a single snapshot; shared pages count per process."""
    children, resident = {}, {}
    for line in snapshot.splitlines():
        pid, parent, rss = map(int, line.split())
        children.setdefault(parent, []).append(pid)
        resident[pid] = rss
    pending = [root]
    total = 0
    while pending:
        pid = pending.pop()
        total += resident.get(pid, 0)
        pending.extend(children.get(pid, ()))
    return total


def measure(destination, args):
    # This monitor's only child aside from the lane is the ps sampler. Use
    # the lane PID as root to exclude the monitor and sampler themselves.
    peak = 0
    with subprocess.Popen([sys.executable, 'scripts/race_ci.py', *args]) as child:
        while child.poll() is None:
            table = subprocess.check_output(['ps', '-eo', 'pid=,ppid=,rss='], text=True)
            peak = max(peak, tree_rss(child.pid, table))
            try:
                child.wait(timeout=0.5)
            except subprocess.TimeoutExpired:
                pass
        Path(destination).write_text(f'{peak}\n' if peak else 'unknown\n', encoding='ascii')
        return child.returncode


if __name__ == '__main__':
    if len(sys.argv) > 1:
        raise SystemExit(measure(sys.argv[1], sys.argv[2:]))
    print('race_matrix=' + json.dumps(matrix(os.environ)))
