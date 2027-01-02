#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Stable command for deploy.panel.ct.ct_release_draft_gate."""
from pathlib import Path
import sys

if __name__ == "__main__":
    sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
    from deploy.panel.ct.ct_release_draft_gate import main

    sys.exit(main())
