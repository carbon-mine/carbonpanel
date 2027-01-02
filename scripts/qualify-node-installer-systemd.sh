#!/usr/bin/env bash
# SPDX-License-Identifier: MPL-2.0
exec bash "$(dirname "$0")/../deploy/node/installer/qualify-node-installer-systemd.sh" "$@"
