#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Compatibility entry point for scripts.mcp.test_mcp_real_binary."""

if __name__ == "__main__":
    import sys
    from pathlib import Path

    sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
    from scripts.mcp.test_mcp_real_binary import main

    raise SystemExit(main())
