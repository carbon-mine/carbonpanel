// SPDX-License-Identifier: MPL-2.0
// Cross-tab acceptance for one scheduled batch: the dashboard card is shared
// chrome, so Overview, Configuration and Routing must review the same batch,
// see one window change, remove single items and the whole batch, and surface
// a domain refusal without losing the untouched items.
import test, { after, afterEach } from 'node:test';
import assert from 'node:assert/strict';
// @ts-expect-error -- Bun supplies this test-only module; the app tsconfig omits Bun types.
import { mock } from 'bun:test';
import { create } from '@bufbuild/protobuf';
import { derived, writable } from 'svelte/store';
import {
	GetDockerImagesResponseSchema,
	GetLoaderVersionsResponseSchema,
	GetMinecraftVersionsResponseSchema,
	GetModLoadersResponseSchema
} from '$lib/proto/carbonpanel/v1/minecraft_pb';
import { ListNodesResponseSchema } from '$lib/proto/carbonpanel/v1/node_pb';
import {
	GetProxyRoutesResponseSchema,
	GetServerRoutingResponseSchema,
	GetProxyStatusResponseSchema
} from '$lib/proto/carbonpanel/v1/proxy_pb';
import { ConfigApplyWindow } from '$lib/proto/carbonpanel/v1/config_pb';
import '../../../test/dom-setup.mjs';

mock.module('paneforge', () => ({
	Pane: function Pane() {},
	PaneGroup: function PaneGroup() {},
	PaneResizer: function PaneResizer() {}
}));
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
	page: {
		url: new URL('http://localhost/servers/srv-cross-tab'),
		params: { id: 'srv-cross-tab' },
		data: {},
		state: {}
	}
}));
mock.module('svelte-sonner', () => ({
	toast: {
		success: () => {},
		error: () => {},
		info: () => {},
		warning: () => {},
		message: () => {},
		loading: () => {},
		dismiss: () => {},
		promise: () => {}
	}
}));

const { ServerStatus, ModLoader } = await import('$lib/proto/carbonpanel/v1/common_pb');
const server = {
	id: 'srv-cross-tab',
	name: 'Cross tab',
	description: 'One batch across the editable tabs',
	createdAt: { seconds: 1n, nanos: 0 },
	status: ServerStatus.STOPPED,
	modLoader: ModLoader.VANILLA,
	containerId: 'container-1',
	port: 25565,
	maxPlayers: 20,
	memory: 4096,
	playersOnline: 0,
	tps: 0,
	joinObservationKind: 'live',
	resourceEnforcement: undefined
};

const originalStoresModule = { ...(await import('$lib/stores/servers')) };
const serversStore = writable([server]);
mock.module('$lib/stores/servers', () => ({
	serversStore,
	runningServers: derived(serversStore, () => []),
	stoppedServers: derived(serversStore, (entries) => entries),
	pausedServers: derived(serversStore, () => []),
	deepsleepServers: derived(serversStore, () => []),
	activitySortedServers: serversStore,
	sortServersByActivity: (entries: unknown[]) => entries,
	serverInventory: {
		watch: () => () => {},
		load: async () => server,
		generation: () => 1
	},
	serverActions: { perform: async () => ({ kind: 'applied' }) }
}));

const { mount, unmount } = await import('svelte');
const { rpcClient } = await import('$lib/api/rpc-client');
const { displayPreferences } = await import('$lib/display-preferences.svelte');
const { resetScheduledBatch } = await import('$lib/stores/scheduled-batch');
const { default: ServerDetailPage } = await import('./[id]/+page.svelte');

const originalConfig = rpcClient.config;
const originalProxy = {
	getProxyStatus: rpcClient.proxy.getProxyStatus,
	getServerRouting: rpcClient.proxy.getServerRouting,
	getProxyRoutes: rpcClient.proxy.getProxyRoutes
};
const originalNodeListNodes = rpcClient.node.listNodes;
const originalMinecraft = {
	getMinecraftVersions: rpcClient.minecraft.getMinecraftVersions,
	getModLoaders: rpcClient.minecraft.getModLoaders,
	getDockerImages: rpcClient.minecraft.getDockerImages,
	getLoaderVersions: rpcClient.minecraft.getLoaderVersions
};

rpcClient.proxy.getProxyStatus = async () =>
	create(GetProxyStatusResponseSchema, { enabled: false, baseUrl: '' });
rpcClient.proxy.getServerRouting = async () =>
	create(GetServerRoutingResponseSchema, { proxyHostname: '' });
rpcClient.proxy.getProxyRoutes = async () => create(GetProxyRoutesResponseSchema, { routes: [] });
rpcClient.node.listNodes = async () => create(ListNodesResponseSchema, { nodes: [] });
rpcClient.minecraft.getMinecraftVersions = async () =>
	create(GetMinecraftVersionsResponseSchema, { versions: [], latest: '1.21.1' });
rpcClient.minecraft.getModLoaders = async () =>
	create(GetModLoadersResponseSchema, { modloaders: [] });
rpcClient.minecraft.getDockerImages = async () =>
	create(GetDockerImagesResponseSchema, { images: [] });
rpcClient.minecraft.getLoaderVersions = async () =>
	create(GetLoaderVersionsResponseSchema, { versions: [] });
displayPreferences.setMetricsExpanded(false);

const flush = async (ms = 120) => {
	await new Promise((resolve) => setTimeout(resolve, ms));
};

interface FakeItem {
	id: string;
	kind: string;
	action: string;
	summary: string;
}

interface FakeBatch {
	open: boolean;
	batchId: string;
	window: ConfigApplyWindow;
	applyAtUnix: bigint;
	idleMinutes: number;
	revision: bigint;
	items: FakeItem[];
}

interface DiscardRequest {
	itemId: string;
	expectedBatchId: string;
	expectedBatchRevision: bigint;
}

interface WindowRequest {
	window: ConfigApplyWindow;
	idleMinutes: number;
	applyAtUnix: bigint;
	expectedBatchId: string;
	expectedBatchRevision: bigint;
}

/**
 * A stateful fake of the shared batch RPCs. Config-only access is the review
 * operator here: a batch that contains a runtime item refuses item and
 * whole-batch removal, mirroring update_batch.go's runtime-domain check.
 */
function batchClient(options: { initial: FakeBatch; runtimeAccess?: boolean }) {
	let batch = structuredClone(options.initial);
	const runtimeAccess = options.runtimeAccess ?? true;
	const discards: DiscardRequest[] = [];
	const windowUpdates: WindowRequest[] = [];

	const permissionRefusal = () =>
		new Error('[permission_denied] Runtime changes require server runtime access.');

	const staleRefusal = () =>
		new Error('[failed_precondition] The scheduled batch changed since it was reviewed.');

	const verifyReviewed = (expectedBatchId: string, expectedBatchRevision: bigint) => {
		if (
			!batch.open ||
			expectedBatchId !== batch.batchId ||
			expectedBatchRevision !== batch.revision
		) {
			throw staleRefusal();
		}
	};

	const client = {
		getServerConfig: async () => ({ categories: [] }),
		getUpdateBatch: async () => ({
			...batch,
			applyAtUnix: batch.applyAtUnix,
			items: batch.items.map((item) => ({ ...item }))
		}),
		updateServerConfig: async (request: Record<string, unknown>) => {
			if (!request.updateBatchWindow) return { categories: [] };
			const expectedBatchId = String(request.expectedBatchId ?? '');
			const expectedBatchRevision = (request.expectedBatchRevision as bigint) ?? 0n;
			verifyReviewed(expectedBatchId, expectedBatchRevision);
			const window = request.window as ConfigApplyWindow;
			if (
				batch.items.some((item) => item.kind === 'runtime') &&
				window !== ConfigApplyWindow.NEXT_RESTART
			) {
				throw permissionRefusal();
			}
			windowUpdates.push({
				window,
				idleMinutes: Number(request.idleMinutes ?? 0),
				applyAtUnix: (request.applyAtUnix as bigint) ?? 0n,
				expectedBatchId,
				expectedBatchRevision
			});
			batch = {
				...batch,
				window,
				applyAtUnix: (request.applyAtUnix as bigint) ?? 0n,
				idleMinutes: Number(request.idleMinutes ?? 0),
				revision: batch.revision + 1n
			};
			return { categories: [] };
		},
		discardUpdateBatch: async (request: {
			itemId: string;
			expectedBatchId: string;
			expectedBatchRevision: bigint;
		}) => {
			verifyReviewed(request.expectedBatchId, request.expectedBatchRevision);
			const hasRuntime = batch.items.some((item) => item.kind === 'runtime');
			const target = request.itemId
				? batch.items.find((item) => item.id === request.itemId)
				: undefined;
			if (!runtimeAccess && (hasRuntime || target?.kind === 'runtime')) {
				throw permissionRefusal();
			}
			discards.push({
				itemId: request.itemId,
				expectedBatchId: request.expectedBatchId,
				expectedBatchRevision: request.expectedBatchRevision
			});
			const remaining = request.itemId
				? batch.items.filter((item) => item.id !== request.itemId)
				: [];
			batch = remaining.length
				? { ...batch, items: remaining, revision: batch.revision + 1n }
				: {
						...batch,
						open: false,
						batchId: '',
						window: ConfigApplyWindow.UNSPECIFIED,
						applyAtUnix: 0n,
						idleMinutes: 0,
						revision: 0n,
						items: []
					};
			return {};
		}
	};

	return {
		client,
		discards,
		windowUpdates,
		state: () => batch
	};
}

function button(target: ParentNode, label: string): HTMLButtonElement | undefined {
	return Array.from(target.querySelectorAll('button')).find(
		(candidate) => candidate.textContent?.trim() === label
	) as HTMLButtonElement | undefined;
}

function dialog(): HTMLElement | null {
	return document.querySelector<HTMLElement>('[role="dialog"]');
}

function tab(root: HTMLElement, label: string): HTMLButtonElement {
	const found = Array.from(root.querySelectorAll<HTMLButtonElement>('[role="tab"]')).find(
		(candidate) => candidate.textContent?.trim() === label
	);
	assert.ok(found, `the ${label} tab renders`);
	return found;
}

function selectTab(root: HTMLElement, label: string) {
	tab(root, label).click();
}

function removeControl(target: ParentNode, summary: string): HTMLButtonElement {
	const found = target.querySelector<HTMLButtonElement>(
		`button[aria-label="Remove scheduled change: ${summary}"]`
	);
	assert.ok(found, `the review row for ${summary} has a remove control`);
	return found;
}

async function openReview(root: HTMLElement): Promise<HTMLElement> {
	const review = button(root, 'Review schedule');
	assert.ok(review, 'the shared card offers Review schedule');
	review.focus();
	review.click();
	await flush(80);
	const open = dialog();
	assert.ok(open, 'the review dialog opens');
	return open;
}

function scheduledCard(root: HTMLElement): HTMLElement {
	const card = root.querySelector<HTMLElement>('[data-testid="scheduled-changes"]');
	assert.ok(card, 'the shared scheduled card renders');
	return card;
}

function assertTabSelected(root: HTMLElement, label: string) {
	assert.equal(
		root.querySelector('[role="tab"][aria-selected="true"]')?.textContent?.trim(),
		label,
		`${label} is the selected tab`
	);
}

let mounted: ReturnType<typeof mount> | null = null;
let target: HTMLElement | null = null;

async function mountPage() {
	target = document.createElement('div');
	document.body.appendChild(target);
	mounted = mount(ServerDetailPage, { target });
	await flush(200);
	assert.ok(
		target.querySelector('[data-testid="showcase-server-detail"]'),
		'the server route renders with its shared batch read settled'
	);
	return target;
}

afterEach(async () => {
	if (mounted) {
		await unmount(mounted);
		mounted = null;
	}
	target?.remove();
	target = null;
	serversStore.set([server]);
	resetScheduledBatch();
});

after(() => {
	mock.module('$lib/stores/servers', () => originalStoresModule);
	(rpcClient as unknown as { config: typeof originalConfig }).config = originalConfig;
	rpcClient.proxy.getProxyStatus = originalProxy.getProxyStatus;
	rpcClient.proxy.getServerRouting = originalProxy.getServerRouting;
	rpcClient.proxy.getProxyRoutes = originalProxy.getProxyRoutes;
	rpcClient.node.listNodes = originalNodeListNodes;
	rpcClient.minecraft.getMinecraftVersions = originalMinecraft.getMinecraftVersions;
	rpcClient.minecraft.getModLoaders = originalMinecraft.getModLoaders;
	rpcClient.minecraft.getDockerImages = originalMinecraft.getDockerImages;
	rpcClient.minecraft.getLoaderVersions = originalMinecraft.getLoaderVersions;
});

test('one batch is reviewed on Overview, Configuration and Routing and its window change is seen everywhere', async () => {
	const applyAt = BigInt(Math.floor(Date.now() / 1000) + 86_400);
	const fake = batchClient({
		initial: {
			open: true,
			batchId: 'batch-cross',
			window: ConfigApplyWindow.AT_TIME,
			applyAtUnix: applyAt,
			idleMinutes: 0,
			revision: 1n,
			items: [
				{ id: 'config-1', kind: 'config', action: 'update', summary: 'config: motd (A)' },
				{ id: 'config-2', kind: 'config', action: 'update', summary: 'config: difficulty (hard)' }
			]
		}
	});
	(rpcClient as unknown as { config: typeof fake.client }).config = fake.client;

	const root = await mountPage();
	assertTabSelected(root, 'Overview');
	assert.match(scheduledCard(root).textContent ?? '', /2\s+changes waiting/);
	assert.notEqual(
		scheduledCard(root).querySelector('[data-testid="scheduled-window"]')?.textContent?.trim(),
		'Next restart'
	);

	for (const label of ['Overview', 'Configuration', 'Routing']) {
		selectTab(root, label);
		await flush(160);
		assertTabSelected(root, label);
		const review = await openReview(root);
		await flush(60);
		assert.match(review.textContent ?? '', /Changes in this schedule/);
		assert.match(review.textContent ?? '', /config: motd \(A\)/, `review on ${label}`);
		assert.match(review.textContent ?? '', /config: difficulty \(hard\)/, `review on ${label}`);
		assert.equal(
			review.querySelectorAll('[data-remove-id]').length,
			2,
			`both reviewed rows are removable from ${label}`
		);
		button(review, 'Cancel')!.click();
		await flush(160);
		assert.equal(dialog(), null, 'the review closes between tabs');
	}

	// Change the window once while Routing owns the active tab.
	selectTab(root, 'Routing');
	await flush(160);
	const review = await openReview(root);
	await flush(60);
	(review.querySelector('input[type="radio"][value="idle"]') as HTMLInputElement).click();
	await flush(20);
	const idle = review.querySelector('input[type="number"]') as HTMLInputElement;
	idle.value = '7';
	idle.dispatchEvent(new InputEvent('input', { bubbles: true, composed: true }));
	await flush(20);
	button(review, 'Save schedule')!.click();
	await flush(200);

	assert.equal(fake.windowUpdates.length, 1, 'the shared batch window is written once');
	assert.deepEqual(
		{ ...fake.windowUpdates[0] },
		{
			window: ConfigApplyWindow.IDLE,
			idleMinutes: 7,
			applyAtUnix: 0n,
			expectedBatchId: 'batch-cross',
			expectedBatchRevision: 1n
		}
	);
	assert.equal(fake.state().revision, 2n);

	for (const label of ['Overview', 'Configuration', 'Routing']) {
		selectTab(root, label);
		await flush(160);
		assertTabSelected(root, label);
		const card = scheduledCard(root);
		assert.equal(
			card.querySelector('[data-testid="scheduled-window"]')?.textContent?.trim(),
			'When empty',
			`the one window change is visible on ${label}`
		);
		assert.match(card.textContent ?? '', /After 7 idle minutes/, `window detail on ${label}`);
		assert.match(card.textContent ?? '', /2\s+changes waiting/, `items unchanged on ${label}`);
	}
});

test('a single item and then the whole batch are removed across Configuration, Overview and Routing', async () => {
	const fake = batchClient({
		initial: {
			open: true,
			batchId: 'batch-remove',
			window: ConfigApplyWindow.NEXT_RESTART,
			applyAtUnix: 0n,
			idleMinutes: 0,
			revision: 1n,
			items: [
				{ id: 'config-1', kind: 'config', action: 'update', summary: 'config: motd (A)' },
				{ id: 'mod-1', kind: 'mod', action: 'install', summary: 'installed.jar' }
			]
		}
	});
	(rpcClient as unknown as { config: typeof fake.client }).config = fake.client;

	const root = await mountPage();

	selectTab(root, 'Configuration');
	await flush(160);
	let review = await openReview(root);
	await flush(60);
	removeControl(review, 'config: motd (A)').click();
	await flush(40);
	const itemConfirm = review.querySelector('[role="group"][aria-label="Remove Configuration?"]');
	assert.ok(itemConfirm, 'the shared row asks before removing from Configuration');
	button(itemConfirm as HTMLElement, 'Remove change')!.click();
	await flush(200);

	assert.equal(fake.discards.length, 1);
	assert.deepEqual(
		{ ...fake.discards[0] },
		{
			itemId: 'config-1',
			expectedBatchId: 'batch-remove',
			expectedBatchRevision: 1n
		},
		'the reviewed batch identity travels with the single-item removal'
	);
	assert.match(scheduledCard(root).textContent ?? '', /1\s+change waiting/);
	assert.match(review.textContent ?? '', /installed.jar/, 'the untouched item remains reviewed');
	button(review, 'Cancel')!.click();
	await flush(160);

	selectTab(root, 'Overview');
	await flush(160);
	assertTabSelected(root, 'Overview');
	assert.match(scheduledCard(root).textContent ?? '', /1\s+change waiting/);
	review = await openReview(root);
	await flush(60);
	assert.match(review.textContent ?? '', /installed.jar/);
	assert.doesNotMatch(review.textContent ?? '', /config: motd \(A\)/);
	button(review, 'Cancel')!.click();
	await flush(160);

	selectTab(root, 'Routing');
	await flush(160);
	review = await openReview(root);
	await flush(60);
	button(review, 'Delete scheduled batch')!.click();
	await flush(40);
	const batchConfirm = review.querySelector(
		'[role="group"][aria-label="Delete the scheduled batch?"]'
	);
	assert.ok(batchConfirm, 'the shared batch asks before deletion from Routing');
	button(batchConfirm as HTMLElement, 'Delete batch')!.click();
	await flush(200);

	assert.equal(fake.discards.length, 2);
	assert.deepEqual(
		{ ...fake.discards[1] },
		{
			itemId: '',
			expectedBatchId: 'batch-remove',
			expectedBatchRevision: 2n
		},
		'the whole-batch removal uses the revision after the item removal'
	);
	assert.match(review.textContent ?? '', /No scheduled changes remain/);
	button(review, 'Close')!.click();
	await flush(160);

	for (const label of ['Routing', 'Overview', 'Configuration']) {
		selectTab(root, label);
		await flush(160);
		assertTabSelected(root, label);
		assert.equal(
			root.querySelector('[data-testid="scheduled-card-slot"]')?.hasAttribute('hidden'),
			true,
			`the shared card stays hidden on ${label} after the batch is gone`
		);
		assert.equal(root.querySelector('[data-testid="scheduled-changes"]'), null);
	}
});

test('a mixed-domain batch refuses runtime removal from Configuration and Routing and keeps untouched items', async () => {
	const fake = batchClient({
		runtimeAccess: false,
		initial: {
			open: true,
			batchId: 'batch-mixed',
			window: ConfigApplyWindow.NEXT_RESTART,
			applyAtUnix: 0n,
			idleMinutes: 0,
			revision: 3n,
			items: [
				{ id: 'runtime-1', kind: 'runtime', action: 'update', summary: 'Memory: 2045 MB' },
				{ id: 'config-1', kind: 'config', action: 'update', summary: 'config: motd (A)' }
			]
		}
	});
	(rpcClient as unknown as { config: typeof fake.client }).config = fake.client;

	const root = await mountPage();

	selectTab(root, 'Configuration');
	await flush(160);
	let review = await openReview(root);
	await flush(60);
	assert.match(review.textContent ?? '', /Runtime/, 'the runtime item keeps its domain label');
	assert.match(review.textContent ?? '', /Memory: 2045 MB/);
	assert.match(review.textContent ?? '', /config: motd \(A\)/);
	assert.ok(
		review.querySelector('[data-testid="runtime-window-note"]'),
		'a mixed runtime batch is locked to Next restart'
	);
	assert.equal(review.querySelector('input[value="idle"]'), null);
	assert.equal(review.querySelector('input[value="at_time"]'), null);

	removeControl(review, 'Memory: 2045 MB').click();
	await flush(40);
	let confirm = review.querySelector('[role="group"][aria-label="Remove Runtime?"]');
	assert.ok(confirm, 'the runtime row asks before removal');
	button(confirm as HTMLElement, 'Remove change')!.click();
	await flush(200);

	let alert = review.querySelector('[role="alert"]');
	assert.ok(alert, 'the runtime refusal is shown inline on Configuration');
	assert.match(alert.textContent ?? '', /require server runtime access/i);
	assert.match(review.textContent ?? '', /Memory: 2045 MB/, 'the refused runtime item is intact');
	assert.match(review.textContent ?? '', /config: motd \(A\)/, 'the config item is untouched');
	assert.match(scheduledCard(root).textContent ?? '', /2\s+changes waiting/);

	// The same config-only review cannot remove the whole mixed batch.
	button(review, 'Delete scheduled batch')!.click();
	await flush(40);
	confirm = review.querySelector('[role="group"][aria-label="Delete the scheduled batch?"]');
	assert.ok(confirm);
	button(confirm as HTMLElement, 'Delete batch')!.click();
	await flush(200);
	alert = review.querySelector('[role="alert"]');
	assert.ok(alert, 'the whole-batch refusal is shown inline');
	assert.match(alert.textContent ?? '', /require server runtime access/i);
	assert.match(review.textContent ?? '', /Memory: 2045 MB/);
	assert.match(review.textContent ?? '', /config: motd \(A\)/);
	assert.match(scheduledCard(root).textContent ?? '', /2\s+changes waiting/);
	button(review, 'Cancel')!.click();
	await flush(160);

	// Switching tabs never widens the operator's domain access.
	selectTab(root, 'Routing');
	await flush(160);
	review = await openReview(root);
	await flush(60);
	assert.match(review.textContent ?? '', /Memory: 2045 MB/);
	assert.match(review.textContent ?? '', /config: motd \(A\)/);
	button(review, 'Delete scheduled batch')!.click();
	await flush(40);
	confirm = review.querySelector('[role="group"][aria-label="Delete the scheduled batch?"]');
	assert.ok(confirm);
	button(confirm as HTMLElement, 'Delete batch')!.click();
	await flush(200);
	alert = review.querySelector('[role="alert"]');
	assert.ok(alert, 'Routing gets the same domain refusal');
	assert.match(alert.textContent ?? '', /require server runtime access/i);
	assert.match(review.textContent ?? '', /Memory: 2045 MB/);
	assert.match(review.textContent ?? '', /config: motd \(A\)/);
	button(review, 'Cancel')!.click();
	await flush(160);

	selectTab(root, 'Overview');
	await flush(160);
	assertTabSelected(root, 'Overview');
	assert.match(scheduledCard(root).textContent ?? '', /2\s+changes waiting/);
	review = await openReview(root);
	await flush(60);
	assert.match(review.textContent ?? '', /Memory: 2045 MB/);
	assert.match(review.textContent ?? '', /config: motd \(A\)/);
	button(review, 'Cancel')!.click();
	await flush(160);

	assert.equal(fake.discards.length, 0, 'no refusal mutated the batch');
	assert.equal(fake.windowUpdates.length, 0, 'no tab could retarget the runtime window');
	assert.equal(fake.state().open, true);
	assert.deepEqual(
		fake.state().items.map((item) => item.id),
		['runtime-1', 'config-1'],
		'both untouched items remain in the shared batch'
	);
});
