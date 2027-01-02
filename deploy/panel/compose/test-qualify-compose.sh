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

# Render the real docker inspect template against synthetic container metadata.
cat >inspect.go <<'GO'
package main

import (
  "encoding/json"
  "os"
  "text/template"
)

func main() {
  var container any
  if err := json.NewDecoder(os.Stdin).Decode(&container); err != nil { panic(err) }
  format := template.Must(template.New("inspect").Parse(os.Args[1]))
  if err := format.Execute(os.Stdout, container); err != nil { panic(err) }
}
GO
GOTOOLCHAIN=local GOPROXY=off go build -o inspect.exe inspect.go
cat >docker <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case "$1 $2" in
  'image inspect')
    if [[ $4 == *Architecture* ]]; then echo linux/amd64; else echo '/app ["./carbon-panel"] false 8080/tcp'; fi ;;
  'create --platform'|'cp '*|'build --quiet'|'rm -f'|'image rm') ;;
  'compose -p')
    case "$6" in
      up) [[ $(grep -Fc 'tmpfs: ["/app/data"]' "$5") == 2 ]] ;;
      down) [[ $* != *--volumes* ]] ;;
      ps) echo "$8" ;;
      exec) [[ ${!#} == -version ]] ;;
      *) exit 2 ;;
    esac ;;
  'inspect --format')
    tmpfs='{"/app/data":""}'
    mounts=''
    if [[ $4 == custom ]]; then
      mounts='{"Type":"bind","Destination":"/etc/panel/custom.yaml","RW":false}'
    fi
    case "$SMOKE_IMAGE:$4:$scenario" in
      panel:smoke:default:missing) tmpfs=null ;;
      panel:smoke:custom:replaced) tmpfs=null; mounts+=',{"Type":"volume","Destination":"/app/data","RW":true}' ;;
      *:release:custom:extra) mounts+=',{"Type":"volume","Destination":"/other","RW":true}' ;;
      *:release:custom:healthy) tmpfs=null; mounts+=',{"Type":"tmpfs","Destination":"/app/data","RW":true}' ;;
    esac
    ./inspect.exe "$3" <<JSON
{"HostConfig":{"Privileged":false,"CapAdd":null,"Tmpfs":$tmpfs},"Mounts":[$mounts]}
JSON
    ;;
  *) exit 2 ;;
esac
SH
chmod +x docker
export PATH="$work:$PATH" scenario
for scenario in missing replaced extra; do
  if bash "$root/scripts/panel-image-smoke.sh" panel:smoke >smoke.log 2>&1; then
    echo "unexpectedly accepted $scenario smoke storage" >&2
    exit 1
  fi
  grep -F 'privileges or mounts:' smoke.log
done
scenario=healthy bash "$root/scripts/panel-image-smoke.sh" panel:smoke
