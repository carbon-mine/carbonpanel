# SPDX-License-Identifier: MPL-2.0
"""Supported command for node VM boot qualification."""
import sys
from pathlib import Path

if __name__ == "__main__":
    sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
    from deploy.node.vm.node_vm_boot_qual import main

    raise SystemExit(main())
