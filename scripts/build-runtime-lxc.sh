#!/usr/bin/env bash
# SPDX-License-Identifier: MPL-2.0
# Stable offline build command for LXC rootfs consumers.
set -euo pipefail
ROOT="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
exec bash "$ROOT/deploy/node/lxc/build-runtime-lxc.sh" "$@"
