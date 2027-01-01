#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Stable command for scripts.releases.historical_version_proposal."""
from pathlib import Path
import sys

if __name__ == "__main__":
    sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
    from scripts.releases.historical_version_proposal import cli

    cli()
