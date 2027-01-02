#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Stable packaging CLI for workflows that check out a pinned main revision."""

if __package__:
    from .demo.public_demo_artifact import main
else:
    from demo.public_demo_artifact import main


if __name__ == "__main__":
    raise SystemExit(main())
