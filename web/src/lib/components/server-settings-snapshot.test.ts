// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
// Svelte's runtime proxy is the seam a `$state` component value exposes, but
// its types are not part of the package's public type surface.
// @ts-expect-error -- no declaration file for svelte/internal/client
// eslint-disable-next-line svelte/no-svelte-internal -- test-only use of the runtime proxy $state compiles to
import { proxy } from 'svelte/internal/client';
import { create } from '@bufbuild/protobuf';
import type { DockerOverrides } from '$lib/proto/carbonpanel/v1/common_pb';
import { AdditionalPortSchema, DockerOverridesSchema } from '$lib/proto/carbonpanel/v1/common_pb';
import type { UpdateServerRequest } from '$lib/proto/carbonpanel/v1/server_pb';
import { UpdateServerRequestSchema } from '$lib/proto/carbonpanel/v1/server_pb';
import {
	dockerOverridesFingerprint,
	serverFormDiffersFromBaseline,
	serverUpdateRequestForSave,
	snapshotServerForm
} from './server-settings-snapshot';

test('snapshotServerForm clones a form whose Docker overrides contain int64 bigints', () => {
	const memoryLimit = 9_007_199_254_740_993n;
	const shmSize = 8_589_934_592n;
	const source = create(UpdateServerRequestSchema, {
		id: 'server-1',
		name: 'Snapshot source',
		dockerOverrides: create(DockerOverridesSchema, {
			memoryLimit,
			shmSize,
			environment: { MODE: 'source' },
			capAdd: ['NET_ADMIN']
		})
	});

	const snapshot = snapshotServerForm(source);

	assert.equal(snapshot.dockerOverrides?.memoryLimit, memoryLimit);
	assert.equal(snapshot.dockerOverrides?.shmSize, shmSize);

	// The snapshot must be independent of the form it was taken from.
	assert.notEqual(snapshot, source);
	assert.notEqual(snapshot.dockerOverrides, source.dockerOverrides);
	snapshot.dockerOverrides!.memoryLimit = 1n;
	snapshot.dockerOverrides!.environment.MODE = 'clone';
	assert.equal(source.dockerOverrides?.memoryLimit, memoryLimit);
	assert.equal(source.dockerOverrides?.environment.MODE, 'source');
});

test('snapshotServerForm keeps user map keys that collide with message internals', () => {
	const memoryLimit = 9_007_199_254_740_993n;
	const environment = Object.create(null) as { [key: string]: string };
	Object.defineProperty(environment, '$typeName', {
		value: 'literal-type-name',
		enumerable: true,
		configurable: true,
		writable: true
	});
	Object.defineProperty(environment, '__proto__', {
		value: 'literal-proto',
		enumerable: true,
		configurable: true,
		writable: true
	});
	const source = create(UpdateServerRequestSchema, {
		dockerOverrides: create(DockerOverridesSchema, { memoryLimit, environment })
	});

	const snapshot = snapshotServerForm(source);
	const snapshotEnvironment = snapshot.dockerOverrides!.environment;

	// `$typeName` and `__proto__` are legal environment variable names, not
	// internal state, so both must survive with their values as own entries.
	assert.equal(
		Object.getOwnPropertyDescriptor(snapshotEnvironment, '$typeName')?.value,
		'literal-type-name'
	);
	assert.equal(
		Object.getOwnPropertyDescriptor(snapshotEnvironment, '__proto__')?.value,
		'literal-proto'
	);
	assert.equal(snapshot.$typeName, 'carbonpanel.v1.UpdateServerRequest');

	snapshot.dockerOverrides!.memoryLimit = 1n;
	Object.defineProperty(snapshotEnvironment, '$typeName', { value: 'changed' });
	Object.defineProperty(snapshotEnvironment, '__proto__', { value: 'changed' });

	assert.equal(source.dockerOverrides?.memoryLimit, memoryLimit);
	assert.equal(
		Object.getOwnPropertyDescriptor(source.dockerOverrides!.environment, '$typeName')?.value,
		'literal-type-name'
	);
	assert.equal(
		Object.getOwnPropertyDescriptor(source.dockerOverrides!.environment, '__proto__')?.value,
		'literal-proto'
	);
});

test('snapshotServerForm keeps production-shaped map keys through the reactive proxy', () => {
	// Production maps are plain `{}` objects, not null-prototype ones, and the
	// component snapshot is taken from `$state`-proxied form data. Svelte's
	// `$state.snapshot` would clone these with `copy[key] = ...` and lose the
	// own `__proto__` entry before protobuf-es's clone could copy it.
	const environment: { [key: string]: string } = { MODE: 'source' };
	const labels: { [key: string]: string } = { 'com.example.role': 'server' };
	for (const map of [environment, labels]) {
		Object.defineProperty(map, '$typeName', {
			value: 'literal-type-name',
			enumerable: true,
			configurable: true,
			writable: true
		});
		Object.defineProperty(map, '__proto__', {
			value: 'literal-proto',
			enumerable: true,
			configurable: true,
			writable: true
		});
	}
	const source = create(UpdateServerRequestSchema, {
		id: 'server-1',
		dockerOverrides: create(DockerOverridesSchema, { environment, labels })
	});
	const proxySource = proxy(source);
	assert.notEqual(proxySource, source, 'expected the reactive proxy wrapper');

	const snapshot = snapshotServerForm(proxySource);

	assert.notEqual(snapshot, proxySource);
	assert.notEqual(snapshot.dockerOverrides, proxySource.dockerOverrides);

	for (const [name, map] of [
		['environment', snapshot.dockerOverrides!.environment],
		['labels', snapshot.dockerOverrides!.labels]
	] as const) {
		assert.equal(
			Object.getOwnPropertyDescriptor(map, '$typeName')?.value,
			'literal-type-name',
			`${name} must keep its own $typeName entry`
		);
		assert.equal(
			Object.getOwnPropertyDescriptor(map, '__proto__')?.value,
			'literal-proto',
			`${name} must keep its own __proto__ entry`
		);
	}

	// The snapshot must not write through to the reactive form.
	snapshot.dockerOverrides!.environment.MODE = 'snapshot';
	Object.defineProperty(snapshot.dockerOverrides!.environment, '__proto__', { value: 'changed' });
	assert.equal(environment.MODE, 'source');
	assert.equal(Object.getOwnPropertyDescriptor(environment, '__proto__')?.value, 'literal-proto');
});

test('snapshotServerForm normalizes a plain Docker Overrides JSON-editor object', () => {
	// The Docker Overrides JSON editor assigns a plain `JSON.parse` object into
	// the form, so the snapshot must normalize it instead of handing a foreign
	// message to protobuf-es's clone.
	const memoryLimit = 1024n;
	const environment: { [key: string]: string } = { MODE: 'json' };
	Object.defineProperty(environment, '$typeName', {
		value: 'literal-type-name',
		enumerable: true,
		configurable: true,
		writable: true
	});
	Object.defineProperty(environment, '__proto__', {
		value: 'literal-proto',
		enumerable: true,
		configurable: true,
		writable: true
	});
	const jsonOverrides = { environment, memoryLimit } as unknown as DockerOverrides;
	const source = create(UpdateServerRequestSchema, { id: 'server-1', name: 'JSON editor' });
	source.dockerOverrides = jsonOverrides;

	// Cover both the plain form and the reactive proxy production hands over.
	for (const form of [source, proxy(source)]) {
		let snapshot: UpdateServerRequest | undefined;
		assert.doesNotThrow(() => {
			snapshot = snapshotServerForm(form);
		});
		assert.ok(snapshot);

		assert.equal(snapshot.dockerOverrides?.memoryLimit, memoryLimit);
		assert.equal(snapshot.dockerOverrides?.environment.MODE, 'json');
		assert.equal(snapshot.$typeName, 'carbonpanel.v1.UpdateServerRequest');

		// The snapshot must be a fresh message that does not alias the form.
		assert.notEqual(snapshot, form);
		assert.notEqual(snapshot.dockerOverrides, form.dockerOverrides);
		assert.notEqual(snapshot.dockerOverrides?.environment, environment);

		const snapshotEnvironment = snapshot.dockerOverrides!.environment;
		assert.equal(
			Object.getOwnPropertyDescriptor(snapshotEnvironment, '$typeName')?.value,
			'literal-type-name'
		);
		assert.equal(
			Object.getOwnPropertyDescriptor(snapshotEnvironment, '__proto__')?.value,
			'literal-proto'
		);

		snapshot.dockerOverrides!.memoryLimit = 1n;
		snapshotEnvironment.MODE = 'snapshot';
		Object.defineProperty(snapshotEnvironment, '__proto__', { value: 'changed' });

		assert.equal(source.dockerOverrides?.memoryLimit, memoryLimit);
		assert.equal(environment.MODE, 'json');
		assert.equal(Object.getOwnPropertyDescriptor(environment, '__proto__')?.value, 'literal-proto');
	}
});

test('dockerOverridesFingerprint serializes plain JSON objects with own map keys', () => {
	// The Docker Overrides JSON editor assigns a plain `JSON.parse` object.
	// An own `__proto__` map key is a legal environment/label name and must
	// survive the fingerprint rather than disappearing behind the prototype.
	const source: Record<string, unknown> = {};
	for (const [key, value] of [
		['$typeName', 'literal-type-name'],
		['__proto__', 'literal-proto']
	]) {
		Object.defineProperty(source, key, {
			value,
			enumerable: true,
			configurable: true,
			writable: true
		});
	}

	const fingerprint = dockerOverridesFingerprint(source);

	assert.ok(fingerprint);
	assert.match(fingerprint, /"\$typeName":"literal-type-name"/);
	assert.match(fingerprint, /"__proto__":"literal-proto"/);
});

test('dockerOverridesFingerprint serializes protobuf messages with bigint fields', () => {
	const memoryLimit = 9_007_199_254_740_993n;
	const source = create(DockerOverridesSchema, { memoryLimit });

	let fingerprint: string | undefined;
	assert.doesNotThrow(() => {
		fingerprint = dockerOverridesFingerprint(source);
	});

	assert.ok(fingerprint);
	assert.match(fingerprint, new RegExp(`"memoryLimit":"${memoryLimit}"`));
});

test('dockerOverridesFingerprint changes with a nested override value', () => {
	const source = create(DockerOverridesSchema, { environment: { MODE: 'source' } });
	const before = dockerOverridesFingerprint(source);

	source.environment.MODE = 'changed';
	const after = dockerOverridesFingerprint(source);

	assert.ok(before);
	assert.ok(after);
	assert.notEqual(after, before);
});

test('dockerOverridesFingerprint treats missing overrides as absent', () => {
	assert.equal(dockerOverridesFingerprint(undefined), undefined);
	assert.equal(dockerOverridesFingerprint(null), undefined);
});

test('changing only Loader Version is dirty and reverting it is clean', () => {
	// Loader Version pins a real loader build, so it gates Save like every
	// other editable field. It was missing from the comparison once, leaving
	// Save disabled for a pin-only edit.
	const baseline = create(UpdateServerRequestSchema, {
		id: 'server-1',
		modLoader: 'fabric',
		mcVersion: '1.21.1',
		loaderVersion: ''
	});
	const form = snapshotServerForm(baseline);

	assert.equal(
		serverFormDiffersFromBaseline(form, baseline),
		false,
		'the pristine copy must be clean'
	);

	form.loaderVersion = '0.16.5';
	assert.equal(
		serverFormDiffersFromBaseline(form, baseline),
		true,
		'a Loader Version-only edit must be dirty'
	);

	form.loaderVersion = '';
	assert.equal(
		serverFormDiffersFromBaseline(form, baseline),
		false,
		'reverting the Loader Version must be clean again'
	);
});

function completeForm(): UpdateServerRequest {
	return create(UpdateServerRequestSchema, {
		id: 'server-1',
		name: 'alpha',
		description: 'description',
		port: 25565,
		maxPlayers: 20,
		memory: 4096,
		modLoader: 'fabric',
		mcVersion: '1.21.1',
		loaderVersion: '0.16.5',
		dockerImage: 'image:one',
		detached: false,
		autoStart: true,
		tpsCommand: 'tps',
		autoHibernate: false,
		idleTimeoutMinutes: 10,
		autoDeepSleep: false,
		deepSleepTimeoutMinutes: 30,
		additionalPorts: [
			create(AdditionalPortSchema, {
				name: 'BlueMap',
				containerPort: 8100,
				hostPort: 28100,
				protocol: 'tcp',
				exposePublic: true
			})
		],
		dockerOverrides: create(DockerOverridesSchema, {
			environment: { VIEW_DISTANCE: '12' }
		})
	});
}

test('a rename-only save omits unchanged recreation-triggering fields', () => {
	const baseline = completeForm();
	const form = snapshotServerForm(baseline);
	form.name = 'renamed';

	const request = serverUpdateRequestForSave(form, baseline);
	assert.equal(request.id, 'server-1');
	assert.equal(request.name, 'renamed');
	assert.equal(request.maxPlayers, 0, 'unchanged max players is omitted (zero is not a write)');
	assert.deepEqual(request.additionalPorts, [], 'unchanged additional ports are omitted');
	assert.equal(
		request.clearAdditionalPorts,
		false,
		'an omitted additional-port list is not an explicit clear'
	);
	assert.equal(request.clearDescription, false);
	assert.equal(request.dockerOverrides, undefined, 'unchanged Docker overrides are omitted');
	assert.equal(request.port, undefined, 'unchanged optional port is absent');
	assert.equal(request.autoStart, undefined, 'unchanged optional booleans are absent');
	assert.equal(
		request.loaderVersion,
		undefined,
		'an unrelated edit cannot resend or clear the pin'
	);
});

test('a changed stop-bound field is the only recreation-triggering value sent', () => {
	const baseline = completeForm();
	const form = snapshotServerForm(baseline);
	form.maxPlayers = 30;

	const request = serverUpdateRequestForSave(form, baseline);
	assert.equal(request.maxPlayers, 30);
	assert.deepEqual(request.additionalPorts, []);
	assert.equal(request.dockerOverrides, undefined);
	assert.equal(request.name, '', 'unchanged name is omitted');
});

test('an additional port label edit is sent without other fields', () => {
	const baseline = completeForm();
	const form = snapshotServerForm(baseline);
	form.additionalPorts[0].name = 'Map';

	const request = serverUpdateRequestForSave(form, baseline);
	assert.equal(request.additionalPorts.length, 1);
	assert.equal(request.additionalPorts[0].name, 'Map');
	assert.equal(request.additionalPorts[0].hostPort, 28100);
	assert.equal(request.maxPlayers, 0);
	assert.equal(request.dockerOverrides, undefined);
});

test('Docker override edits and clears keep their explicit presence', () => {
	const baseline = completeForm();
	const changed = snapshotServerForm(baseline);
	changed.dockerOverrides = create(DockerOverridesSchema, {
		environment: { VIEW_DISTANCE: '16' }
	});
	const changedRequest = serverUpdateRequestForSave(changed, baseline);
	assert.equal(changedRequest.dockerOverrides?.environment.VIEW_DISTANCE, '16');
	assert.equal(changedRequest.maxPlayers, 0);
	assert.deepEqual(changedRequest.additionalPorts, []);

	const cleared = snapshotServerForm(baseline);
	cleared.dockerOverrides = undefined;
	const clearedRequest = serverUpdateRequestForSave(cleared, baseline);
	assert.ok(
		clearedRequest.dockerOverrides,
		'clearing every override sends an empty message instead of omitting the field'
	);
	assert.deepEqual(clearedRequest.dockerOverrides.environment, {});
});

test('a description clear and last-port clear carry explicit presence', () => {
	const baseline = completeForm();
	const form = snapshotServerForm(baseline);
	form.description = '';
	form.additionalPorts = [];

	const request = serverUpdateRequestForSave(form, baseline);

	assert.equal(request.description, '');
	assert.equal(request.clearDescription, true, 'the empty description is a real clear');
	assert.deepEqual(request.additionalPorts, []);
	assert.equal(request.clearAdditionalPorts, true, 'removing the last port is a real clear');
	assert.equal(request.name, '', 'unrelated fields stay omitted');
	assert.equal(request.maxPlayers, 0);
});

test('a changed optional boolean keeps an explicit false', () => {
	const baseline = completeForm();
	const form = snapshotServerForm(baseline);
	form.autoStart = false;

	const request = serverUpdateRequestForSave(form, baseline);
	assert.equal(request.autoStart, false);
});

test('a snapshot failure cannot wedge Save because saving is cleared in finally', () => {
	const component = readFileSync(new URL('./server-settings.svelte', import.meta.url), 'utf8');
	const start = component.indexOf('async function saveSettings');
	const end = component.indexOf('async function handleSave', start);
	assert.ok(start > -1 && end > start, 'saveSettings must be present');

	const body = component.slice(start, end);
	const tryAt = body.indexOf('try {');
	const snapshotAt = body.indexOf('snapshotForm(formData)');
	const rpcAt = body.indexOf('await rpcClient.server.updateServer');
	const finallyAt = body.indexOf('} finally {');

	// Structural check rather than a whole-file string: the capture must sit
	// between the try opening and the RPC await, so its failure reaches the
	// catch/finally path and cannot leave `saving` stuck at true.
	assert.ok(tryAt > -1, 'saveSettings must guard the request with try');
	assert.ok(snapshotAt > tryAt, 'the form snapshot must be captured inside the try');
	assert.ok(rpcAt > snapshotAt, 'the snapshot must still be captured before the RPC await');
	assert.ok(finallyAt > rpcAt, 'the finally block must follow the RPC');

	const open = body.indexOf('{', finallyAt);
	let depth = 0;
	let close = -1;
	for (let i = open; i < body.length; i += 1) {
		if (body[i] === '{') depth += 1;
		else if (body[i] === '}') {
			depth -= 1;
			if (depth === 0) {
				close = i;
				break;
			}
		}
	}
	assert.ok(close > open, 'the finally block must be balanced');
	assert.match(body.slice(open + 1, close), /saving = false/);

	// The successful save still moves the baseline to the sent values.
	assert.match(
		body,
		/await rpcClient\.server\.updateServer\(request\);[\s\S]*baseline = applyImmediateSaveToBaseline\(baseline, sent, attemptPlan\.immediate\);/
	);
});

test('the settings form hands the reactive source straight to the snapshot helpers', () => {
	const component = readFileSync(new URL('./server-settings.svelte', import.meta.url), 'utf8');

	// `$state.snapshot(source)` drops an own `__proto__` map key before the
	// helper's protobuf-es clone runs, which loses a legal Docker
	// environment/label entry from the dirty baseline and from Undo.
	assert.doesNotMatch(component, /snapshotServerForm\(\$state\.snapshot\(/);
	assert.match(component, /return snapshotServerForm\(source\);/);

	// The dirty comparison must fingerprint the Docker overrides directly too,
	// or the same key-loss class hides an edit from Save. The comparison lives
	// in the shared helper the component delegates to.
	assert.doesNotMatch(component, /\$state\.snapshot\([^)]*dockerOverrides/);
	assert.match(component, /serverFormDiffersFromBaseline\(form, baseline\)/);
	assert.match(
		component,
		/buildImmediateRequest\(sent, baseline, attemptPlan\)/,
		'the save path must send only the writable fields that changed from the sent baseline'
	);
	const helper = readFileSync(new URL('./server-settings-snapshot.ts', import.meta.url), 'utf8');
	assert.match(helper, /dockerOverridesFingerprint\(form\.dockerOverrides\)/);
	assert.match(helper, /dockerOverridesFingerprint\(baseline\.dockerOverrides\)/);
	const intent = readFileSync(
		new URL('../features/servers/server-edit-intent.ts', import.meta.url),
		'utf8'
	);
	assert.match(
		intent,
		/serverUpdateRequestForSave\(form, baseline\)/,
		'the stopped branch keeps the historical whole-form diff before stripping excluded fields'
	);
});
