// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';

const overview = fs.readFileSync(path.resolve(import.meta.dirname, '../+page.svelte'), 'utf-8');
const list = fs.readFileSync(path.resolve(import.meta.dirname, './+page.svelte'), 'utf-8');
const detail = fs.readFileSync(path.resolve(import.meta.dirname, './[id]/+page.svelte'), 'utf-8');
const runtimeStatus = fs.readFileSync(
	path.resolve(import.meta.dirname, '../../lib/components/server-ui/ServerRuntimeStatus.svelte'),
	'utf-8'
);

test('all inventory routes consume the shared severity policy', () => {
	for (const [name, content] of [
		['overview', overview],
		['list', list],
		['detail', detail]
	] as const) {
		assert.ok(
			content.includes("from '$lib/features/servers/presentation'"),
			`${name} must use shared status policy`
		);
		assert.ok(
			content.includes('getStatusTagType(server.status)'),
			`${name} renders the shared status tone`
		);
	}
});

test('overview pips and buckets treat unhealthy as degraded, not critical', () => {
	assert.ok(
		overview.includes("yellow: 'bg-warning'"),
		'pip palette needs a tokenized yellow entry'
	);
	assert.ok(
		overview.includes('s.status === ServerStatus.UNHEALTHY'),
		'warning bucket must count unhealthy'
	);
	const criticalBlock = overview.slice(
		overview.indexOf('critical: dashboardServers.filter('),
		overview.indexOf('critical: dashboardServers.filter(') + 400
	);
	assert.ok(!criticalBlock.includes('UNHEALTHY'), 'critical bucket must not count unhealthy');
});

test('detail runtime card distinguishes degraded and failed states', () => {
	assert.ok(
		/case ServerStatus\.ERROR:\s*return exitFailureCopy\(statusReason\);/.test(runtimeStatus) &&
			/case ServerStatus\.UNHEALTHY:\s*return 'Server running but failing health checks';/.test(
				runtimeStatus
			),
		'error and unhealthy descriptions must be separate branches'
	);
	assert.ok(
		runtimeStatus.includes('Server running but failing health checks'),
		'unhealthy tile must name the condition instead of a daemon code'
	);
});

test('detail runtime card explains an intentional graceful stop', () => {
	assert.match(
		runtimeStatus,
		/case ServerStatus\.STOPPING:\s*return 'Gracefully shutting down';/,
		'stopping must name the intentional graceful shutdown'
	);
});

test('detail runtime card omits captions that repeat the status label', () => {
	assert.ok(runtimeStatus.includes('{#if statusDetail}'), 'empty detail must render no caption');
	assert.ok(!runtimeStatus.includes('Server container is running'));
	assert.ok(!runtimeStatus.includes('Container offline'));
	assert.ok(!runtimeStatus.includes('Restarting server container'));
});

test('list issues pill goes amber when nothing actually errored', () => {
	assert.ok(list.includes('hasErrorIssue'), 'pill must distinguish error from degraded');
	assert.ok(list.includes('border-warning'), 'degraded-only pill must use tokenized amber styling');
});

test('error tile names the recorded failure cause', () => {
	assert.ok(
		detail.includes('statusReason={server.statusReason}'),
		'detail must pass the recorded reason'
	);
	assert.ok(
		runtimeStatus.includes('exitFailureCopy(statusReason)'),
		'error tile must name the failure instead of only a daemon code'
	);
});

test('runtime mark uses a conveyor for every lifecycle state', () => {
	assert.ok(runtimeStatus.includes('class="runtime-sigil" data-state={sigilState}'));
	assert.ok(runtimeStatus.includes('class="cartons cartons--running"'));
	for (const state of [
		'running',
		'creating',
		'starting',
		'stopping',
		'stopped',
		'restarting',
		'error',
		'unhealthy',
		'paused',
		'deep-sleep'
	]) {
		assert.ok(runtimeStatus.includes(`'${state}'`), `sigil must distinguish ${state}`);
	}
	assert.ok(!runtimeStatus.includes('drive-wheel'), 'the rotating gear train must not return');
	assert.ok(!runtimeStatus.includes('<polygon'), 'gear teeth must not return');
	assert.ok(
		!runtimeStatus.includes('radial-gradient'),
		'state must not arrive as a bright background glow'
	);
});

test('running and transitional states use conveyor motion with a reduced-motion alternative', () => {
	assert.match(
		runtimeStatus,
		/let busy = \$derived\(\s*\[\s*ServerStatus\.CREATING,\s*ServerStatus\.STARTING,\s*ServerStatus\.RESTARTING,\s*ServerStatus\.STOPPING\s*\]\.includes\(status\)\s*\)/
	);
	assert.match(runtimeStatus, /animation: carton-travel [^;]+ linear infinite/);
	assert.match(
		runtimeStatus,
		/@media \(prefers-reduced-motion: reduce\)[\s\S]*\.cartons--running[\s\S]*animation: none/
	);
	assert.match(
		runtimeStatus,
		/:global\(\[data-carbon-motion='reduced'\]\) \.cartons--running[\s\S]*animation: none/
	);
});

test('state changes use one distinct, non-looping contour direction', () => {
	for (const shift of ['engage', 'settle', 'alert']) {
		assert.ok(runtimeStatus.includes(`return '${shift}'`) || runtimeStatus.includes(`'${shift}'`));
	}
	assert.match(runtimeStatus, /onanimationend=\{clearShift\}/);
	assert.match(
		runtimeStatus,
		/class="contour contour--inner" onanimationend=\{clearShift\}/,
		'the effect clears on its longest-running contour'
	);
	assert.match(runtimeStatus, /@keyframes runtime-engage/);
	assert.match(runtimeStatus, /@keyframes runtime-settle/);
	assert.match(runtimeStatus, /@keyframes runtime-alert-left/);
	assert.match(runtimeStatus, /@keyframes runtime-alert-right/);
	assert.ok(
		!runtimeStatus.includes('animation-iteration-count: infinite'),
		'the state-change contour must never loop'
	);
});
