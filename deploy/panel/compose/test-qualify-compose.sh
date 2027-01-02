#!/usr/bin/env bash
# SPDX-License-Identifier: MPL-2.0
# Offline: exercise the standalone bundle without a checkout or Docker daemon.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
unset COMPOSE_FILE
for layout in scripts deploy/panel/compose; do
  product="$work/${layout##*/} checkout"
  helpers="$product/$layout"
  mkdir -p "$helpers"
  cp "$root/docker-compose.yml" "$product/"
  cp "$root/$layout/"{compose-upgrade,compose-upgrade-rollback,snapshot-panel-db}.sh "$helpers/"
  preview=$(bash "$helpers/compose-upgrade.sh" --data-dir "$work/controller data")
  grep -Fx "Snapshot: bash $helpers/snapshot-panel-db.sh --data-dir $work/controller data" <<< "$preview"
  grep -Fx "Recreate: docker compose -f $product/docker-compose.yml up -d --pull always" <<< "$preview"
  grep -F 'Dry-run only' <<< "$preview"
done

stage="$work/staged product"
legacy="$stage/docker/Dockerfile.release"
current="$stage/deploy/release/Dockerfile.release"
select_recipe() { bash "$here/qualify-compose-dockerfile.sh" "$stage"; }
refuse() {
  if select_recipe; then
    echo "unexpectedly accepted $1" >&2
    exit 1
  fi
}
mkdir -p "$stage/docker"
refuse 'missing recipe'
printf 'FROM scratch\n' > "$legacy"
[[ $(select_recipe) == "$legacy" ]]
mkdir -p "$stage/deploy/release"
refuse 'incomplete move'
printf 'FROM scratch\n' > "$current"
refuse 'both recipes'
rm "$legacy"
[[ $(select_recipe) == "$current" ]]
: > "$current"
refuse 'empty recipe'

# Git Bash may copy directories instead of creating links. Linux CI must
# exercise real symlinks for each component beneath the staged checkout.
if [[ $OSTYPE == linux* ]]; then
  for parent in docker deploy deploy/release; do
    stage="$work/linked-${parent//\//-}"
    mkdir -p "$(dirname "$stage/$parent")" "$work/target"
    ln -s "$work/target" "$stage/$parent"
    case $parent in
      docker) path=docker ;;
      *) path=deploy/release ;;
    esac
    mkdir -p "$stage/$path"
    printf 'FROM scratch\n' > "$stage/$path/Dockerfile.release"
    refuse "linked $parent"
  done
fi
echo 'PASS: standalone and source bundles, historical and current staged recipes'
