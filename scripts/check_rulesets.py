#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Supported ruleset export and drift-check command."""

if __package__:
    from .ci.check_rulesets import main
else:
    from ci.check_rulesets import main


if __name__ == "__main__":
    raise SystemExit(main())
