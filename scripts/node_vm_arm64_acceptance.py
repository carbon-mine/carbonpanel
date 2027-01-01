# SPDX-License-Identifier: MPL-2.0
"""Supported command for the node VM arm64 acceptance driver."""
import sys
from pathlib import Path

if __name__ == "__main__":
    sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
    from scripts.node.node_vm_arm64_acceptance import main

    raise SystemExit(main())
