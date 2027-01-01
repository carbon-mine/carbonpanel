// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

import { clone, create } from '@bufbuild/protobuf';
import type { UpdateServerRequest } from '$lib/proto/carbonpanel/v1/server_pb';
import { UpdateServerRequestSchema } from '$lib/proto/carbonpanel/v1/server_pb';
import { DockerOverridesSchema } from '$lib/proto/carbonpanel/v1/common_pb';

/**
 * Independent deep snapshot of the form state, built with protobuf-es's own
 * message clone. The snapshot is a fresh message that does not alias the form
 * it came from, while int64 fields such as `dockerOverrides.memoryLimit` keep
 * their `bigint` values and user map keys such as `$typeName` or `__proto__`
 * survive intact.
 *
 * The Docker Overrides JSON editor assigns a plain `JSON.parse` object, so the
 * form can hold a foreign shape that `clone` refuses. `create` normalizes
 * nested plain objects such as `dockerOverrides`, but it fast-paths any object
 * whose `$typeName` is a string and returns it unchanged. Dropping `$typeName`
 * from a field copy therefore forces a plain init even when `source` is a
 * message or reactive proxy.
 */
export function snapshotServerForm(source: UpdateServerRequest): UpdateServerRequest {
	const init = { ...source };
	delete (init as { $typeName?: string }).$typeName;
	return clone(UpdateServerRequestSchema, create(UpdateServerRequestSchema, init));
}

/**
 * Build the Overview save payload from the fields that actually changed since
 * the captured baseline. OSS-509: a metadata-only edit (for example a rename)
 * must not re-send unchanged max players, additional ports or Docker overrides,
 * because legacy UpdateServer treated those as recreation triggers.
 *
 * Legacy clients still send the whole form; UpdateServer compares effective
 * values for them. This helper is the Overview side of the same contract and
 * leaves fields the operator did not touch out of the request entirely.
 */
export function serverUpdateRequestForSave(
	form: UpdateServerRequest,
	baseline: UpdateServerRequest
): UpdateServerRequest {
	const request = create(UpdateServerRequestSchema, { id: form.id });
	if (form.name !== baseline.name) request.name = form.name;
	if (form.description !== baseline.description) {
		request.description = form.description;
		// An empty description is a real clear only with explicit presence;
		// without the flag the legacy wire value still means "unchanged".
		request.clearDescription = form.description === '';
	}
	if (form.port !== baseline.port) request.port = form.port;
	if (form.maxPlayers !== baseline.maxPlayers) request.maxPlayers = form.maxPlayers;
	if (form.memory !== baseline.memory) request.memory = form.memory;
	if (form.modLoader !== baseline.modLoader) request.modLoader = form.modLoader;
	if (form.mcVersion !== baseline.mcVersion) request.mcVersion = form.mcVersion;
	if (form.loaderVersion !== baseline.loaderVersion) request.loaderVersion = form.loaderVersion;
	if (form.dockerImage !== baseline.dockerImage) request.dockerImage = form.dockerImage;
	if (form.detached !== baseline.detached) request.detached = form.detached;
	if (form.autoStart !== baseline.autoStart) request.autoStart = form.autoStart;
	if (form.tpsCommand !== baseline.tpsCommand) request.tpsCommand = form.tpsCommand;
	if (form.autoHibernate !== baseline.autoHibernate) request.autoHibernate = form.autoHibernate;
	if (form.idleTimeoutMinutes !== baseline.idleTimeoutMinutes)
		request.idleTimeoutMinutes = form.idleTimeoutMinutes;
	if (form.autoDeepSleep !== baseline.autoDeepSleep) request.autoDeepSleep = form.autoDeepSleep;
	if (form.deepSleepTimeoutMinutes !== baseline.deepSleepTimeoutMinutes)
		request.deepSleepTimeoutMinutes = form.deepSleepTimeoutMinutes;

	const next = snapshotServerForm(form);
	if (safeString(form.additionalPorts) !== safeString(baseline.additionalPorts)) {
		request.additionalPorts = next.additionalPorts;
		// Removing the last port is an explicit clear, not an omitted field.
		request.clearAdditionalPorts = next.additionalPorts.length === 0;
	}
	if (
		dockerOverridesFingerprint(form.dockerOverrides) !==
		dockerOverridesFingerprint(baseline.dockerOverrides)
	) {
		// Clearing every override is a real write; send an empty message rather
		// than omitting the field (which means "keep the stored value").
		request.dockerOverrides = next.dockerOverrides ?? create(DockerOverridesSchema, {});
	}
	return request;
}

/**
 * Field-by-field comparison of the settings form against its captured
 * baseline. Every editable field participates, including `loaderVersion`: a
 * loader build pin is a real saved change, so changing only it must gate Save.
 */
export function serverFormDiffersFromBaseline(
	form: UpdateServerRequest,
	baseline: UpdateServerRequest
): boolean {
	return (
		form.name !== baseline.name ||
		form.description !== baseline.description ||
		form.port !== baseline.port ||
		form.maxPlayers !== baseline.maxPlayers ||
		form.memory !== baseline.memory ||
		form.modLoader !== baseline.modLoader ||
		form.mcVersion !== baseline.mcVersion ||
		form.loaderVersion !== baseline.loaderVersion ||
		form.dockerImage !== baseline.dockerImage ||
		form.detached !== baseline.detached ||
		form.autoStart !== baseline.autoStart ||
		form.tpsCommand !== baseline.tpsCommand ||
		form.autoHibernate !== baseline.autoHibernate ||
		form.idleTimeoutMinutes !== baseline.idleTimeoutMinutes ||
		form.autoDeepSleep !== baseline.autoDeepSleep ||
		form.deepSleepTimeoutMinutes !== baseline.deepSleepTimeoutMinutes ||
		safeString(form.additionalPorts) !== safeString(baseline.additionalPorts) ||
		dockerOverridesFingerprint(form.dockerOverrides) !==
			dockerOverridesFingerprint(baseline.dockerOverrides)
	);
}

function safeString(data: unknown): string | undefined {
	if (!data) return undefined;
	try {
		return JSON.stringify(data, (_, value) =>
			typeof value === 'bigint' ? value.toString() : value
		);
	} catch {
		return undefined;
	}
}

/**
 * Shape-agnostic fingerprint of Docker overrides for the dirty comparison.
 *
 * The Docker Overrides JSON editor assigns a plain `JSON.parse` object, while
 * the form otherwise holds protobuf-es messages, so this must not assume a
 * message. `JSON.stringify` also preserves an own `__proto__` map key (a legal
 * Docker environment/label name), which `$state.snapshot`'s `copy[key] = ...`
 * clone would silently drop into the prototype setter. `undefined` and other
 * falsy values compare equal; a value that cannot be serialized also yields
 * `undefined` instead of throwing inside the dirty check.
 */
export function dockerOverridesFingerprint(source: unknown): string | undefined {
	if (!source) return undefined;
	try {
		return JSON.stringify(source, (_, value) =>
			typeof value === 'bigint' ? value.toString() : value
		);
	} catch {
		return undefined;
	}
}
