#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
"""Release workflows use this path across pinned source revisions."""

if __package__:
    from .ci.go_mod_download import download
else:
    from ci.go_mod_download import download


if __name__ == "__main__":
    raise SystemExit(download())
