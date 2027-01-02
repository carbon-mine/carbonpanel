// SPDX-License-Identifier: MPL-2.0
// OSS-510/OSS-511 integration: the default Overview schedule adapter maps the
// typed changed-field intent onto StageServerRuntimeUpdate. It uses explicit
// field presence, a Next restart window, the reviewed batch identity and
// retained-draft errors. It never calls the immediate UpdateServer path.

import test, { afterEach } from 'node:test';
import assert from 'node:assert/strict';
import type { ServerScheduleIntent } from './server-edit-intent';
// @ts-expect-error -- Bun supplies this test-only module; the app tsconfig omits Bun types.
import { mock } from 'bun:test';
import '../../../../test/dom-setup.mjs';

mock.module('$app/navigation', () => ({
	goto: () => Promise.resolve(),
	invalidateAll: () => Promise.resolve(),
	onNavigate: () => {},
	beforeNavigate: () => {},
	afterNavigate: () => {},
	pushState: () => {},
	replaceState: () => {},
	preloadData: () => Promise.resolve()
}));
mock.module('$app/paths', () => ({
	resolve: (path: string) => path,
	asset: (path: string) => path
}));
mock.module('$app/env', () => ({ browser: true }));
mock.module('$app/state', () => ({
	page: { url: new URL('http://localhost/servers/srv-1'), params: { id: 'srv-1' }, data: {} }
}));
mock.module('svelte-sonner', () => ({
	toast: { error: () => {}, success: () => {}, info: () => {} }
}));

const { Code, ConnectError } = await import('@connectrpc/connect');
const { rpcClient } = await import('$lib/api/rpc-client');
const { ConfigApplyWindow } = await import('$lib/proto/carbonpanel/v1/config_pb');
const { serverFieldScheduling, resetServerFieldSchedulingAdapter } =
	await import('./server-field-scheduling');
const { nextRestartWindow } = await import('./schedule-window');

const originalServerClient = rpcClient.server;

afterEach(() => {
	(rpcClient as unknown as { server: typeof originalServerClient }).server = originalServerClient;
	resetServerFieldSchedulingAdapter();
});

interface StagedRuntimePatch {
	name?: string;
	mcVersion?: string;
	modLoader?: string;
	loaderVersion?: string;
	dockerImage?: string;
	memory?: number;
}

interface StageRequest {
	serverId?: string;
	window?: number;
	applyAtUnix?: bigint;
	idleMinutes?: number;
	expectedBatchId?: string;
	expectedBatchRevision?: bigint;
	patch: StagedRuntimePatch;
}

interface StageCall {
	request: StageRequest;
	options: unknown;
	immediateCalls: number;
}

function installServerStub(
	response: Record<string, unknown> = {
		staged: true,
		batch: { batchId: 'batch-1', revision: 3n }
	},
	failure?: unknown
): StageCall {
	const calls: StageCall = { request: { patch: {} }, options: undefined, immediateCalls: 0 };
	(rpcClient as unknown as { server: Record<string, unknown> }).server = {
		stageServerRuntimeUpdate: async (request: unknown, options: unknown) => {
			calls.request = request as StageRequest;
			calls.options = options;
			if (failure) throw failure;
			return response;
		},
		updateServer: async () => {
			calls.immediateCalls += 1;
			return {};
		}
	};
	return calls;
}

function intent(
	changes: Array<{ field: string; value: string; original?: string; nextRestartOnly?: boolean }>,
	includesName = false,
	includesRuntime = false,
	nextRestartOnly = true
): ServerScheduleIntent {
	return {
		serverId: 'srv-1',
		changes: changes.map((change) => ({
			field: change.field as ServerScheduleIntent['changes'][number]['field'],
			label: change.field,
			nextRestartOnly: change.nextRestartOnly ?? nextRestartOnly,
			value: change.value,
			original: change.original ?? ''
		})),
		includesName,
		includesRuntime,
		nextRestartOnly
	};
}

const nextRestart = (expectedBatchId: string, expectedRevision: number) => ({
	window: nextRestartWindow(),
	expectedBatchId,
	expectedRevision,
	silent: true
});

test('maps changed fields onto the typed runtime patch with explicit presence', async () => {
	const calls = installServerStub();
	const result = await serverFieldScheduling().stage(
		intent(
			[
				{ field: 'name', value: 'renamed', original: 'alpha' },
				{ field: 'mcVersion', value: '1.20.6', original: '1.21.1' },
				{ field: 'dockerImage', value: 'image:two', original: 'image:one' },
				{ field: 'memory', value: '2045', original: '2048' }
			],
			true,
			true
		),
		nextRestart('batch-7', 5)
	);

	assert.equal(serverFieldScheduling().available, true);
	assert.equal(calls.immediateCalls, 0, 'the immediate endpoint is never called');
	const request = calls.request;
	assert.equal(request.serverId, 'srv-1');
	assert.equal(request.window, ConfigApplyWindow.NEXT_RESTART);
	assert.equal(request.applyAtUnix, 0n);
	assert.equal(request.idleMinutes, 0);
	assert.equal(request.expectedBatchId, 'batch-7');
	assert.equal(request.expectedBatchRevision, 5n);
	assert.equal(request.patch.name, 'renamed');
	assert.equal(request.patch.mcVersion, '1.20.6');
	assert.equal(request.patch.dockerImage, 'image:two');
	assert.equal(request.patch.memory, 2045, 'the exact requested megabytes travel as a number');
	assert.equal(request.patch.modLoader, undefined, 'absent fields stay absent');
	assert.equal(request.patch.loaderVersion, undefined, 'a pin is not sent unless changed');
	assert.deepEqual(result, { batchId: 'batch-1', revision: 3 });
});

test('a mixed-version stage without a batch receipt stays unacknowledged', async () => {
	installServerStub({ staged: true });
	const result = await serverFieldScheduling().stage(
		intent([{ field: 'name', value: 'renamed', original: 'alpha' }], true, false),
		nextRestart('batch-1', 3)
	);
	assert.equal(
		result,
		undefined,
		'the caller keeps the reviewed identity instead of inventing a closed batch'
	);
});

test('memory outside the positive whole int32 range is refused before the RPC', async () => {
	for (const value of ['', '0', '-1', '+1', '1.5', '1e3', '2147483648', '9007199254740993']) {
		const calls = installServerStub();
		await assert.rejects(
			() =>
				serverFieldScheduling().stage(
					intent([{ field: 'memory', value, original: '2048' }], false, true),
					nextRestart('', 0)
				),
			(error: Error) =>
				/whole-number Memory \(MB\) value from 1 to 2147483647/i.test(error.message) &&
				/draft was kept/i.test(error.message)
		);
		assert.equal(
			calls.request.serverId,
			undefined,
			`${value === '' ? '<empty>' : value} never reaches the RPC`
		);
	}
});

test('the maximum positive int32 memory value still travels exactly', async () => {
	const calls = installServerStub();
	await serverFieldScheduling().stage(
		intent([{ field: 'memory', value: '2147483647', original: '2048' }], false, true),
		nextRestart('', 0)
	);
	assert.equal(calls.request.patch.memory, 2147483647);
});

test('a deliberate loader pin clear is sent as a present empty value', async () => {
	const calls = installServerStub();
	await serverFieldScheduling().stage(
		intent([{ field: 'loaderVersion', value: '', original: '0.16.5' }], false, true),
		nextRestart('', 0)
	);
	assert.equal(
		calls.request.patch.loaderVersion,
		'',
		'presence distinguishes a pin clear from an absent field'
	);
	assert.equal(calls.request.expectedBatchId, '', 'no reviewed batch is an explicit empty id');
	assert.equal(calls.request.expectedBatchRevision, 0n);
});

test('the catalog next-restart marker refuses a timed window before any RPC', async () => {
	const calls = installServerStub();
	await assert.rejects(
		() =>
			serverFieldScheduling().stage(
				intent([{ field: 'name', value: 'renamed', original: 'alpha' }], true, false),
				{
					window: { choice: 'at_time', applyAtUnix: 1_700_000_000, idleMinutes: 0 },
					expectedBatchId: 'batch-7',
					expectedRevision: 5
				}
			),
		(error: Error) =>
			/apply only on the next restart/i.test(error.message) && /draft was kept/i.test(error.message)
	);
	assert.equal(calls.request.serverId, undefined, 'the marker refusal happens before the RPC');
	assert.equal(calls.immediateCalls, 0, 'a refusal never falls back to an immediate apply');
});

test('a second stage reuses the reviewed batch id and revision fence', async () => {
	const calls = installServerStub({ staged: true, batch: { batchId: 'batch-7', revision: 6n } });
	const reviewed = nextRestart('batch-7', 5);

	await serverFieldScheduling().stage(
		intent([{ field: 'mcVersion', value: '1.20.6' }], false, true),
		reviewed
	);
	assert.equal(calls.request.expectedBatchId, 'batch-7');
	assert.equal(calls.request.expectedBatchRevision, 5n);

	await serverFieldScheduling().stage(
		intent([{ field: 'memory', value: '2048', original: '4096' }], false, true),
		{ ...reviewed, expectedRevision: 6 }
	);
	assert.equal(calls.request.expectedBatchId, 'batch-7', 'the same open batch is joined');
	assert.equal(calls.request.expectedBatchRevision, 6n, 'the refreshed revision is the next fence');
});

test('a timed or idle runtime window is refused before any RPC', async () => {
	for (const choice of ['at_time', 'idle'] as const) {
		const calls = installServerStub();
		await assert.rejects(
			() =>
				serverFieldScheduling().stage(
					intent([{ field: 'mcVersion', value: '1.20.6' }], false, true),
					{
						window: { choice, applyAtUnix: 1_700_000_000, idleMinutes: 9 },
						expectedBatchId: '',
						expectedRevision: 0
					}
				),
			/next restart/i
		);
		assert.equal(calls.request.serverId, undefined, 'nothing reaches the RPC');
		assert.equal(calls.immediateCalls, 0);
	}
});

test('an unsupported or invalid argument maps to a retained-draft message', async () => {
	installServerStub(
		{},
		new ConnectError('timed runtime changes are not supported', Code.InvalidArgument)
	);
	await assert.rejects(
		() =>
			serverFieldScheduling().stage(
				intent([{ field: 'mcVersion', value: '1.20.6' }], false, true),
				nextRestart('', 0)
			),
		(error: Error) => /next restart/i.test(error.message) && /draft was kept/i.test(error.message)
	);
});

test('a stale reviewed batch maps to a reload-and-review message', async () => {
	installServerStub(
		{},
		new ConnectError('update batch revision is stale', Code.FailedPrecondition)
	);
	await assert.rejects(
		() =>
			serverFieldScheduling().stage(
				intent([{ field: 'name', value: 'renamed' }], true, false),
				nextRestart('batch-1', 2)
			),
		(error: Error) =>
			/changed since you reviewed it/i.test(error.message) && /review it again/i.test(error.message)
	);
});

test('an incompatible existing window maps to a window-specific refusal', async () => {
	installServerStub(
		{},
		new ConnectError('runtime changes join only a next restart batch', Code.FailedPrecondition)
	);
	await assert.rejects(
		() =>
			serverFieldScheduling().stage(
				intent([{ field: 'mcVersion', value: '1.20.6' }], false, true),
				nextRestart('batch-2', 4)
			),
		(error: Error) => /next restart/i.test(error.message) && /draft was kept/i.test(error.message)
	);
});

test('a node capacity refusal names the specific limit and retains the draft', async () => {
	installServerStub(
		{},
		new ConnectError(
			'node local lacks memory capacity (allocated 2048 MB + requested 4096 MB > limit 4096 MB)',
			Code.ResourceExhausted
		)
	);
	await assert.rejects(
		() =>
			serverFieldScheduling().stage(
				intent([{ field: 'memory', value: '6144', original: '2048' }], false, true),
				nextRestart('', 0)
			),
		(error: Error) =>
			/This memory change cannot be scheduled/i.test(error.message) &&
			/lacks memory capacity/i.test(error.message) &&
			/draft was kept/i.test(error.message)
	);
});

test('a provider message that already ends in a period renders exactly one period', async () => {
	installServerStub(
		{},
		new ConnectError(
			'cannot verify memory capacity on node local: daemon unavailable.',
			Code.Unavailable
		)
	);
	await assert.rejects(
		() =>
			serverFieldScheduling().stage(
				intent([{ field: 'memory', value: '8192', original: '2048' }], false, true),
				nextRestart('', 0)
			),
		(error: Error) => {
			assert.equal(
				error.message,
				'Carbon Panel could not verify this change is safe: cannot verify memory capacity on node local: daemon unavailable. Your draft was kept and nothing was staged.'
			);
			return true;
		}
	);
});

test('an unverifiable node capacity includes the reason and retains the draft', async () => {
	installServerStub(
		{},
		new ConnectError(
			'cannot verify memory capacity on node local: daemon unavailable',
			Code.Unavailable
		)
	);
	await assert.rejects(
		() =>
			serverFieldScheduling().stage(
				intent([{ field: 'memory', value: '8192', original: '2048' }], false, true),
				nextRestart('', 0)
			),
		(error: Error) =>
			/could not verify this change is safe/i.test(error.message) &&
			/daemon unavailable/i.test(error.message) &&
			/draft was kept/i.test(error.message)
	);
});
