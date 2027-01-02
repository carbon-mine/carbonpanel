#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Supported acceptance matrix freshness command."""

if __package__:
    from .ci.check_acceptance_matrix import main
else:
    from ci.check_acceptance_matrix import main


if __name__ == "__main__":
    raise SystemExit(main())
