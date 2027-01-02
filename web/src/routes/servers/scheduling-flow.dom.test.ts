// SPDX-License-Identifier: MPL-2.0
// Route-level scheduling journey: dirty configuration -> floating bar dialog
// -> one open batch -> compact dashboard card -> reusable review dialog with
// edit-window, per-item removal, whole-batch deletion and focus fallback.
// Real components, real store, fake RPC.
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
const { ServerSchema, ServerStatus } = await import('$lib/proto/carbonpanel/v1/common_pb');
const { ConfigApplyWindow, ConfigCategorySchema, ConfigPropertySchema } =
	await import('$lib/proto/carbonpanel/v1/config_pb');
const { default: ServerConfiguration } =
	await import('$lib/components/server-configuration.svelte');
const { default: CarbonFloatingActionBar } =
	await import('$lib/components/carbon/CarbonFloatingActionBar.svelte');
const { default: ScheduledChanges } =
	await import('$lib/components/server-ui/ScheduledChanges.svelte');
const { dirtySections } = await import('$lib/stores/dirty-sections.svelte');
const { loadScheduledBatch, resetScheduledBatch } = await import('$lib/stores/scheduled-batch');

const originalConfigClient = rpcClient.config;
afterEach(() => {
	(rpcClient as unknown as { config: typeof originalConfigClient }).config = originalConfigClient;
	resetScheduledBatch();
	toasts.length = 0;
});

const flush = async (ms = 80) => {
	await new Promise((resolve) => setTimeout(resolve, ms));
};

/** Mirror the RPC interceptor: a silent call opts out of its toast/tag. */
function hasSilentHeader(options: unknown): boolean {
	const headers = (options as { headers?: { get?: (key: string) => string | null } } | undefined)
		?.headers;
	return headers?.get?.('X-Silent-Request') === 'true';
}

function deferred<T>() {
	let resolve!: (value: T) => void;
	let reject!: (error: unknown) => void;
	const promise = new Promise<T>((yes, no) => {
		resolve = yes;
		reject = no;
	});
	return { promise, resolve, reject };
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
	name: 'survival',
	status: ServerStatus.STOPPED
});

function config(value: string) {
	return [
		create(ConfigCategorySchema, {
			name: 'Gameplay',
			properties: [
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
			]
		})
	];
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

function removeControl(target: ParentNode, summary: string): HTMLButtonElement {
	const found = target.querySelector<HTMLButtonElement>(
		`button[aria-label="Remove scheduled change: ${summary}"]`
	);
	assert.ok(found, `the review row for ${summary} has a remove control`);
	return found;
}

function openReview(target: ParentNode) {
	const review = button(target, 'Review schedule');
	assert.ok(review, 'the card offers Review schedule');
	// A real pointer click focuses the trigger before the dialog records the
	// element it will restore; mirror that for the focus assertion.
	review.focus();
	review.click();
}

function editMotd(target: HTMLElement, value: string) {
	const motd = target.querySelector('input[id$="-motd"]') as HTMLInputElement | null;
	assert.ok(motd, 'the configuration field renders');
	motd.value = value;
	motd.dispatchEvent(new InputEvent('input', { bubbles: true, composed: true }));
}

interface FakeItem {
	id: string;
	kind: string;
	action: string;
	summary: string;
}

interface FakeBatch {
	open: boolean;
	batchId: string;
	window: number;
	applyAtUnix: bigint;
	idleMinutes: number;
	revision: bigint;
	items: FakeItem[];
}

test('schedule the first edit, review it, edit the window, remove one and then the last change', async () => {
	let live = 'live';
	let items: FakeItem[] = [];
	let revision = 0;
	let batchId = '';
	let nextBatch = 0;
	let batch = {
		open: false,
		batchId: '',
		window: ConfigApplyWindow.UNSPECIFIED,
		applyAtUnix: 0n,
		idleMinutes: 0,
		revision: 0n
	};
	const requests: Array<Record<string, unknown>> = [];
	let nextItem = 0;

	const configClient = {
		getServerConfig: async () => ({ categories: config(live) }),
		getUpdateBatch: async () => ({
			...batch,
			revision: batch.open ? BigInt(revision) : 0n,
			items: [...items]
		}),
		updateServerConfig: async (request: Record<string, unknown>) => {
			requests.push(request);
			if (request.updateBatchWindow) {
				const expectedBatchId = String(request.expectedBatchId ?? '');
				const expectedRevision = Number(request.expectedBatchRevision ?? 0);
				if (!batch.open || expectedBatchId !== batchId || expectedRevision !== revision) {
					throw new Error('The scheduled batch changed since it was reviewed.');
				}
				batch = {
					open: true,
					batchId,
					window: request.window as number,
					applyAtUnix: (request.applyAtUnix as bigint) ?? 0n,
					idleMinutes: (request.idleMinutes as number) ?? 0,
					revision: BigInt(++revision)
				};
				return { categories: config(live) };
			}
			if (request.stage) {
				const expectedBatchId = String(request.expectedBatchId ?? '');
				const expectedRevision = Number(request.expectedBatchRevision ?? 0);
				if (batch.open) {
					if (expectedBatchId !== batchId || expectedRevision !== revision) {
						throw new Error('The scheduled batch changed since it was reviewed.');
					}
				} else if (expectedBatchId !== '' || expectedRevision !== 0) {
					throw new Error('The scheduled batch changed since it was reviewed.');
				}
				const summary = `config: motd (${String((request.updates as Record<string, string>).motd)})`;
				const existing = items.find((item) => item.kind === 'config');
				if (existing) {
					items = items.map((item) => (item.id === existing.id ? { ...item, summary } : item));
				} else {
					nextItem += 1;
					items = [
						...items,
						{ id: `item-${nextItem}`, kind: 'config', action: 'update', summary },
						{ id: `item-mod-${nextItem}`, kind: 'mod', action: 'install', summary: 'installed.jar' }
					];
				}
				if (!batch.open) {
					nextBatch += 1;
					batchId = `batch-${nextBatch}`;
					revision = 0;
				}
				batch = {
					open: true,
					batchId,
					window: request.window as number,
					applyAtUnix: (request.applyAtUnix as bigint) ?? 0n,
					idleMinutes: (request.idleMinutes as number) ?? 0,
					revision: BigInt(revision)
				};
				return { categories: config(live) };
			}
			live = (request.updates as Record<string, string>).motd ?? live;
			return { categories: config(live) };
		},
		discardUpdateBatch: async (request: {
			itemId: string;
			expectedBatchId: string;
			expectedBatchRevision: bigint;
		}) => {
			if (
				!batch.open ||
				request.expectedBatchId !== batchId ||
				Number(request.expectedBatchRevision) !== revision
			) {
				throw new Error('The scheduled batch changed since it was reviewed.');
			}
			items = request.itemId ? items.filter((item) => item.id !== request.itemId) : [];
			if (items.length === 0) {
				batch = {
					...batch,
					open: false,
					batchId: '',
					window: ConfigApplyWindow.UNSPECIFIED
				};
				batchId = '';
				revision = 0;
			}
			return {};
		}
	};
	(rpcClient as unknown as { config: typeof configClient }).config = configClient;

	const configTarget = document.createElement('div');
	const cardTarget = document.createElement('div');
	const barTarget = document.createElement('div');
	const fallback = document.createElement('h2');
	fallback.textContent = 'Resource telemetry';
	fallback.tabIndex = -1;
	document.body.append(configTarget, cardTarget, barTarget, fallback);
	const configUi = createClassComponent({
		component: ServerConfiguration as never,
		target: configTarget,
		props: { server }
	});
	let unrelatedDirty = true;
	dirtySections.register({
		id: 'server-settings',
		label: 'Server Settings',
		isDirty: () => unrelatedDirty,
		save: async () => {},
		undo: () => {
			unrelatedDirty = false;
		},
		saving: () => false
	});

	const barUi = mount(CarbonFloatingActionBar as never, {
		target: barTarget,
		props: { serverId: server.id }
	});
	const cardUi = mount(ScheduledChanges as never, {
		target: cardTarget,
		props: { serverId: server.id, restoreFocusFallback: fallback }
	});

	const cleanup = () => {
		unmount(barUi);
		unmount(cardUi);
		configUi.$destroy();
		dirtySections.unregister('server-settings');
		configTarget.remove();
		cardTarget.remove();
		barTarget.remove();
		fallback.remove();
	};

	try {
		await flush();
		editMotd(configTarget, 'first scheduled');
		await flush(20);
		assert.ok(
			button(barTarget, 'Schedule changes'),
			'the bar offers scheduling before a batch exists'
		);
		assert.equal(
			cardTarget.querySelector('[data-testid="scheduled-changes"]'),
			null,
			'no card without a batch'
		);

		button(barTarget, 'Schedule changes')!.click();
		await flush(120);
		const scheduleDialog = dialog('Schedule changes');
		assert.ok(scheduleDialog, 'the bar opens the create dialog');
		button(scheduleDialog, 'Schedule changes')!.click();
		await flush(160);

		const firstStage = requests.find((request) => request.stage === true);
		assert.ok(firstStage, 'the first edit is staged, not applied');
		assert.equal(firstStage.window, ConfigApplyWindow.NEXT_RESTART);
		assert.equal(live, 'live', 'the live config stays untouched');
		assert.equal(
			unrelatedDirty,
			true,
			'an unrelated dirty section is not cleaned by staging the eligible edit'
		);

		const card = cardTarget.querySelector<HTMLElement>('[data-testid="scheduled-changes"]');
		assert.ok(card, 'the dashboard card appears after scheduling');
		assert.match(card.textContent ?? '', /Scheduled update/);
		assert.match(card.textContent ?? '', /2\s+changes waiting/);
		assert.match(card.textContent ?? '', /Next restart/);
		assert.match(card.textContent ?? '', /Review schedule/);
		assert.equal(cardTarget.querySelector('[data-testid="scheduled-error"]'), null);
		// The old large Overview block is gone.
		assert.equal(button(cardTarget, 'Add unsaved changes'), undefined);
		assert.equal(button(cardTarget, 'Delete batch'), undefined);
		assert.equal(button(cardTarget, 'Edit schedule'), undefined);

		// The same dialog opens from the card. Cancel returns focus to the visible
		// Review trigger, and reopening does not stack a second dialog.
		openReview(card);
		await flush(120);
		let review = dialog('Review schedule');
		assert.ok(review, 'Review schedule opens the edit dialog');
		assert.equal(document.querySelectorAll('[role="dialog"]').length, 1);
		assert.match(review.textContent ?? '', /Changes in this schedule/);
		assert.match(review.textContent ?? '', /Configuration/);
		assert.match(review.textContent ?? '', /config: motd \(first scheduled\)/);
		assert.match(review.textContent ?? '', /installed.jar/);
		button(review, 'Cancel')!.click();
		await flush(160);
		assert.equal(dialog('Review schedule'), undefined);
		assert.equal(
			document.activeElement?.textContent?.trim(),
			'Review schedule',
			'cancel returns focus to the card action'
		);

		openReview(card);
		await flush(120);
		review = dialog('Review schedule');
		assert.ok(review, 'the edit dialog reopens');
		assert.equal(document.querySelectorAll('[role="dialog"]').length, 1, 'the popup is reused');
		(review.querySelector('input[type="radio"][value="idle"]') as HTMLInputElement).click();
		await flush(20);
		const idle = review.querySelector('input[type="number"]') as HTMLInputElement;
		idle.value = '7';
		idle.dispatchEvent(new InputEvent('input', { bubbles: true, composed: true }));
		await flush(20);
		button(review, 'Save schedule')!.click();
		await flush(160);

		const editRequest = requests.find((request) => request.updateBatchWindow === true);
		assert.ok(editRequest, 'the schedule edit uses the batch-window operation');
		assert.equal(editRequest.window, ConfigApplyWindow.IDLE);
		assert.equal(editRequest.idleMinutes, 7);
		assert.match(card.textContent ?? '', /When empty/);
		assert.match(card.textContent ?? '', /After 7 idle minutes/);
		assert.equal(
			document.activeElement?.textContent?.trim(),
			'Review schedule',
			'saving returns focus to the card action'
		);

		// Remove one of two changes with an explicit inline confirmation.
		openReview(card);
		await flush(120);
		review = dialog('Review schedule');
		assert.ok(review);
		removeControl(review, 'config: motd (first scheduled)').click();
		await flush(20);
		assert.equal(document.querySelectorAll('[role="dialog"]').length, 1, 'no stacked focus trap');
		const removeGroup = review.querySelector('[role="group"][aria-label="Remove Configuration?"]');
		assert.ok(removeGroup, 'the row asks before removing');
		button(removeGroup as HTMLElement, 'Remove change')!.click();
		await flush(160);
		assert.equal(items.length, 1, 'the confirmed removal removes only that item');
		assert.match(card.textContent ?? '', /1\s+change waiting/);
		assert.equal(
			document.activeElement?.textContent?.trim(),
			'Changes in this schedule',
			'focus stays in the review after a row disappears'
		);

		// Removing the last change hides the card while the dialog stays open to
		// explain the empty result.
		removeControl(review, 'installed.jar').click();
		await flush(20);
		const lastGroup = review.querySelector('[role="group"][aria-label="Remove Mod?"]');
		assert.ok(lastGroup);
		button(lastGroup as HTMLElement, 'Remove change')!.click();
		await flush(160);
		assert.equal(items.length, 0);
		assert.equal(
			cardTarget.querySelector('[data-testid="scheduled-changes"]'),
			null,
			'the card disappears'
		);
		assert.ok(dialog('Review schedule'), 'the open dialog survives the card disappearing');
		assert.match(dialog('Review schedule')!.textContent ?? '', /No scheduled changes remain/);
		button(dialog('Review schedule')!, 'Close')!.click();
		await flush(160);
		assert.equal(dialog('Review schedule'), undefined);
		assert.equal(
			document.activeElement,
			fallback,
			'focus lands on the visible telemetry heading when the card vanishes'
		);
	} finally {
		cleanup();
	}
});

test('a runtime batch review is labelled Runtime and locked to Next restart', async () => {
	const requests: Array<Record<string, unknown>> = [];
	(rpcClient as unknown as { config: Record<string, unknown> }).config = {
		getServerConfig: async () => ({ categories: config('live') }),
		getUpdateBatch: async () => ({
			open: true,
			batchId: 'batch-runtime',
			window: ConfigApplyWindow.NEXT_RESTART,
			applyAtUnix: 0n,
			idleMinutes: 0,
			revision: 2n,
			items: [{ id: 'runtime-1', kind: 'runtime', action: 'update', summary: 'Memory: 2045 MB' }]
		}),
		updateServerConfig: async (request: Record<string, unknown>) => {
			requests.push(request);
			return { categories: config('live') };
		},
		discardUpdateBatch: async () => ({})
	};

	const cardTarget = document.createElement('div');
	document.body.append(cardTarget);
	const cardUi = mount(ScheduledChanges as never, {
		target: cardTarget,
		props: { serverId: server.id }
	});

	try {
		await flush();
		assert.match(cardTarget.textContent ?? '', /1\s+change waiting/);
		openReview(cardTarget);
		await flush(120);
		const review = dialog('Review schedule');
		assert.ok(review, 'the runtime batch review opens');
		assert.match(review.textContent ?? '', /Runtime/, 'the runtime kind has an operator label');
		assert.match(
			review.textContent ?? '',
			/Memory: 2045 MB/,
			'the Overview card review names the field and exact requested MB'
		);
		assert.ok(
			review.querySelector('[data-testid="runtime-window-note"]'),
			'the review explains the Next restart constraint'
		);
		const windows = Array.from(
			review.querySelectorAll<HTMLInputElement>('input[type="radio"][name$="-window"]')
		).map((input) => input.value);
		assert.deepEqual(windows, ['next_restart'], 'a runtime batch cannot be retargeted');
		assert.equal(review.querySelector('input[value="idle"]'), null);
		assert.equal(review.querySelector('input[value="at_time"]'), null);
		assert.equal(
			review.querySelector<HTMLInputElement>('input[value="next_restart"]')?.checked,
			true
		);

		button(review, 'Save schedule')!.click();
		await flush(160);

		assert.equal(requests.length, 1);
		assert.equal(requests[0].updateBatchWindow, true);
		assert.equal(requests[0].window, ConfigApplyWindow.NEXT_RESTART);
		assert.equal(requests[0].idleMinutes, 0);
		assert.equal(requests[0].applyAtUnix, 0n);
	} finally {
		unmount(cardUi);
		cardTarget.remove();
	}
});

test('a failed batch read shows a card retry and never offers scheduling', async () => {
	let read = deferred<void>();
	let failRead = true;
	(rpcClient as unknown as { config: Record<string, unknown> }).config = {
		getServerConfig: async () => ({ categories: config('live') }),
		getUpdateBatch: async () => {
			await read.promise;
			if (failRead) throw new Error('batch read unavailable');
			return closedBatch();
		},
		updateServerConfig: async () => ({ categories: config('live') }),
		discardUpdateBatch: async () => ({})
	};

	const configTarget = document.createElement('div');
	const cardTarget = document.createElement('div');
	const barTarget = document.createElement('div');
	document.body.append(configTarget, cardTarget, barTarget);
	const configUi = createClassComponent({
		component: ServerConfiguration as never,
		target: configTarget,
		props: { server }
	});
	const barUi = mount(CarbonFloatingActionBar as never, {
		target: barTarget,
		props: { serverId: server.id }
	});
	const cardUi = mount(ScheduledChanges as never, {
		target: cardTarget,
		props: { serverId: server.id }
	});

	try {
		await flush();
		editMotd(configTarget, 'wait for the batch');
		await flush(20);
		assert.equal(button(barTarget, 'Schedule changes'), undefined);
		assert.equal(cardTarget.querySelector('[data-testid="scheduled-changes"]'), null);

		read.resolve();
		await flush();
		const cardAlert = cardTarget.querySelector('[role="alert"]');
		assert.ok(cardAlert, 'the dashboard card renders the read error');
		assert.match(cardAlert.textContent ?? '', /Could not read the scheduled changes/);
		assert.ok(button(cardTarget, 'Retry'), 'the card offers a retry');
		assert.equal(button(barTarget, 'Schedule changes'), undefined);

		failRead = false;
		read = deferred<void>();
		button(cardTarget, 'Retry')!.click();
		await flush(20);
		assert.equal(cardTarget.querySelector('[role="alert"]'), null, 'the error clears after retry');
		assert.equal(cardTarget.querySelector('[data-testid="scheduled-changes"]'), null);

		read.resolve();
		await flush();
		const settled = button(barTarget, 'Schedule changes');
		assert.ok(settled, 'scheduling appears once the closed batch read settles');
		assert.equal(settled.disabled, false);
		assert.equal(
			cardTarget.querySelector('[data-testid="scheduled-changes"]'),
			null,
			'still no card'
		);
	} finally {
		unmount(barUi);
		unmount(cardUi);
		configUi.$destroy();
		configTarget.remove();
		cardTarget.remove();
		barTarget.remove();
	}
});

test('the card locks Review while a replacement read is in flight', async () => {
	const retryGate = deferred<void>();
	let mode: 'ok' | 'fail' | 'hold' = 'ok';
	const openBatch = {
		open: true,
		batchId: 'batch-1',
		window: ConfigApplyWindow.NEXT_RESTART,
		applyAtUnix: 0n,
		idleMinutes: 0,
		revision: 1n,
		items: [{ id: 'item-1', kind: 'config', action: 'update', summary: 'config: motd (live)' }]
	};
	(rpcClient as unknown as { config: Record<string, unknown> }).config = {
		getServerConfig: async () => ({ categories: config('live') }),
		getUpdateBatch: async () => {
			if (mode === 'fail') throw new Error('batch refresh unavailable');
			if (mode === 'hold') await retryGate.promise;
			return { ...openBatch, items: [...openBatch.items] };
		},
		updateServerConfig: async () => ({ categories: config('live') }),
		discardUpdateBatch: async () => ({})
	};

	const cardTarget = document.createElement('div');
	document.body.append(cardTarget);
	const cardUi = mount(ScheduledChanges as never, {
		target: cardTarget,
		props: { serverId: server.id }
	});

	try {
		await flush();
		const review = button(cardTarget, 'Review schedule');
		assert.ok(review, 'the review action starts enabled');
		assert.equal(review.disabled, false);

		mode = 'fail';
		await loadScheduledBatch(server.id);
		await flush();
		assert.ok(button(cardTarget, 'Retry'), 'the error offers a retry');

		mode = 'hold';
		button(cardTarget, 'Retry')!.click();
		await flush(20);
		assert.equal(button(cardTarget, 'Review schedule')?.disabled, true, 'review is locked');

		retryGate.resolve();
		await flush();
		assert.equal(button(cardTarget, 'Review schedule')?.disabled, false, 'review unlocks');
	} finally {
		unmount(cardUi);
		cardTarget.remove();
	}
});

test('a stale removal refreshes the replacement batch, reports once and keeps the review open', async () => {
	let refused = false;
	const current = {
		open: true,
		batchId: 'batch-A',
		window: ConfigApplyWindow.NEXT_RESTART,
		applyAtUnix: 0n,
		idleMinutes: 0,
		revision: 0n,
		items: [{ id: 'item-A', kind: 'config', action: 'update', summary: 'config: motd (A)' }]
	};
	const replacement = {
		open: true,
		batchId: 'batch-B',
		window: ConfigApplyWindow.IDLE,
		applyAtUnix: 0n,
		idleMinutes: 9,
		revision: 0n,
		items: [
			{ id: 'item-B', kind: 'config', action: 'update', summary: 'config: motd (replacement)' }
		]
	};
	const configClient = {
		getServerConfig: async () => ({ categories: config('live') }),
		getUpdateBatch: async () => ({
			...(refused ? replacement : current),
			items: [...(refused ? replacement : current).items]
		}),
		updateServerConfig: async () => ({ categories: config('live') }),
		discardUpdateBatch: async () => {
			refused = true;
			const refusal = Object.assign(
				new Error('[failed_precondition] The scheduled batch changed since it was reviewed.'),
				{ __rpcToasted: true }
			);
			toasts.push(`error:${refusal.message}`);
			throw refusal;
		}
	};
	(rpcClient as unknown as { config: typeof configClient }).config = configClient;

	const cardTarget = document.createElement('div');
	document.body.append(cardTarget);
	const cardUi = mount(ScheduledChanges as never, {
		target: cardTarget,
		props: { serverId: server.id }
	});

	try {
		await flush();
		assert.match(cardTarget.textContent ?? '', /1\s+change waiting/);
		openReview(cardTarget);
		await flush(120);
		const review = dialog('Review schedule');
		assert.ok(review);
		assert.match(review.textContent ?? '', /config: motd \(A\)/, 'the reviewed batch is on screen');
		removeControl(review, 'config: motd (A)').click();
		await flush(20);
		const group = review.querySelector('[role="group"][aria-label="Remove Configuration?"]');
		assert.ok(group);
		button(group as HTMLElement, 'Remove change')!.click();
		await flush(160);

		const failures = toasts.filter((entry) => entry.startsWith('error:'));
		assert.equal(
			failures.length,
			1,
			'the interceptor toast is not repeated by the removal handler'
		);
		const alert = review.querySelector('[role="alert"]');
		assert.ok(alert, 'the dialog shows the stale removal inline');
		assert.match(alert.textContent ?? '', /changed since it was reviewed/);
		assert.doesNotMatch(alert.textContent ?? '', /\[failed_precondition\]/);
		assert.equal(document.querySelectorAll('[role="dialog"]').length, 1);
		assert.match(cardTarget.textContent ?? '', /1\s+change waiting/);
		assert.match(cardTarget.textContent ?? '', /When empty/);
		assert.match(cardTarget.textContent ?? '', /After 9 idle minutes/);
		assert.match(review.textContent ?? '', /config: motd \(replacement\)/);
		assert.doesNotMatch(review.textContent ?? '', /config: motd \(A\)/);
		// The replacement window, not the discarded batch's window, is the one
		// this still-open editor now offers to change, and the stale refusal
		// stays visible beside the retained selection.
		const replacementWindow = review.querySelector<HTMLInputElement>(
			'input[type="radio"][value="idle"]'
		);
		assert.equal(replacementWindow?.checked, true);
		assert.equal(review.querySelector<HTMLInputElement>('input[type="number"]')?.value, '9');
		assert.match(
			review.querySelector('[role="alert"]')?.textContent ?? '',
			/changed since it was reviewed/,
			'the stale error survives the foreign-batch refresh'
		);
	} finally {
		unmount(cardUi);
		cardTarget.remove();
	}
});

test('edit-schedule refusal shows one inline error and one toast', async () => {
	const configClient = {
		getServerConfig: async () => ({ categories: config('live') }),
		getUpdateBatch: async () => ({
			open: true,
			batchId: 'batch-A',
			window: ConfigApplyWindow.NEXT_RESTART,
			applyAtUnix: 0n,
			idleMinutes: 0,
			revision: 0n,
			items: [{ id: 'item-A', kind: 'config', action: 'update', summary: 'config: motd (A)' }]
		}),
		updateServerConfig: async (_request: Record<string, unknown>, options?: unknown) => {
			const refusal = new Error(
				'[failed_precondition] The scheduled batch changed since it was reviewed.'
			);
			if (!hasSilentHeader(options)) toasts.push(`error:${refusal.message}`);
			throw refusal;
		},
		discardUpdateBatch: async () => ({})
	};
	(rpcClient as unknown as { config: typeof configClient }).config = configClient;

	const cardTarget = document.createElement('div');
	document.body.append(cardTarget);
	const cardUi = mount(ScheduledChanges as never, {
		target: cardTarget,
		props: { serverId: server.id }
	});

	try {
		await flush();
		openReview(cardTarget);
		await flush(120);
		const review = dialog('Review schedule');
		assert.ok(review, 'the edit dialog is open');
		button(review, 'Save schedule')!.click();
		await flush(140);

		const alert = review.querySelector('[role="alert"]');
		assert.ok(alert, 'the dialog owns the inline refusal');
		assert.match(alert.textContent ?? '', /changed since it was reviewed/);
		assert.doesNotMatch(alert.textContent ?? '', /\[failed_precondition\]/);
		const failures = toasts.filter((entry) => entry.startsWith('error:'));
		assert.equal(failures.length, 1, 'the silent refusal raises exactly one toast');
		assert.doesNotMatch(failures[0], /\[failed_precondition\]/);
	} finally {
		unmount(cardUi);
		cardTarget.remove();
	}
});

test('deleting the whole batch keeps its confirmation and clears the card', async () => {
	let items: FakeItem[] = [
		{ id: 'item-1', kind: 'config', action: 'update', summary: 'config: motd (A)' },
		{ id: 'item-2', kind: 'mod', action: 'install', summary: 'installed.jar' }
	];
	let open = true;
	const configClient = {
		getServerConfig: async () => ({ categories: config('live') }),
		getUpdateBatch: async () => ({
			open,
			batchId: open ? 'batch-A' : '',
			window: open ? ConfigApplyWindow.NEXT_RESTART : ConfigApplyWindow.UNSPECIFIED,
			applyAtUnix: 0n,
			idleMinutes: 0,
			revision: open ? 0n : 0n,
			items: [...items]
		}),
		updateServerConfig: async () => ({ categories: config('live') }),
		discardUpdateBatch: async () => {
			items = [];
			open = false;
			return {};
		}
	};
	(rpcClient as unknown as { config: typeof configClient }).config = configClient;

	const cardTarget = document.createElement('div');
	const fallback = document.createElement('h2');
	fallback.textContent = 'Resource telemetry';
	fallback.tabIndex = -1;
	document.body.append(cardTarget, fallback);
	const cardUi = mount(ScheduledChanges as never, {
		target: cardTarget,
		props: { serverId: server.id, restoreFocusFallback: fallback }
	});

	try {
		await flush();
		openReview(cardTarget);
		await flush(120);
		const review = dialog('Review schedule');
		assert.ok(review);
		button(review, 'Delete scheduled batch')!.click();
		await flush(20);
		assert.equal(
			document.querySelectorAll('[role="dialog"]').length,
			1,
			'no stacked confirm dialog'
		);
		const group = review.querySelector('[role="group"][aria-label="Delete the scheduled batch?"]');
		assert.ok(group, 'batch deletion asks for confirmation');
		assert.match(group.textContent ?? '', /never apply/);
		button(group as HTMLElement, 'Delete batch')!.click();
		await flush(160);

		assert.equal(items.length, 0);
		assert.equal(cardTarget.querySelector('[data-testid="scheduled-changes"]'), null);
		assert.match(review.textContent ?? '', /No scheduled changes remain/);
		button(review, 'Close')!.click();
		await flush(160);
		assert.equal(document.activeElement, fallback);
	} finally {
		unmount(cardUi);
		cardTarget.remove();
		fallback.remove();
	}
});

test('initial scheduling refusal shows one inline error and one toast', async () => {
	const configClient = {
		getServerConfig: async () => ({ categories: config('live') }),
		getUpdateBatch: async () => closedBatch(),
		updateServerConfig: async (_request: Record<string, unknown>, options?: unknown) => {
			const refusal = new Error(
				'[failed_precondition] The scheduled batch changed since it was reviewed.'
			);
			if (!hasSilentHeader(options)) toasts.push(`error:${refusal.message}`);
			throw refusal;
		},
		discardUpdateBatch: async () => ({})
	};
	(rpcClient as unknown as { config: typeof configClient }).config = configClient;

	const configTarget = document.createElement('div');
	const barTarget = document.createElement('div');
	document.body.append(configTarget, barTarget);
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
		editMotd(configTarget, 'initial stale');
		await flush(20);
		button(barTarget, 'Schedule changes')!.click();
		await flush(120);
		const scheduleDialog = dialog('Schedule changes');
		assert.ok(scheduleDialog, 'the initial schedule dialog is open');
		button(scheduleDialog, 'Schedule changes')!.click();
		await flush(160);

		const alert = scheduleDialog.querySelector('[role="alert"]');
		assert.ok(alert, 'the dialog owns the inline refusal');
		assert.match(alert.textContent ?? '', /changed since it was reviewed/);
		assert.doesNotMatch(alert.textContent ?? '', /\[failed_precondition\]/);
		const failures = toasts.filter((entry) => entry.startsWith('error:'));
		assert.equal(failures.length, 1, 'the silent refusal raises exactly one toast');
		assert.doesNotMatch(failures[0], /\[failed_precondition\]/);
	} finally {
		unmount(barUi);
		configUi.$destroy();
		configTarget.remove();
		barTarget.remove();
	}
});

test('scheduling re-reads the batch and refuses when one appeared before submit', async () => {
	let current: FakeBatch = closedBatch();
	const stageRequests: Array<Record<string, unknown>> = [];
	const configClient = {
		getServerConfig: async () => ({ categories: config('live') }),
		getUpdateBatch: async () => ({ ...current, items: [...(current.items ?? [])] }),
		updateServerConfig: async (request: Record<string, unknown>) => {
			stageRequests.push(request);
			return { categories: config('live') };
		},
		discardUpdateBatch: async () => ({})
	};
	(rpcClient as unknown as { config: typeof configClient }).config = configClient;

	const configTarget = document.createElement('div');
	const barTarget = document.createElement('div');
	document.body.append(configTarget, barTarget);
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
		editMotd(configTarget, 'race the batch');
		await flush(20);
		button(barTarget, 'Schedule changes')!.click();
		await flush(120);
		const scheduleDialog = dialog('Schedule changes');
		assert.ok(scheduleDialog, 'the schedule dialog is open');

		current = {
			open: true,
			batchId: 'batch-B',
			window: ConfigApplyWindow.NEXT_RESTART,
			applyAtUnix: 0n,
			idleMinutes: 0,
			revision: 0n,
			items: [{ id: 'item-B', kind: 'config', action: 'update', summary: 'config: motd (B)' }]
		};
		button(scheduleDialog, 'Schedule changes')!.click();
		await flush(160);

		assert.equal(stageRequests.length, 0, 'the bar refuses before staging into the new batch');
		const alert = scheduleDialog.querySelector('[role="alert"]');
		assert.ok(alert, 'the dialog shows why scheduling was refused');
		assert.match(alert.textContent ?? '', /already open/i);
		assert.match(
			alert.textContent ?? '',
			/Scheduled update card above the tabs/,
			'the refusal points at the card that now owns review, not the old Overview block'
		);
	} finally {
		unmount(barUi);
		configUi.$destroy();
		configTarget.remove();
		barTarget.remove();
	}
});

test('closing the review after the card switches to its error branch lands on telemetry', async () => {
	let failRead = false;
	(rpcClient as unknown as { config: Record<string, unknown> }).config = {
		getServerConfig: async () => ({ categories: config('live') }),
		getUpdateBatch: async () => {
			if (failRead) throw new Error('batch read unavailable');
			return {
				open: true,
				batchId: 'batch-1',
				window: ConfigApplyWindow.NEXT_RESTART,
				applyAtUnix: 0n,
				idleMinutes: 0,
				revision: 1n,
				items: [{ id: 'item-1', kind: 'config', action: 'update', summary: 'config: motd (A)' }]
			};
		},
		updateServerConfig: async () => ({ categories: config('live') }),
		discardUpdateBatch: async () => ({})
	};

	const cardTarget = document.createElement('div');
	const fallback = document.createElement('h2');
	fallback.textContent = 'Resource telemetry';
	fallback.tabIndex = -1;
	document.body.append(cardTarget, fallback);
	const cardUi = mount(ScheduledChanges as never, {
		target: cardTarget,
		props: { serverId: server.id, restoreFocusFallback: fallback }
	});

	const originalConsoleError = console.error;
	console.error = () => {};
	try {
		await flush();
		openReview(cardTarget);
		await flush(120);
		const review = dialog('Review schedule');
		assert.ok(review, 'the review dialog is open');

		// A later read fails while the store still remembers the open batch, so
		// the card renders its error branch even though `active` remains true.
		failRead = true;
		await loadScheduledBatch(server.id);
		await flush();
		assert.ok(button(cardTarget, 'Retry'), 'the card shows the error branch');
		assert.equal(
			button(cardTarget, 'Review schedule'),
			undefined,
			'the Review trigger is disconnected'
		);

		button(review, 'Cancel')!.click();
		await flush(160);
		assert.equal(dialog('Review schedule'), undefined);
		assert.equal(
			document.activeElement,
			fallback,
			'focus falls back to telemetry when the Review trigger is gone, even while active'
		);
	} finally {
		console.error = originalConsoleError;
		unmount(cardUi);
		cardTarget.remove();
		fallback.remove();
	}
});

test('a legacy cron batch removes an item and deletes the batch with its reviewed identity', async () => {
	let open = true;
	let items: FakeItem[] = [
		{ id: 'legacy-config', kind: 'config', action: 'update', summary: 'config: motd (legacy)' },
		{ id: 'legacy-mod', kind: 'mod', action: 'install', summary: 'legacy.jar' }
	];
	const discards: Array<{
		itemId: string;
		expectedBatchId: string;
		expectedBatchRevision: bigint;
	}> = [];
	const configClient = {
		getServerConfig: async () => ({ categories: config('live') }),
		getUpdateBatch: async () => ({
			open,
			batchId: open ? 'legacy-batch' : '',
			window: open ? ConfigApplyWindow.NEXT_RESTART : ConfigApplyWindow.UNSPECIFIED,
			applyAtUnix: 0n,
			idleMinutes: 0,
			revision: open ? 3n : 0n,
			legacyCron: true,
			items: [...items]
		}),
		updateServerConfig: async () => ({ categories: config('live') }),
		discardUpdateBatch: async (request: {
			itemId: string;
			expectedBatchId: string;
			expectedBatchRevision: bigint;
		}) => {
			discards.push({
				itemId: request.itemId,
				expectedBatchId: request.expectedBatchId,
				expectedBatchRevision: request.expectedBatchRevision
			});
			items = request.itemId ? items.filter((item) => item.id !== request.itemId) : [];
			if (items.length === 0) open = false;
			return {};
		}
	};
	(rpcClient as unknown as { config: typeof configClient }).config = configClient;

	const cardTarget = document.createElement('div');
	const fallback = document.createElement('h2');
	fallback.textContent = 'Resource telemetry';
	fallback.tabIndex = -1;
	document.body.append(cardTarget, fallback);
	const cardUi = mount(ScheduledChanges as never, {
		target: cardTarget,
		props: { serverId: server.id, restoreFocusFallback: fallback }
	});

	try {
		await flush();
		openReview(cardTarget);
		await flush(120);
		const review = dialog('Review schedule');
		assert.ok(review, 'the legacy review opens');
		assert.match(review.textContent ?? '', /legacy cron trigger/);
		assert.equal(button(review, 'Save schedule'), undefined, 'a legacy window is read-only');

		removeControl(review, 'config: motd (legacy)').click();
		await flush(20);
		const removeGroup = review.querySelector('[role="group"][aria-label="Remove Configuration?"]');
		assert.ok(removeGroup, 'the legacy row asks before removing');
		button(removeGroup as HTMLElement, 'Remove change')!.click();
		await flush(160);

		assert.deepEqual(discards[0], {
			itemId: 'legacy-config',
			expectedBatchId: 'legacy-batch',
			expectedBatchRevision: 3n
		});
		assert.equal(items.length, 1, 'only the chosen legacy item is removed');
		assert.match(cardTarget.textContent ?? '', /1\s+change waiting/);

		button(review, 'Delete scheduled batch')!.click();
		await flush(20);
		const deleteGroup = review.querySelector(
			'[role="group"][aria-label="Delete the scheduled batch?"]'
		);
		assert.ok(deleteGroup, 'the legacy batch asks before deleting');
		button(deleteGroup as HTMLElement, 'Delete batch')!.click();
		await flush(160);

		assert.deepEqual(discards[1], {
			itemId: '',
			expectedBatchId: 'legacy-batch',
			expectedBatchRevision: 3n
		});
		assert.equal(items.length, 0);
		assert.equal(cardTarget.querySelector('[data-testid="scheduled-changes"]'), null);
		assert.match(review.textContent ?? '', /No scheduled changes remain/);
		button(review, 'Close')!.click();
		await flush(160);
		assert.equal(document.activeElement, fallback);
	} finally {
		unmount(cardUi);
		cardTarget.remove();
		fallback.remove();
	}
});

// Happy DOM has no layout engine: setting a CSS custom property cannot emulate
// a narrow viewport or prove overflow. The real 320px/overflow check belongs to
// the browser review harness; here we exercise both themes and keep every
// action reachable through the component's public DOM. The source contract
// (`scheduling-ui.contract.test.ts`) pins the wrap/min-width/stacking rules.
test('both themes keep the card and every scheduling action reachable', async () => {
	const previousTheme = document.documentElement.dataset.theme;
	(rpcClient as unknown as { config: Record<string, unknown> }).config = {
		getServerConfig: async () => ({ categories: config('live') }),
		getUpdateBatch: async () => ({
			open: true,
			batchId: 'batch-1',
			window: ConfigApplyWindow.NEXT_RESTART,
			applyAtUnix: 0n,
			idleMinutes: 0,
			revision: 1n,
			items: [{ id: 'i1', kind: 'config', action: 'update', summary: 'config: motd' }]
		}),
		updateServerConfig: async () => ({ categories: config('live') }),
		discardUpdateBatch: async () => ({})
	};

	const target = document.createElement('div');
	document.body.appendChild(target);
	const ui = mount(ScheduledChanges as never, {
		target,
		props: { serverId: server.id }
	});

	try {
		for (const theme of ['light', 'dark'] as const) {
			document.documentElement.dataset.theme = theme;
			await flush();
			const card = target.querySelector('[data-testid="scheduled-changes"]');
			assert.ok(card, `the card renders in ${theme}`);
			assert.match(card.textContent ?? '', /Scheduled update/);
			assert.ok(button(target, 'Review schedule'), `review remains reachable in ${theme}`);
		}
	} finally {
		unmount(ui);
		target.remove();
		if (previousTheme === undefined) delete document.documentElement.dataset.theme;
		else document.documentElement.dataset.theme = previousTheme;
	}
});
