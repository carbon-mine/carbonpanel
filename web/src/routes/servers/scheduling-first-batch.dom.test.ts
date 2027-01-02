// SPDX-License-Identifier: MPL-2.0
// OSS-505: a new batch can start on Overview (typed runtime memory) and then
// take Configuration on the identity the first stage acknowledged, instead of
// re-submitting the original empty reviewed batch.
import test, { afterEach } from 'node:test';
import assert from 'node:assert/strict';
// @ts-expect-error -- Bun supplies this test-only module; the app tsconfig omits Bun types.
import { mock } from 'bun:test';
import '../../../test/dom-setup.mjs';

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

const toasts: string[] = [];
mock.module('svelte-sonner', () => ({
	toast: {
		error: (message: unknown) => toasts.push(`error:${String(message)}`),
		success: (message: unknown) => toasts.push(`success:${String(message)}`),
		info: (message: unknown) => toasts.push(`info:${String(message)}`)
	}
}));

const { mount, unmount } = await import('svelte');
const { createClassComponent } = await import('svelte/legacy');
const { create } = await import('@bufbuild/protobuf');
const { rpcClient } = await import('$lib/api/rpc-client');
const { ServerSchema, ServerStatus, ModLoader } =
	await import('$lib/proto/carbonpanel/v1/common_pb');
const { NodeSchema, NodeStatus } = await import('$lib/proto/carbonpanel/v1/node_pb');
const { ConfigApplyWindow, ConfigCategorySchema, ConfigPropertySchema } =
	await import('$lib/proto/carbonpanel/v1/config_pb');
const { default: ServerSettings } = await import('$lib/components/server-settings.svelte');
const { default: ServerConfiguration } =
	await import('$lib/components/server-configuration.svelte');
const { default: CarbonFloatingActionBar } =
	await import('$lib/components/carbon/CarbonFloatingActionBar.svelte');
const { dirtySectionEntries, dirtySections } = await import('$lib/stores/dirty-sections.svelte');
const { loadScheduledBatch, resetScheduledBatch, scheduledBatch } =
	await import('$lib/stores/scheduled-batch');
const { resetServerFieldSchedulingAdapter } =
	await import('$lib/features/servers/server-field-scheduling');
const { get } = await import('svelte/store');

const originalConfigClient = rpcClient.config;
const originalServerClient = rpcClient.server;
const originalNodeClient = rpcClient.node;
const originalMinecraftClient = rpcClient.minecraft;
afterEach(() => {
	(rpcClient as unknown as { config: typeof originalConfigClient }).config = originalConfigClient;
	(rpcClient as unknown as { server: typeof originalServerClient }).server = originalServerClient;
	(rpcClient as unknown as { node: typeof originalNodeClient }).node = originalNodeClient;
	(rpcClient as unknown as { minecraft: typeof originalMinecraftClient }).minecraft =
		originalMinecraftClient;
	resetServerFieldSchedulingAdapter();
	resetScheduledBatch();
	dirtySections.unregister('overview');
	dirtySections.unregister('configuration');
	toasts.length = 0;
});

const flush = async (ms = 80) => {
	await new Promise((resolve) => setTimeout(resolve, ms));
};

function config(value: string, extra: Record<string, string> = {}) {
	const properties = [
		create(ConfigPropertySchema, {
			key: 'motd',
			label: 'MOTD',
			value,
			type: 'text',
			required: false,
			system: false,
			ephemeral: false,
			envVar: 'MOTD',
			options: []
		})
	];
	for (const [key, fieldValue] of Object.entries(extra)) {
		properties.push(
			create(ConfigPropertySchema, {
				key,
				label: key.toUpperCase(),
				value: fieldValue,
				type: 'text',
				required: false,
				system: false,
				ephemeral: false,
				envVar: key.toUpperCase(),
				options: []
			})
		);
	}
	return [create(ConfigCategorySchema, { name: 'Gameplay', properties })];
}

function button(target: ParentNode, label: string): HTMLButtonElement | undefined {
	return Array.from(target.querySelectorAll('button')).find(
		(candidate) => candidate.textContent?.trim() === label
	) as HTMLButtonElement | undefined;
}

function dialog(title: string): HTMLElement | undefined {
	return Array.from(document.querySelectorAll<HTMLElement>('[role="dialog"]')).find(
		(candidate) => candidate.querySelector('h3')?.textContent?.trim() === title
	);
}

function editInput(target: HTMLElement, id: string, value: string) {
	const input = target.querySelector<HTMLInputElement>(`#${id}`);
	assert.ok(input, `${id} renders`);
	input.value = value;
	input.dispatchEvent(new InputEvent('input', { bubbles: true, composed: true }));
}

function editMotd(target: HTMLElement, value: string) {
	const input = target.querySelector<HTMLInputElement>('input[id$="-motd"]');
	assert.ok(input, 'the motd field renders');
	input.value = value;
	input.dispatchEvent(new InputEvent('input', { bubbles: true, composed: true }));
}

interface FakeBatch {
	open: boolean;
	batchId: string;
	window: number;
	applyAtUnix: bigint;
	idleMinutes: number;
	revision: bigint;
	items: Array<{ id: string; kind: string; action: string; summary: string }>;
}

function closedBatch(): FakeBatch {
	return {
		open: false,
		batchId: '',
		window: ConfigApplyWindow.UNSPECIFIED,
		applyAtUnix: 0n,
		idleMinutes: 0,
		revision: 0n,
		items: []
	};
}

const server = create(ServerSchema, {
	id: 'srv-1',
	name: 'overview-runner',
	status: ServerStatus.RUNNING,
	memory: 2048,
	mcVersion: '1.21.1',
	modLoader: ModLoader.VANILLA,
	dockerImage: 'image:one'
});

const localNode = create(NodeSchema, {
	id: 'local',
	name: 'local',
	host: 'unix:///var/run/docker.sock',
	status: NodeStatus.ONLINE,
	enabled: true,
	isLocal: true,
	availableMemoryMb: BigInt(8192),
	maxMemoryMb: BigInt(16384),
	allocatedMemoryMb: BigInt(2048)
});

function installOptions() {
	(rpcClient as unknown as { node: Record<string, unknown> }).node = {
		listNodes: async () => ({ nodes: [localNode] })
	};
	(rpcClient as unknown as { minecraft: Record<string, unknown> }).minecraft = {
		getMinecraftVersions: async () => ({ versions: [{ id: '1.21.1', type: 'release' }] }),
		getModLoaders: async () => ({ modloaders: [{ name: 'vanilla', displayName: 'Vanilla' }] }),
		getDockerImages: async () => ({ images: [{ tag: 'image:one', displayName: 'Image One' }] }),
		getLoaderVersions: async () => ({ versions: [] })
	};
}

test('Overview memory and Configuration start one batch on the acknowledged identity', async () => {
	installOptions();
	let live = 'live';
	let batch = closedBatch();
	const runtimeRequests: Array<Record<string, unknown>> = [];
	const configRequests: Array<Record<string, unknown>> = [];
	const immediateWrites: Array<Record<string, unknown>> = [];

	const assertReviewed = (request: Record<string, unknown>) => {
		const expectedId = String(request.expectedBatchId ?? '');
		const expectedRevision = Number(request.expectedBatchRevision ?? 0);
		if (batch.open) {
			assert.equal(expectedId, batch.batchId, 'the stage joins the open batch');
			assert.equal(expectedRevision, Number(batch.revision), 'the stage joins its revision');
		} else {
			assert.equal(expectedId, '', 'a new batch was reviewed as empty');
			assert.equal(expectedRevision, 0);
		}
	};

	const configClient = {
		getServerConfig: async () => ({ categories: config(live) }),
		getUpdateBatch: async () => ({ ...batch, items: [...batch.items] }),
		updateServerConfig: async (request: Record<string, unknown>) => {
			if (request.stage !== true) {
				immediateWrites.push(request);
				live = String((request.updates as Record<string, string>).motd ?? live);
				return { categories: config(live) };
			}
			assertReviewed(request);
			configRequests.push(request);
			if (!batch.open) {
				batch = {
					open: true,
					batchId: 'batch-1',
					window: Number(request.window),
					applyAtUnix: (request.applyAtUnix as bigint) ?? 0n,
					idleMinutes: (request.idleMinutes as number) ?? 0,
					revision: 5n,
					items: []
				};
			}
			batch = {
				...batch,
				items: [
					...batch.items,
					{
						id: 'config-1',
						kind: 'config',
						action: 'update',
						summary: `config: motd (${String((request.updates as Record<string, string>).motd)})`
					}
				]
			};
			return {
				categories: config(live),
				staged: true,
				batchId: batch.batchId,
				batchRevision: batch.revision
			};
		},
		discardUpdateBatch: async () => ({})
	};

	const serverClient = {
		stageServerRuntimeUpdate: async (request: Record<string, unknown>) => {
			assertReviewed(request);
			runtimeRequests.push(request);
			if (!batch.open) {
				batch = {
					open: true,
					batchId: 'batch-1',
					window: ConfigApplyWindow.NEXT_RESTART,
					applyAtUnix: 0n,
					idleMinutes: 0,
					revision: 5n,
					items: []
				};
			}
			batch = {
				...batch,
				items: [
					...batch.items,
					{
						id: 'runtime-1',
						kind: 'runtime',
						action: 'update',
						summary: `Memory: ${String((request.patch as { memory?: number }).memory)} MB`
					}
				]
			};
			return { staged: true, batch: { ...batch, items: [...batch.items] } };
		}
	};

	(rpcClient as unknown as { config: typeof configClient }).config = configClient;
	(rpcClient as unknown as { server: typeof serverClient }).server = serverClient;

	const settingsTarget = document.createElement('div');
	const configTarget = document.createElement('div');
	const barTarget = document.createElement('div');
	document.body.append(settingsTarget, configTarget, barTarget);
	const settingsUi = mount(ServerSettings as never, {
		target: settingsTarget,
		props: { server }
	});
	const configUi = createClassComponent({
		component: ServerConfiguration as never,
		target: configTarget,
		props: { server }
	});
	const barUi = mount(CarbonFloatingActionBar as never, {
		target: barTarget,
		props: { serverId: server.id }
	});

	const cleanup = () => {
		unmount(barUi);
		unmount(settingsUi);
		configUi.$destroy();
		settingsTarget.remove();
		configTarget.remove();
		barTarget.remove();
	};

	try {
		await flush();
		editInput(settingsTarget, 'memory', '2045');
		editMotd(configTarget, 'first scheduled');
		await flush(40);

		const dirty = get(dirtySectionEntries).filter((entry) => entry.isDirty());
		assert.deepEqual(
			dirty.map((entry) => entry.id),
			['overview', 'configuration'],
			'both sections are staged from one reviewed run'
		);
		assert.equal(runtimeRequests.length, 0, 'no stage is sent before the operator triggers it');
		assert.equal(configRequests.length, 0, 'no config stage is sent before the trigger');
		assert.equal(
			immediateWrites.length,
			0,
			'dirty drafts never write to the live config by themselves'
		);
		assert.equal(live, 'live', 'the running config is untouched before the trigger');

		// A memory-only draft is a restart-only plan: the bar must name it
		// exactly, never fall back to the generic label.
		const firstBatch = button(barTarget, 'Schedule for next restart');
		assert.ok(firstBatch, 'the memory-only draft is named as a next-restart plan');
		assert.equal(
			button(barTarget, 'Schedule changes'),
			undefined,
			'the restart-only plan never reads as a mixed plan'
		);
		firstBatch.click();
		await flush(120);
		const scheduleDialog = dialog('Schedule for next restart');
		assert.ok(scheduleDialog, 'the first-batch dialog is open');
		// Memory travels through the typed next-restart patch, so the dialog must
		// not offer a window that the runtime stage cannot honour.
		assert.equal(scheduleDialog.querySelector('input[value="at_time"]'), null);
		assert.equal(scheduleDialog.querySelector('input[value="idle"]'), null);
		button(scheduleDialog, 'Schedule for next restart')!.click();
		await flush(200);

		assert.equal(runtimeRequests.length, 1, 'Overview memory was the first stage');
		assert.equal(runtimeRequests[0].expectedBatchId, '');
		assert.equal(runtimeRequests[0].expectedBatchRevision, 0n);
		assert.equal(configRequests.length, 1, 'Configuration joined the same run');
		assert.equal(
			configRequests[0].expectedBatchId,
			'batch-1',
			'Configuration uses the batch the runtime mutation created'
		);
		assert.equal(
			configRequests[0].expectedBatchRevision,
			5n,
			'Configuration uses the revision the mutation acknowledged'
		);
		assert.deepEqual(
			get(dirtySectionEntries).filter((entry) => entry.isDirty()),
			[],
			'both staged sections are clean after the successful run'
		);
		assert.equal(immediateWrites.length, 0, 'scheduling never applies the live configuration');
		assert.equal(live, 'live', 'the scheduled motd is not written live');
		assert.equal(
			button(barTarget, 'Schedule for next restart'),
			undefined,
			'the staged plan no longer offers a first batch'
		);

		// The refreshed batch is now the append target for another draft.
		await loadScheduledBatch(server.id);
		editInput(settingsTarget, 'memory', '3072');
		editMotd(configTarget, 'second scheduled');
		await flush(40);
		assert.ok(button(barTarget, 'Add to scheduled batch'), 'the open batch offers an append');
		button(barTarget, 'Add to scheduled batch')!.click();
		await flush(200);

		assert.equal(runtimeRequests.length, 2, 'the append stages the memory draft');
		assert.equal(configRequests.length, 2, 'the append stages the configuration draft');
		assert.equal(runtimeRequests[1].expectedBatchId, 'batch-1');
		assert.equal(
			configRequests[1].expectedBatchId,
			'batch-1',
			'the append keeps the reviewed batch'
		);
		assert.equal(configRequests[1].expectedBatchRevision, 5n);
		assert.equal(immediateWrites.length, 0, 'the append also stays staged');
		assert.equal(live, 'live', 'the second draft is not written live either');
	} finally {
		cleanup();
	}
});

test('an open batch on another window refuses a runtime draft and keeps it dirty', async () => {
	installOptions();
	const live = 'live';
	const batch: FakeBatch = {
		open: true,
		batchId: 'batch-timed',
		window: ConfigApplyWindow.AT_TIME,
		applyAtUnix: 1_800_000_000n,
		idleMinutes: 0,
		revision: 2n,
		items: [{ id: 'config-1', kind: 'config', action: 'update', summary: 'config: motd (live)' }]
	};
	const runtimeRequests: Array<Record<string, unknown>> = [];
	const configRequests: Array<Record<string, unknown>> = [];

	(rpcClient as unknown as { config: Record<string, unknown> }).config = {
		getServerConfig: async () => ({ categories: config(live) }),
		getUpdateBatch: async () => ({ ...batch, items: [...batch.items] }),
		updateServerConfig: async (request: Record<string, unknown>) => {
			configRequests.push(request);
			return { categories: config(live), staged: true };
		},
		discardUpdateBatch: async () => ({})
	};
	(rpcClient as unknown as { server: Record<string, unknown> }).server = {
		stageServerRuntimeUpdate: async (request: Record<string, unknown>) => {
			runtimeRequests.push(request);
			return { staged: true, batch };
		}
	};

	const settingsTarget = document.createElement('div');
	const barTarget = document.createElement('div');
	document.body.append(settingsTarget, barTarget);
	const settingsUi = mount(ServerSettings as never, {
		target: settingsTarget,
		props: { server }
	});
	const barUi = mount(CarbonFloatingActionBar as never, {
		target: barTarget,
		props: { serverId: server.id }
	});

	try {
		await flush();
		editInput(settingsTarget, 'memory', '4096');
		await flush(40);
		assert.equal(
			button(barTarget, 'Schedule for next restart'),
			undefined,
			'an open batch never offers a second first batch'
		);
		const add = button(barTarget, 'Add to scheduled batch');
		assert.ok(add, 'the open batch offers an append');
		add.click();
		await flush(120);

		assert.equal(
			runtimeRequests.length,
			0,
			'the runtime draft is not retargeted onto a timed batch'
		);
		assert.equal(configRequests.length, 0);
		const failure = toasts.find((entry) => entry.startsWith('error:'));
		assert.ok(failure, 'the refusal is reported once');
		assert.match(failure, /Next restart/);
		assert.equal(
			get(dirtySectionEntries).some((entry) => entry.id === 'overview' && entry.isDirty()),
			true,
			'the refused runtime draft stays live'
		);
	} finally {
		unmount(barUi);
		unmount(settingsUi);
		settingsTarget.remove();
		barTarget.remove();
	}
});

test('foreign and stale stage acknowledgements refuse the rest of the run', async () => {
	installOptions();
	const live = 'live';
	const batch: FakeBatch = {
		open: true,
		batchId: 'batch-reviewed',
		window: ConfigApplyWindow.NEXT_RESTART,
		applyAtUnix: 0n,
		idleMinutes: 0,
		revision: 7n,
		items: [{ id: 'config-1', kind: 'config', action: 'update', summary: 'config: motd (live)' }]
	};
	const runtimeRequests: Array<Record<string, unknown>> = [];
	const configRequests: Array<Record<string, unknown>> = [];
	const immediateWrites: Array<Record<string, unknown>> = [];
	let acknowledgement: 'foreign' | 'stale' = 'foreign';

	(rpcClient as unknown as { config: Record<string, unknown> }).config = {
		getServerConfig: async () => ({ categories: config(live) }),
		getUpdateBatch: async () => ({ ...batch, items: [...batch.items] }),
		updateServerConfig: async (request: Record<string, unknown>) => {
			if (request.stage === true) {
				configRequests.push(request);
				return { categories: config(live), staged: true };
			}
			immediateWrites.push(request);
			return { categories: config(live) };
		},
		discardUpdateBatch: async () => ({})
	};
	(rpcClient as unknown as { server: Record<string, unknown> }).server = {
		stageServerRuntimeUpdate: async (request: Record<string, unknown>) => {
			runtimeRequests.push(request);
			return {
				staged: true,
				batch: {
					...batch,
					batchId: acknowledgement === 'foreign' ? 'batch-other' : batch.batchId,
					revision: acknowledgement === 'foreign' ? 9n : 6n,
					items: [...batch.items]
				}
			};
		}
	};

	const settingsTarget = document.createElement('div');
	const configTarget = document.createElement('div');
	const barTarget = document.createElement('div');
	document.body.append(settingsTarget, configTarget, barTarget);
	const settingsUi = mount(ServerSettings as never, {
		target: settingsTarget,
		props: { server }
	});
	const configUi = createClassComponent({
		component: ServerConfiguration as never,
		target: configTarget,
		props: { server }
	});
	const barUi = mount(CarbonFloatingActionBar as never, {
		target: barTarget,
		props: { serverId: server.id }
	});

	try {
		await flush();
		editInput(settingsTarget, 'memory', '4096');
		editMotd(configTarget, 'must stay staged');
		await flush(40);
		assert.deepEqual(
			get(dirtySectionEntries)
				.filter((entry) => entry.isDirty())
				.map((entry) => entry.id),
			['overview', 'configuration'],
			'both drafts start dirty against the reviewed batch'
		);

		const firstAdd = button(barTarget, 'Add to scheduled batch');
		assert.ok(firstAdd, 'the reviewed batch offers an append');
		firstAdd.click();
		await flush(160);

		assert.equal(runtimeRequests.length, 1, 'the first section is sent');
		assert.equal(runtimeRequests[0].expectedBatchId, 'batch-reviewed');
		assert.equal(runtimeRequests[0].expectedBatchRevision, 7n);
		assert.equal(configRequests.length, 0, 'the foreign acknowledgement stops the run');
		assert.match(
			toasts.find((entry) => entry.startsWith('error:')) ?? '',
			/different scheduled batch/
		);
		assert.equal(
			get(dirtySectionEntries).some((entry) => entry.id === 'configuration' && entry.isDirty()),
			true,
			'the other draft remains for a reviewed retry'
		);
		assert.equal(immediateWrites.length, 0, 'a refusal never applies the live configuration');
		assert.equal(live, 'live');

		// The runtime stage itself succeeded, so dirty Overview again to put it
		// first in the next run; Configuration intentionally stayed dirty.
		editInput(settingsTarget, 'memory', '6144');
		await flush(40);
		acknowledgement = 'stale';
		const secondAdd = button(barTarget, 'Add to scheduled batch');
		assert.ok(secondAdd, 'the reviewed batch still offers the retry');
		secondAdd.click();
		await flush(160);

		assert.equal(runtimeRequests.length, 2, 'the reviewed retry is sent');
		assert.equal(configRequests.length, 0, 'the stale acknowledgement also stops the run');
		assert.match(
			toasts.find((entry) => entry.startsWith('error:') && /older schedule/.test(entry)) ?? '',
			/older schedule revision/
		);
		assert.equal(
			get(dirtySectionEntries).some((entry) => entry.id === 'configuration' && entry.isDirty()),
			true,
			'the other draft survives the stale refusal too'
		);
		assert.equal(immediateWrites.length, 0, 'the stale refusal never writes live');
		assert.equal(live, 'live');
	} finally {
		unmount(barUi);
		unmount(settingsUi);
		configUi.$destroy();
		settingsTarget.remove();
		configTarget.remove();
		barTarget.remove();
	}
});

test('a final append that reverts live memory closes the batch and reports success', async () => {
	installOptions();
	const live = 'live';
	const liveMemory = 2048;
	let stagedMemory: number | null = null;
	let batch: FakeBatch = closedBatch();
	const runtimeRequests: Array<Record<string, unknown>> = [];
	const configWrites: Array<Record<string, unknown>> = [];

	(rpcClient as unknown as { config: Record<string, unknown> }).config = {
		getServerConfig: async () => ({ categories: config(live) }),
		getUpdateBatch: async () => ({ ...batch, items: [...batch.items] }),
		updateServerConfig: async (request: Record<string, unknown>) => {
			configWrites.push(request);
			return { categories: config(live) };
		},
		discardUpdateBatch: async () => ({})
	};
	(rpcClient as unknown as { server: Record<string, unknown> }).server = {
		stageServerRuntimeUpdate: async (request: Record<string, unknown>) => {
			const memory = (request.patch as { memory?: number }).memory;
			const expectedId = String(request.expectedBatchId ?? '');
			const expectedRevision = Number(request.expectedBatchRevision ?? 0);
			if (stagedMemory === null) {
				assert.equal(expectedId, '', 'the first stage starts an empty reviewed batch');
				assert.equal(expectedRevision, 0);
			} else {
				assert.equal(expectedId, 'batch-runtime', 'the revert joins the reviewed batch');
				assert.equal(expectedRevision, 8);
			}
			runtimeRequests.push(request);
			if (memory === liveMemory && stagedMemory !== null) {
				// The real full revert returns the only staged field to its live
				// value, drops the last item and closes the batch. The backend then
				// acknowledges it with an empty batch.
				stagedMemory = null;
				batch = closedBatch();
				return { staged: false, batch: closedBatch() };
			}
			stagedMemory = memory ?? null;
			if (!batch.open) {
				batch = {
					open: true,
					batchId: 'batch-runtime',
					window: ConfigApplyWindow.NEXT_RESTART,
					applyAtUnix: 0n,
					idleMinutes: 0,
					revision: 8n,
					items: []
				};
			}
			batch = {
				...batch,
				items: [
					{
						id: 'runtime-1',
						kind: 'runtime',
						action: 'update',
						summary: `Memory: ${String(memory)} MB`
					}
				]
			};
			return { staged: true, batch: { ...batch, items: [...batch.items] } };
		}
	};

	const settingsTarget = document.createElement('div');
	const barTarget = document.createElement('div');
	document.body.append(settingsTarget, barTarget);
	const settingsUi = mount(ServerSettings as never, {
		target: settingsTarget,
		props: { server }
	});
	const barUi = mount(CarbonFloatingActionBar as never, {
		target: barTarget,
		props: { serverId: server.id }
	});

	try {
		await flush();
		const overview = get(dirtySectionEntries).find((entry) => entry.id === 'overview');
		assert.ok(overview);

		// Stage 2045 first so the section baseline is the staged value and the
		// live 2048 becomes a genuine revert draft rather than an unchanged field.
		editInput(settingsTarget, 'memory', '2045');
		await flush(40);
		assert.equal(overview.isDirty(), true);
		await overview.schedule!({ choice: 'next_restart', applyAtUnix: 0, idleMinutes: 0 }, 0, '', {
			silent: true
		});
		await flush();
		assert.equal(runtimeRequests.length, 1, 'the staged 2045 change was sent');
		assert.equal((runtimeRequests[0].patch as { memory?: number }).memory, 2045);
		assert.equal(stagedMemory, 2045);
		assert.equal(overview.isDirty(), false, 'the staged value becomes the section baseline');

		await loadScheduledBatch(server.id);
		await flush();

		editInput(settingsTarget, 'memory', '2048');
		await flush(40);
		assert.equal(overview.isDirty(), true, 'restoring the live value is a new draft');
		const add = button(barTarget, 'Add to scheduled batch');
		assert.ok(add, 'the reviewed runtime batch offers an append');
		add.click();
		await flush(200);

		assert.equal(runtimeRequests.length, 2, 'the revert is sent once');
		assert.equal(
			(runtimeRequests[1].patch as { memory?: number }).memory,
			2048,
			'the outbound patch restores the live memory, not the staged value'
		);
		assert.equal(stagedMemory, null, 'the batch item was reverted');
		assert.deepEqual(
			toasts.filter((entry) => entry.startsWith('error:')),
			[],
			'a legitimate final close is not reported as a failure'
		);
		assert.ok(
			toasts.includes('success:Added to the scheduled batch'),
			'the successful close reports the append result'
		);
		assert.deepEqual(
			get(dirtySectionEntries).filter((entry) => entry.isDirty()),
			[],
			'the reverted draft is clean after the successful close'
		);
		assert.equal(get(scheduledBatch).open, false, 'the refreshed schedule is closed');
		assert.equal(get(scheduledBatch).loaded, true, 'the closed schedule read is settled');
		assert.deepEqual(get(scheduledBatch).items, [], 'the closed batch retains no reverted item');
		assert.equal(button(barTarget, 'Add to scheduled batch'), undefined);
		assert.equal(configWrites.length, 0, 'the close never writes the live configuration');
		assert.equal(live, 'live');
	} finally {
		unmount(barUi);
		unmount(settingsUi);
		settingsTarget.remove();
		barTarget.remove();
	}
});
