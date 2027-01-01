// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

import test from 'node:test';
import assert from 'node:assert/strict';
import { create } from '@bufbuild/protobuf';
import { ActivityLogEntrySchema } from '$lib/proto/carbonpanel/v1/activity_pb';
import { activityCategory, describeActivity } from './server-activity';

test('failed mod uploads do not appear as installed or staged', () => {
	const row = describeActivity(
		create(ActivityLogEntrySchema, {
			event: 'mod.install',
			properties: '{"file":"example.jar","staged":true,"error":"write failed"}'
		})
	);
	assert.equal(row.label, 'Install mod');
	assert.equal(row.outcome.label, 'Failed');
	assert.deepEqual(row.details, [['Mod', 'example.jar']]);
});

test('bulk moderation preserves partial outcomes and the journal reference', () => {
	const row = describeActivity(
		create(ActivityLogEntrySchema, {
			event: 'player.bulk',
			subjectType: 'player',
			subjectId: 'pl_a,pl_b',
			requestId: 'req-1',
			properties: '{"action":"ban","targets":2,"failures":1}'
		})
	);
	assert.equal(row.outcome.label, 'Partial');
	assert.ok(row.details.some(([key, value]) => key === 'Targets' && value === '1 of 2 applied'));
	assert.ok(row.details.some(([key, value]) => key === 'Request ID' && value === 'req-1'));
});

test('historic entries with no outcome or malformed properties stay readable', () => {
	const row = describeActivity(
		create(ActivityLogEntrySchema, {
			event: 'server.start',
			properties: '{',
			actorName: 'Operator'
		})
	);
	assert.equal(row.label, 'Start server');
	assert.equal(row.actor, 'Operator');
	assert.equal(row.outcome.label, 'Recorded');
});

test('subuser grants and revocations are readable server activity', () => {
	const labels = new Map([
		['subuser.set', 'Grant server access'],
		['subuser.remove', 'Revoke server access']
	]);
	for (const [event, label] of labels) {
		const row = describeActivity(create(ActivityLogEntrySchema, { event }));
		assert.equal(row.label, label);
		assert.equal(activityCategory(event), 'server');
	}
});

test('subuser rows name the target user and their permissions', () => {
	const row = describeActivity(
		create(ActivityLogEntrySchema, {
			event: 'subuser.set',
			subjectType: 'server',
			subjectId: 'srv_1',
			properties: '{"user_id":"usr_123","permissions":["server.start","server.stop"]}'
		})
	);
	assert.equal(row.label, 'Grant server access');
	assert.deepEqual(row.details, [
		['User', 'usr_123'],
		['Permissions', 'server.start, server.stop']
	]);
});

test('long permission lists stop at eight values and count the rest', () => {
	const permissions = Array.from({ length: 11 }, (_, index) => `perm.${index + 1}`);
	const row = describeActivity(
		create(ActivityLogEntrySchema, {
			event: 'subuser.set',
			properties: JSON.stringify({ user_id: 'usr_123', permissions })
		})
	);
	assert.ok(
		row.details.some(
			([key, value]) =>
				key === 'Permissions' &&
				value === 'perm.1, perm.2, perm.3, perm.4, perm.5, perm.6, perm.7, perm.8 +3 more'
		)
	);
});

test('truncated permission lists carry the truncation marker', () => {
	const row = describeActivity(
		create(ActivityLogEntrySchema, {
			event: 'subuser.remove',
			properties:
				'{"user_id":"usr_123","permissions":["server.start","server.stop"],"permissions_truncated":true}'
		})
	);
	assert.equal(row.label, 'Revoke server access');
	assert.ok(
		row.details.some(
			([key, value]) => key === 'Permissions' && value === 'server.start, server.stop (truncated)'
		)
	);
});

test('malformed permissions and missing user ids do not break subuser rows', () => {
	const nonArray = describeActivity(
		create(ActivityLogEntrySchema, {
			event: 'subuser.set',
			properties: '{"permissions":"server.start"}'
		})
	);
	assert.equal(nonArray.label, 'Grant server access');
	assert.deepEqual(nonArray.details, []);

	const mixed = describeActivity(
		create(ActivityLogEntrySchema, {
			event: 'subuser.remove',
			properties: JSON.stringify({
				user_id: 'usr_123',
				permissions: [null, 3, '', '  ', { scope: 'server' }, 'server.stop']
			})
		})
	);
	assert.deepEqual(mixed.details, [
		['User', 'usr_123'],
		['Permissions', 'server.stop']
	]);
});

test('unrelated activity labels and categories are unchanged', () => {
	const row = describeActivity(
		create(ActivityLogEntrySchema, {
			event: 'player.op',
			subjectType: 'player',
			subjectId: 'pl_1',
			properties: '{"permissions":["server.start"]}'
		})
	);
	assert.equal(row.label, 'Grant operator access');
	assert.equal(activityCategory('player.op'), 'player');
	assert.deepEqual(row.details, [['Player', 'pl_1']]);
});
