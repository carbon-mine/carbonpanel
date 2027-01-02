# SPDX-License-Identifier: MPL-2.0
"""Temporary PR-only OSS-597 matrix. Revert after collecting the paired samples."""

import json
import os

from scripts.race_matrix import race_matrix


# A: alternating halves, B: weighted halves, C: weighted thirds. Rerun the
# whole workflow; a partial retry must not select a new configuration mid-run.
TRIALS = "ABC" "CBA" "BAC" "ABC"


def matrix(env):
    if (env.get("GITHUB_EVENT_NAME") != "pull_request"
            or env.get("GITHUB_HEAD_REF") != "ci/oss-597-services-experiment"
            or env.get("GITHUB_BASE_REF") != "ci/oss-595-package-experiment"):
        return race_matrix()
    attempt = int(env["GITHUB_RUN_ATTEMPT"])
    if not 1 <= attempt <= len(TRIALS):
        return race_matrix()
    variant = TRIALS[attempt - 1]
    rows = race_matrix(packages=2, services=3 if variant == "C" else 2)
    for row in rows:
        args = row["lane"]
        if row["lane"].startswith("packages-"):
            args += " --count 2 --parallel 2"
        elif variant != "A":
            args = f"split services {row['index']} {row['total']}"
        row.update(trial=True, args=args)
    return rows


if __name__ == "__main__":
    print("race_matrix=" + json.dumps(matrix(os.environ)))
