# SPDX-License-Identifier: MPL-2.0
"""Preserve the published ``python3 -m scripts.public_demo_worker_rollout`` CLI."""

from .demo.public_demo_worker_rollout import main


if __name__ == "__main__":
    raise SystemExit(main())
