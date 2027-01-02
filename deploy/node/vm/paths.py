# SPDX-License-Identifier: MPL-2.0
"""Source checkout paths shared by the VM commands."""
from pathlib import Path

ROOT = Path(__file__).resolve().parents[3]


def vm_dir(root):
    """Read pre-deploy source trees via --root, never fill gaps in a new layout."""
    root = Path(root)
    if not (root / "deploy").exists() and (root / "packaging/node-vm").is_dir():
        return root / "packaging/node-vm"
    return root / "deploy/node/vm"
