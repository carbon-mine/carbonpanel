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
      up)
        [[ $(grep -Fxc '    user: "${SMOKE_USER}"' "$5") == 2 ]]
        for service in default custom; do
          for dir in data backups tmp; do
            [[ -d "$SMOKE_ROOT/$service/$dir" ]]
            grep -Fq "\${SMOKE_ROOT}/$service/$dir:/app/$dir" "$5"
          done
        done ;;
      down) [[ $* != *--volumes* ]] ;;
      ps) echo "$8" ;;
      exec) [[ ${!#} == -version ]] ;;
      *) exit 2 ;;
    esac ;;
  'inspect --format')
    mounts=''
    for dir in tmp backups data; do
      type=bind
      if [[ $dir == data && $SMOKE_IMAGE == panel:smoke ]]; then
        case "$scenario" in
          missing) continue ;;
          replaced) type=volume ;;
          transient) type=tmpfs ;;
        esac
      fi
      mounts+="${mounts:+,}{\"Type\":\"$type\",\"Source\":\"$SMOKE_ROOT/$4/$dir\",\"Destination\":\"/app/$dir\",\"RW\":true}"
    done
    if [[ $4 == custom ]]; then
      mounts+=",{\"Type\":\"bind\",\"Source\":\"${SMOKE_ROOT%/*}/custom.yaml\",\"Destination\":\"/etc/panel/custom.yaml\",\"RW\":false}"
      if [[ $SMOKE_IMAGE == *:release && $scenario == extra ]]; then
        mounts+=',{"Type":"volume","Destination":"/other","RW":true}'
      fi
    fi
    actual_user="$SMOKE_USER"
    if [[ $scenario == wrong-user && $4 == custom ]]; then actual_user="65534:65533"; fi
    ./inspect.exe "$3" <<JSON
{"Config":{"User":"$actual_user"},"HostConfig":{"Privileged":false,"CapAdd":null},"Mounts":[$mounts]}
JSON
    ;;
  *) exit 2 ;;
esac
SH
chmod +x docker
export PATH="$work:$PATH" scenario
for scenario in missing replaced transient extra wrong-user; do
  if bash "$root/scripts/panel-image-smoke.sh" panel:smoke >smoke.log 2>&1; then
    echo "unexpectedly accepted $scenario smoke storage" >&2
    exit 1
  fi
  grep -F 'privileges or mounts:' smoke.log
done
scenario=healthy bash "$root/scripts/panel-image-smoke.sh" panel:smoke
