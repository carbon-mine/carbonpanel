#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Command-line entry point for scripts.website.changelog_browser_check."""
from pathlib import Path
import sys

if __name__ == "__main__":
    sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
    from scripts.website.changelog_browser_check import main

    raise SystemExit(main())
