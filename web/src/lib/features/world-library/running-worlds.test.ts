// SPDX-License-Identifier: MPL-2.0
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { create } from '@bufbuild/protobuf';
import { ListBindingsResponseSchema } from '../../proto/carbonpanel/v1/world_pb';
import { decodeWorldKey, encodeWorldKey } from '../worldview/world-ref';
import { WorldRefSchema, WorldRef_Kind } from '../../proto/carbonpanel/v1/worldview_pb';
import {
	runningWorld,
	runningWorldMapKey,
	runningWorldMapRef,
	readServerRows
} from './running-worlds';

test('only the binding of the configured server and level identifies a managed world', () => {
	const response = create(ListBindingsResponseSchema, {
		configuredLevelName: 'actual',
		bindings: [
			{ serverId: 'other', levelName: 'actual', revisionId: 'other-revision' },
			{ serverId: 'server', levelName: 'retired', revisionId: 'old-revision' }
		]
	});
	assert.deepEqual(runningWorld('server', response), {
		state: 'local',
		level: 'actual',
		revision: ''
	});
	assert.equal(runningWorld('other', response).revision, 'other-revision');
	response.configuredLevelName = '';
	assert.equal(runningWorld('server', response).state, 'unknown');
});

test('a map key carries the exact running server and level', () => {
	const key = runningWorldMapKey('server-a', 'custom_world');
	const ref = decodeWorldKey(key);
	assert.ok(ref);
	assert.equal(ref.kind, WorldRef_Kind.SERVER_LOCAL);
	assert.equal(ref.serverId, 'server-a');
	assert.equal(ref.levelName, 'custom_world');
	assert.equal(runningWorldMapKey('', 'custom_world'), '');
	assert.equal(runningWorldMapKey('server-a', ''), '');
});

test('the library map accepts only a non-empty server-local world reference', () => {
	const key = runningWorldMapKey('server-a', 'custom_world');
	assert.equal(runningWorldMapRef(key)?.serverId, 'server-a');
	assert.equal(runningWorldMapRef(key)?.levelName, 'custom_world');

	const wrongKind = encodeWorldKey(
		create(WorldRefSchema, {
			kind: WorldRef_Kind.LIBRARY_BINDING,
			serverId: 'server-a',
			levelName: 'custom_world',
			bindingId: 'binding-a'
		})
	);
	assert.equal(runningWorldMapRef(wrongKind), null, 'a library binding is not a live map');

	for (const [label, serverId, levelName] of [
		['missing server', '', 'custom_world'],
		['missing level', 'server-a', ''],
		['both empty', '', '']
	] as const) {
		const empty = encodeWorldKey(
			create(WorldRefSchema, {
				kind: WorldRef_Kind.SERVER_LOCAL,
				serverId,
				levelName
			})
		);
		assert.equal(runningWorldMapRef(empty), null, `${label} must not open a workspace`);
	}

	assert.equal(runningWorldMapRef(''), null);
	assert.equal(runningWorldMapRef(undefined), null);
	assert.equal(runningWorldMapRef('w1.not-json'), null);
});

test('server reads are bounded and failed rows remain unknown', async () => {
	let active = 0,
		peak = 0;
	const rows = new Map<string, string | undefined>();
	await readServerRows(
		Array.from({ length: 12 }, (_, i) => String(i)),
		new AbortController().signal,
		async (id) => {
			active++;
			peak = Math.max(active, peak);
			await new Promise((resolve) => setTimeout(resolve, 1));
			active--;
			if (id === '4') throw new Error('permission changed');
			return id;
		},
		(id, value) => rows.set(id, value)
	);
	assert.equal(peak, 4);
	assert.equal(rows.size, 12);
	assert.equal(rows.get('4'), undefined);
});
