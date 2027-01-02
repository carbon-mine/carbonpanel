#!/usr/bin/env bash
# SPDX-License-Identifier: MPL-2.0
# Qualify the staged checkout, which may predate the deployment tree.
set -euo pipefail

product=${1:?staged product checkout required}
legacy="$product/docker/Dockerfile.release"
recipe="$product/deploy/release/Dockerfile.release"
if [[ -e "$legacy" || -L "$legacy" ]]; then
  if [[ -e "$product/deploy/release" || -L "$product/deploy/release" || -e "$product/deploy/panel/compose" ]]; then
    echo 'refusing a mixed staged release layout' >&2
    exit 1
  fi
  recipe=$legacy
fi
if [[ ! -f "$recipe" || -L "$recipe" || ! -s "$recipe" ]]; then
  echo "missing or invalid staged release recipe: $recipe" >&2
  exit 1
fi
printf '%s\n' "$recipe"
