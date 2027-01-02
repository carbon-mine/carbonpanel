#!/usr/bin/env bash
# SPDX-License-Identifier: MPL-2.0
# This Source Code Form is subject to the terms of the Mozilla Public
# License, v. 2.0. If a copy of the MPL was not distributed with this
# file, You can obtain one at https://mozilla.org/MPL/2.0/.

# Start a built panel image, and the release image made from its binaries, and
# require Docker to report them healthy through the native probe:
#
#   scripts/panel-image-smoke.sh carbon-panel:smoke
#
# Each image runs once on defaults and once with -config naming a file outside
# the default search paths and another port. The panel gets no Docker socket.

set -euo pipefail

panel_image="${1:?usage: panel-image-smoke.sh <panel image>}"
repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# Data must be on disk. Prefer the same scratch area as the recovery check.
work="$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/panel-image-smoke.XXXXXXXXXX")"
project="panel-image-smoke-$(printf '%s' "${work##*.}" | tr '[:upper:]' '[:lower:]')"
release_image="${project}:release"

cleanup() {
	docker compose -p "${project}" -f "${work}/compose.yaml" down --timeout 10 >/dev/null 2>&1 || true
	docker rm -f "${project}-binaries" >/dev/null 2>&1 || true
	docker image rm "${release_image}" >/dev/null 2>&1 || true
	rm -rf -- "${work}"
}
trap cleanup EXIT
if [[ $OSTYPE == linux* ]]; then
	case "$(stat -f -c %T "$work")" in
		tmpfs|ramfs)
			echo 'FAIL panel smoke needs disk-backed RUNNER_TEMP or TMPDIR' >&2
			exit 1
			;;
	esac
fi

platform="$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "${panel_image}")"
arch="${platform#*/}"
echo "platform ${platform}"

# Dockerfile.release only assembles binaries that were built before it.
context="${work}/release"
mkdir -p "${context}/linux_${arch}"
docker create --platform "${platform}" --name "${project}-binaries" "${panel_image}" >/dev/null
docker cp "${project}-binaries:/app/carbon-panel" "${context}/linux_${arch}/carbon-panel" >/dev/null
docker cp "${project}-binaries:/usr/local/bin/carbon-storage" "${context}/linux_${arch}/carbon-storage" >/dev/null
cp "${repo}/config.example.yaml" "${context}/config.example.yaml"
docker build --quiet --platform "${platform}" --build-arg "TARGETARCH=${arch}" \
	--file "${repo}/deploy/release/Dockerfile.release" --tag "${release_image}" "${context}" >/dev/null

printf 'server:\n  port: "8099"\n' >"${work}/custom.yaml"
chmod 0644 "${work}/custom.yaml"
cat >"${work}/compose.yaml" <<'YAML'
services:
  default:
    image: ${SMOKE_IMAGE}
    platform: ${SMOKE_PLATFORM}
    user: "${SMOKE_USER}"
    volumes:
      - "${SMOKE_ROOT}/default/data:/app/data"
      - "${SMOKE_ROOT}/default/backups:/app/backups"
      - "${SMOKE_ROOT}/default/tmp:/app/tmp"
    healthcheck:
      test: ["CMD", "/app/carbon-panel", "-healthcheck"]
      interval: 2s
      timeout: 5s
      retries: 30
  custom:
    image: ${SMOKE_IMAGE}
    platform: ${SMOKE_PLATFORM}
    command: ["./carbon-panel", "-config", "/etc/panel/custom.yaml"]
    user: "${SMOKE_USER}"
    volumes:
      - "${SMOKE_ROOT}/custom/data:/app/data"
      - "${SMOKE_ROOT}/custom/backups:/app/backups"
      - "${SMOKE_ROOT}/custom/tmp:/app/tmp"
      - "./custom.yaml:/etc/panel/custom.yaml:ro"
    healthcheck:
      test: ["CMD", "/app/carbon-panel", "-config", "/etc/panel/custom.yaml", "-healthcheck"]
      interval: 2s
      timeout: 5s
      retries: 30
YAML

compose() {
	docker compose -p "${project}" -f "${work}/compose.yaml" "$@"
}

# Keep the default command overridable for the remote storage worker.
check_image() {
	local metadata
	metadata="$(docker image inspect --format '{{.Config.WorkingDir}} {{json .Config.Cmd}} {{if .Config.Entrypoint}}true{{else}}false{{end}} {{range $port, $_ := .Config.ExposedPorts}}{{$port}}{{end}}' "$1")"
	if [ "$metadata" != '/app ["./carbon-panel"] false 8080/tcp' ]; then
		echo "FAIL unexpected panel image configuration: $metadata" >&2
		exit 1
	fi
}

SMOKE_USER="$(id -u):$(id -g)"
export SMOKE_PLATFORM="${platform}" SMOKE_IMAGE SMOKE_USER SMOKE_ROOT
for SMOKE_IMAGE in "${panel_image}" "${release_image}"; do
	label=panel
	[ "${SMOKE_IMAGE}" = "${release_image}" ] && label=release
	check_image "${SMOKE_IMAGE}"
	# The panel rejects transient data mounts. Use separate runner-owned
	# directories for every service and image, never an installed volume.
	SMOKE_ROOT="$work/$label"
	mkdir -p "$SMOKE_ROOT"/{default,custom}/{data,backups,tmp}
	if ! compose up -d --quiet-pull --wait --wait-timeout 120 >"${work}/up.log" 2>&1; then
		cat "${work}/up.log" >&2
		compose logs --no-color >&2 || true
		echo "FAIL ${label} image did not become healthy" >&2
		exit 1
	fi
	for service in default custom; do
		container="$(compose ps -q "$service")"
		effective="$(docker inspect --format '{{.Config.User}} {{.HostConfig.Privileged}} {{if .HostConfig.CapAdd}}extra{{else}}none{{end}}{{if .HostConfig.Tmpfs}} tmpfs{{end}}
{{- range .Mounts}}{{println}}{{.Destination}} {{.Type}} {{.Source}} {{.RW}}{{end}}' "$container" | LC_ALL=C sort)"
		expected="$(
			echo "$SMOKE_USER false none"
			for dir in backups data tmp; do
				echo "/app/$dir bind $SMOKE_ROOT/$service/$dir true"
			done
			if [ "$service" = custom ]; then
				echo "/etc/panel/custom.yaml bind $work/custom.yaml false"
			fi
		)"
		expected="$(printf '%s\n' "$expected" | LC_ALL=C sort)"
		if [ "$effective" != "$expected" ]; then
			echo "FAIL unexpected ${label} ${service} privileges or mounts: $effective" >&2
			exit 1
		fi
	done
	echo "PASS ${label} image is healthy on its defaults"
	echo "PASS ${label} image is healthy with -config on both commands"
	# Without the panel's -config the probe asks the default port, so a pass
	# above can only come from the custom file.
	if compose exec -T custom /app/carbon-panel -healthcheck >/dev/null 2>&1; then
		echo "FAIL ${label} image probe ignored the configured port" >&2
		exit 1
	fi
	echo "PASS ${label} image probe fails when -config is left out"
	compose exec -T default /app/carbon-panel -version
	compose down --timeout 10 >/dev/null 2>&1
done
