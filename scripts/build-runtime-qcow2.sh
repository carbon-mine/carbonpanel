#!/usr/bin/env bash
# SPDX-License-Identifier: MPL-2.0
# Supported command for the offline QCOW2 runtime plan.
set -euo pipefail
ROOT="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
exec bash "$ROOT/deploy/node/vm/build-runtime-qcow2.sh" "$@"
