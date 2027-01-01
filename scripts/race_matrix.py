# SPDX-License-Identifier: MPL-2.0
"""Generate the PR race matrix without changing the lane arguments used by race_ci.py."""

import json


def race_matrix(packages=1, services=2):
    rows = []
    for prefix, total in (("packages", packages), ("services", services)):
        if type(total) is not int or total < 1:
            raise ValueError(f"{prefix} requires a positive lane count")
        for index in range(1, total + 1):
            # The original unpartitioned packages command has no numeric suffix.
            lane = prefix if prefix == "packages" and total == 1 else f"{prefix}-{index}"
            rows.append({"suite": prefix.title(), "lane": lane, "index": index, "total": total})
    return rows


if __name__ == "__main__":
    print("race_matrix=" + json.dumps(race_matrix()))
