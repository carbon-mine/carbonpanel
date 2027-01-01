// SPDX-License-Identifier: MPL-2.0
// OSS-511: Overview changed-field intent against the real components and a
// typed schedule fixture. Active servers must never apply a stop-only runtime
// edit immediately; mixed drafts save only their safe keys; the footer and the
// shared bar expose the one schedule action and the dialog's existing config
// windows stay available unless a runtime field joins the batch.
import test, { afterEach } from 'node:test';
import assert from 'node:assert/strict';
// @ts-expect-error -- Bun supplies this test-only module; the app tsconfig omits Bun types.
import { mock } from 'bun:test';
import type { ServerFieldStageOptions } from '$lib/features/servers/server-field-scheduling';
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
const { create } = await import('@bufbuild/protobuf');
const { rpcClient } = await import('$lib/api/rpc-client');
const { ServerSchema, ServerStatus, ModLoader } =
	await import('$lib/proto/carbonpanel/v1/common_pb');
const { NodeSchema, NodeStatus } = await import('$lib/proto/carbonpanel/v1/node_pb');
const { ConfigApplyWindow, ConfigCategorySchema, ConfigPropertySchema } =
	await import('$lib/proto/carbonpanel/v1/config_pb');
const { default: ServerSettings } = await import('./server-settings.svelte');
const { default: ServerConfiguration } = await import('./server-configuration.svelte');
const { default: CarbonFloatingActionBar } =
	await import('./carbon/CarbonFloatingActionBar.svelte');
const { resetScheduledBatch } = await import('$lib/stores/scheduled-batch');
const { resetServerFieldSchedulingAdapter, setServerFieldSchedulingAdapter } =
	await import('$lib/features/servers/server-field-scheduling');
const { dirtySections } = await import('$lib/stores/dirty-sections.svelte');

const originalServerClient = rpcClient.server;
const originalNodeClient = rpcClient.node;
const originalMinecraftClient = rpcClient.minecraft;
const originalConfigClient = rpcClient.config;
afterEach(() => {
	(rpcClient as unknown as { server: typeof originalServerClient }).server = originalServerClient;
	(rpcClient as unknown as { node: typeof originalNodeClient }).node = originalNodeClient;
	(rpcClient as unknown as { minecraft: typeof originalMinecraftClient }).minecraft =
		originalMinecraftClient;
	(rpcClient as unknown as { config: typeof originalConfigClient }).config = originalConfigClient;
	resetServerFieldSchedulingAdapter();
	resetScheduledBatch();
	toasts.length = 0;
});

const flush = async (ms = 80) => {
	await new Promise((resolve) => setTimeout(resolve, ms));
};

const server = create(ServerSchema, {
	id: 'srv-1',
	name: 'alpha',
	description: 'original description',
	port: 25565,
	maxPlayers: 20,
	memory: 4096,
	mcVersion: '1.21.1',
	loaderVersion: '0.16.5',
	dockerImage: 'image:one',
	status: ServerStatus.RUNNING
});

const node = create(NodeSchema, {
	id: 'node-1',
	name: 'local',
	status: NodeStatus.ONLINE,
	enabled: true,
	isLocal: true,
	availableMemoryMb: BigInt(4096),
	maxMemoryMb: BigInt(8192),
	allocatedMemoryMb: BigInt(2048)
});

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

function change(select: HTMLSelectElement, value: string) {
	select.value = value;
	select.dispatchEvent(new Event('change', { bubbles: true }));
}

function type(input: HTMLInputElement, value: string) {
	input.value = value;
	input.dispatchEvent(new InputEvent('input', { bubbles: true, composed: true }));
}

function control<T extends HTMLElement = HTMLInputElement>(target: HTMLElement, id: string): T {
	const element = target.querySelector<T>(`#${id}`);
	assert.ok(element, `the settings form renders #${id}`);
	return element;
}

interface StageCall {
	intent: { serverId: string; includesName: boolean; includesRuntime: boolean; changes: unknown[] };
	options: ServerFieldStageOptions;
}

function installBase(batch: Record<string, unknown> = closedBatch()) {
	const updates: Array<Record<string, unknown>> = [];
	(rpcClient as unknown as { server: Record<string, unknown> }).server = {
		updateServer: async (request: Record<string, unknown>) => {
			updates.push(request);
			return {};
		}
	};
	(rpcClient as unknown as { node: Record<string, unknown> }).node = {
		listNodes: async () => ({ nodes: [node] })
	};
	(rpcClient as unknown as { minecraft: Record<string, unknown> }).minecraft = {
		getMinecraftVersions: async () => ({
			versions: [
				{ id: '1.21.1', type: 'release' },
				{ id: '1.20.6', type: 'release' }
			]
		}),
		getModLoaders: async () => ({
			modloaders: [
				{ name: 'fabric', displayName: 'Fabric' },
				{ name: 'forge', displayName: 'Forge' },
				{ name: 'vanilla', displayName: 'Vanilla' }
			]
		}),
		getDockerImages: async () => ({ images: [{ tag: 'image:one', displayName: 'One' }] }),
		getLoaderVersions: async () => ({ versions: ['0.16.5', '0.16.4', 'latest'] })
	};
	(rpcClient as unknown as { config: Record<string, unknown> }).config = {
		getUpdateBatch: async () => batch,
		updateServerConfig: async () => ({ categories: [] }),
		discardUpdateBatch: async () => ({})
	};
	return updates;
}

function closedBatch() {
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

function activeConfig(value: string) {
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

function editMotd(target: HTMLElement, value: string) {
	const motd = target.querySelector('input[id$="-motd"]') as HTMLInputElement | null;
	assert.ok(motd, 'the configuration field renders');
	motd.value = value;
	motd.dispatchEvent(new InputEvent('input', { bubbles: true, composed: true }));
}

function mountBoth(source = server) {
	const settingsTarget = document.createElement('div');
	const barTarget = document.createElement('div');
	document.body.append(settingsTarget, barTarget);
	const settings = mount(ServerSettings as never, {
		target: settingsTarget,
		props: { server: source }
	});
	const bar = mount(CarbonFloatingActionBar as never, {
		target: barTarget,
		props: { serverId: source.id }
	});
	return {
		settingsTarget,
		barTarget,
		destroy() {
			unmount(settings);
			unmount(bar);
			dirtySections.unregister('overview');
			settingsTarget.remove();
			barTarget.remove();
		}
	};
}

function installStageFixture() {
	const calls: StageCall[] = [];
	setServerFieldSchedulingAdapter({
		available: true,
		async stage(intent, options) {
			calls.push({
				intent: intent as unknown as StageCall['intent'],
				options
			});
			return { batchId: 'batch-1', revision: 1 };
		}
	});
	return calls;
}

test('an active mixed draft saves only safe keys and keeps the runtime draft schedulable', async () => {
	const updates = installBase();
	installStageFixture();
	const ui = mountBoth();
	try {
		await flush();
		type(control(ui.settingsTarget, 'name'), 'renamed');
		change(control<HTMLSelectElement>(ui.settingsTarget, 'mc_version'), '1.20.6');
		await flush();

		const save = button(ui.settingsTarget, 'Save available changes');
		assert.ok(save, 'a mixed draft offers the safe-subset save');
		assert.equal(save.disabled, false);
		assert.ok(
			button(ui.settingsTarget, 'Schedule for next restart'),
			'the runtime draft also exposes the schedule action'
		);

		save.click();
		await flush();
		assert.equal(updates.length, 1);
		assert.equal(updates[0].name, 'renamed');
		assert.equal(updates[0].maxPlayers, 0, 'an unchanged positive max-players never recreates');
		assert.equal(updates[0].memory, 0);
		assert.equal(updates[0].mcVersion, '', 'the runtime draft is not applied now');
		assert.equal(updates[0].loaderVersion, undefined);

		assert.equal(
			button(ui.settingsTarget, 'Save available changes'),
			undefined,
			'only the runtime draft remains, so there is no second immediate save'
		);
		assert.equal(
			button(ui.settingsTarget, 'Save Changes')?.disabled,
			true,
			'no Apply now path for the stop-only field'
		);
		assert.ok(button(ui.settingsTarget, 'Schedule for next restart'));
	} finally {
		ui.destroy();
	}
});

test('an active runtime edit schedules Next restart through the typed fixture', async () => {
	const updates = installBase();
	const stages = installStageFixture();
	const ui = mountBoth();
	try {
		await flush();
		change(control<HTMLSelectElement>(ui.settingsTarget, 'mc_version'), '1.20.6');
		await flush();

		const save = button(ui.settingsTarget, 'Save Changes');
		assert.ok(save);
		assert.equal(save.disabled, true, 'a runtime-only edit has no immediate save');
		const barSave = button(ui.barTarget, 'Save');
		assert.ok(barSave);
		assert.equal(barSave.disabled, true, 'the shared bar uses the same no-immediate decision');
		assert.equal(
			barSave.title,
			'Schedule the remaining changes for the next restart.',
			'the bar names the next-restart path instead of a blanket stop-or-schedule reason'
		);
		const schedule = button(ui.settingsTarget, 'Schedule for next restart');
		assert.ok(schedule);
		assert.equal(schedule.disabled, false);

		schedule.focus();
		assert.equal(document.activeElement, schedule, 'the schedule action is keyboard reachable');
		schedule.click();
		await flush(120);

		const scheduleDialog = dialog('Schedule for next restart');
		assert.ok(scheduleDialog, 'the footer delegates to the shared bar dialog');
		assert.ok(scheduleDialog.querySelector('[data-testid="runtime-window-note"]'));
		const windows = Array.from(
			scheduleDialog.querySelectorAll<HTMLInputElement>('input[type="radio"][name$="-window"]')
		).map((input) => input.value);
		assert.deepEqual(windows, ['next_restart'], 'a runtime batch starts at Next restart');
		assert.equal(
			scheduleDialog.querySelector('input[value="idle"]'),
			null,
			'idle is not offered for a runtime field'
		);

		button(scheduleDialog, 'Schedule for next restart')!.click();
		await flush(160);

		assert.equal(stages.length, 1);
		assert.equal(stages[0].intent.serverId, 'srv-1');
		assert.equal(stages[0].intent.includesRuntime, true);
		assert.deepEqual(stages[0].intent.changes, [
			{
				field: 'mcVersion',
				label: 'Minecraft Version',
				nextRestartOnly: true,
				value: '1.20.6',
				original: '1.21.1'
			}
		]);
		assert.equal(stages[0].options.window.choice, 'next_restart');
		assert.equal(stages[0].options.expectedBatchId, '');
		assert.equal(stages[0].options.expectedRevision, 0);
		assert.equal(updates.length, 0, 'scheduling never calls the immediate endpoint');
		assert.equal(dialog('Schedule for next restart'), undefined);
	} finally {
		ui.destroy();
	}
});

test('a loader family change schedules an explicit pin clear through the typed fixture', async () => {
	const updates = installBase();
	const stages = installStageFixture();
	const pinnedServer = create(ServerSchema, {
		id: 'srv-loader-family',
		name: 'loader family',
		description: '',
		port: 25565,
		maxPlayers: 20,
		memory: 4096,
		modLoader: ModLoader.FABRIC,
		mcVersion: '1.21.1',
		loaderVersion: '0.16.5',
		dockerImage: 'image:one',
		status: ServerStatus.RUNNING
	});
	const ui = mountBoth(pinnedServer);
	try {
		await flush();
		const pin = control<HTMLSelectElement>(ui.settingsTarget, 'loader_version');
		assert.equal(pin.value, '0.16.5', 'the loaded Fabric pin starts selected');

		change(control<HTMLSelectElement>(ui.settingsTarget, 'mod_loader'), 'forge');
		await flush(120);
		assert.equal(
			control<HTMLSelectElement>(ui.settingsTarget, 'loader_version').value,
			'__latest__',
			'the Overview form drops the old family pin'
		);

		const schedule = button(ui.settingsTarget, 'Schedule for next restart');
		assert.ok(schedule, 'the runtime loader change is schedulable');
		schedule.click();
		await flush(120);
		const scheduleDialog = dialog('Schedule for next restart');
		assert.ok(scheduleDialog);
		button(scheduleDialog, 'Schedule for next restart')!.click();
		await flush(160);

		assert.equal(stages.length, 1);
		assert.deepEqual(stages[0].intent.changes, [
			{
				field: 'modLoader',
				label: 'Mod Loader',
				nextRestartOnly: true,
				value: 'forge',
				original: 'fabric'
			},
			{
				field: 'loaderVersion',
				label: 'Loader Version',
				nextRestartOnly: true,
				value: '',
				original: '0.16.5'
			}
		]);
		assert.equal(stages[0].intent.includesRuntime, true);
		assert.equal(updates.length, 0, 'scheduling never calls the immediate endpoint');
	} finally {
		ui.destroy();
	}
});

test('a name-only schedule is locked to Next restart because it uses the typed patch', async () => {
	installBase();
	const stages = installStageFixture();
	const ui = mountBoth();
	try {
		await flush();
		type(control(ui.settingsTarget, 'name'), 'renamed');
		await flush();

		button(ui.settingsTarget, 'Schedule for next restart')!.click();
		await flush(120);
		const scheduleDialog = dialog('Schedule for next restart');
		assert.ok(scheduleDialog);
		assert.ok(
			scheduleDialog.querySelector('[data-testid="runtime-window-note"]'),
			'a name-only typed patch explains the Next restart constraint'
		);
		const windows = Array.from(
			scheduleDialog.querySelectorAll<HTMLInputElement>('input[type="radio"][name$="-window"]')
		).map((input) => input.value);
		assert.deepEqual(windows, ['next_restart'], 'name is staged through the typed runtime patch');
		assert.equal(scheduleDialog.querySelector('input[value="idle"]'), null);
		assert.equal(scheduleDialog.querySelector('input[value="at_time"]'), null);

		// The footer delegates to the bar-owned dialog, so Escape must return to
		// the bar's persistent anchor rather than dropping focus to the body.
		document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
		await flush(160);
		assert.equal(dialog('Schedule for next restart'), undefined);
		assert.equal(
			document.activeElement,
			ui.barTarget.querySelector('[data-schedule-focus-anchor="bar"]'),
			'Escape restores the bar focus anchor'
		);

		button(ui.settingsTarget, 'Schedule for next restart')!.click();
		await flush(120);
		assert.ok(dialog('Schedule for next restart'), 'the dialog reopens for the submission');
		button(dialog('Schedule for next restart')!, 'Schedule for next restart')!.click();
		await flush(160);
		assert.equal(stages.length, 1);
		assert.equal(stages[0].intent.includesName, true);
		assert.equal(stages[0].intent.includesRuntime, false);
		assert.deepEqual(stages[0].intent.changes, [
			{
				field: 'name',
				label: 'Server Name',
				nextRestartOnly: true,
				value: 'renamed',
				original: 'alpha'
			}
		]);
	} finally {
		ui.destroy();
	}
});

test('a non-schedulable stop-only draft is refused with a stop reason and kept', async () => {
	const updates = installBase();
	installStageFixture();
	const ui = mountBoth();
	try {
		await flush();
		type(control(ui.settingsTarget, 'name'), 'renamed');
		type(control(ui.settingsTarget, 'port'), '25570');
		await flush();

		assert.ok(button(ui.settingsTarget, 'Save available changes'));
		assert.match(ui.settingsTarget.textContent ?? '', /Stop the server to apply Port/);
		button(ui.settingsTarget, 'Save available changes')!.click();
		await flush();
		assert.equal(updates.length, 1);
		assert.equal(updates[0].name, 'renamed');
		assert.equal(updates[0].port, undefined, 'the unsupported stop-only value is not sent');
		assert.equal(control(ui.settingsTarget, 'port').value, '25570', 'the draft is preserved');
	} finally {
		ui.destroy();
	}
});

test('the Overview floating bar schedules 2045 MB from a running 2048 MB server without a live write', async () => {
	const updates = installBase();
	const stages = installStageFixture();
	const ownerServer = create(ServerSchema, {
		id: 'srv-memory',
		name: 'memory owner',
		description: '',
		port: 25565,
		maxPlayers: 20,
		memory: 2048,
		mcVersion: '1.21.1',
		loaderVersion: '0.16.5',
		dockerImage: 'image:one',
		status: ServerStatus.RUNNING
	});
	const ui = mountBoth(ownerServer);
	try {
		await flush();
		type(control(ui.settingsTarget, 'memory'), '2045');
		await flush();

		assert.equal(
			button(ui.settingsTarget, 'Save Changes')?.disabled,
			true,
			'a running server cannot apply memory immediately'
		);
		const schedule = button(ui.barTarget, 'Schedule for next restart');
		assert.ok(schedule, 'the Overview floating bar offers the memory schedule');
		assert.equal(schedule.disabled, false);
		assert.match(
			ui.settingsTarget.textContent ?? '',
			/memory can be scheduled only\s+for the next restart/,
			'the active notice names memory as schedulable'
		);
		assert.doesNotMatch(ui.settingsTarget.textContent ?? '', /Ports, memory and max players/);

		schedule.focus();
		assert.equal(document.activeElement, schedule, 'the bar action is keyboard reachable');
		schedule.click();
		await flush(120);

		const scheduleDialog = dialog('Schedule for next restart');
		assert.ok(scheduleDialog, 'the shared dialog opens from the bar');
		assert.ok(scheduleDialog.querySelector('[data-testid="runtime-window-note"]'));
		button(scheduleDialog, 'Schedule for next restart')!.click();
		await flush(160);

		assert.equal(stages.length, 1);
		assert.deepEqual(stages[0].intent.changes, [
			{
				field: 'memory',
				label: 'Memory',
				nextRestartOnly: true,
				value: '2045',
				original: '2048'
			}
		]);
		assert.equal(stages[0].intent.includesRuntime, true);
		assert.equal(stages[0].options.window.choice, 'next_restart');
		assert.equal(stages[0].options.expectedBatchId, '');
		assert.equal(stages[0].options.expectedRevision, 0);
		assert.equal(updates.length, 0, 'scheduling never calls the immediate endpoint');
		assert.equal(dialog('Schedule for next restart'), undefined);
	} finally {
		ui.destroy();
	}
});

test('an invalid memory draft keeps its raw text and disables scheduling with the reason', async () => {
	installBase();
	const stages = installStageFixture();
	const ui = mountBoth();
	try {
		await flush();

		for (const value of ['', '0', '-1', '1.5', '2147483648']) {
			type(control(ui.settingsTarget, 'memory'), value);
			await flush();

			assert.equal(
				control(ui.settingsTarget, 'memory').value,
				value,
				`${value === '' ? '<empty>' : value} is not rewritten or clamped`
			);
			const schedule = button(ui.settingsTarget, 'Schedule for next restart');
			assert.ok(schedule, 'the schedule action stays visible');
			assert.equal(schedule.disabled, true, `${value === '' ? '<empty>' : value} cannot be staged`);
			assert.match(
				ui.settingsTarget.textContent ?? '',
				/whole-number Memory \(MB\) value from 1 to 2147483647 before scheduling/,
				'the draft shows the shared validation reason'
			);
			assert.equal(
				button(ui.barTarget, 'Schedule for next restart'),
				undefined,
				'the floating bar withholds the action under the same gate'
			);
		}
		assert.equal(stages.length, 0, 'no invalid draft reaches the stage adapter');

		type(control(ui.settingsTarget, 'memory'), '2045');
		await flush();
		assert.equal(
			button(ui.settingsTarget, 'Schedule for next restart')?.disabled,
			false,
			'correcting the draft re-enables scheduling'
		);
		assert.doesNotMatch(
			ui.settingsTarget.textContent ?? '',
			/whole-number Memory \(MB\) value/,
			'the validation reason clears with the draft'
		);
	} finally {
		ui.destroy();
	}
});

test('a rejected stage keeps the runtime draft and reports inline', async () => {
	const updates = installBase();
	setServerFieldSchedulingAdapter({
		available: true,
		async stage() {
			throw new Error('The scheduled batch changed since it was reviewed.');
		}
	});
	const ui = mountBoth();
	try {
		await flush();
		change(control<HTMLSelectElement>(ui.settingsTarget, 'mc_version'), '1.20.6');
		await flush();

		button(ui.settingsTarget, 'Schedule for next restart')!.click();
		await flush(120);
		const scheduleDialog = dialog('Schedule for next restart');
		assert.ok(scheduleDialog);
		button(scheduleDialog, 'Schedule for next restart')!.click();
		await flush(160);

		const alert = scheduleDialog.querySelector('[role="alert"]');
		assert.ok(alert, 'the dialog owns the failure copy');
		assert.match(alert.textContent ?? '', /changed since it was reviewed/);
		assert.equal(dialog('Schedule for next restart'), scheduleDialog, 'the dialog stays open');
		assert.equal(
			control<HTMLSelectElement>(ui.settingsTarget, 'mc_version').value,
			'1.20.6',
			'the unsent runtime draft is preserved'
		);
		assert.equal(button(ui.settingsTarget, 'Save Changes')?.disabled, true);
		assert.ok(
			button(ui.settingsTarget, 'Schedule for next restart'),
			'the retry action is still offered'
		);
		assert.equal(updates.length, 0);
	} finally {
		ui.destroy();
	}
});

test('without the typed schedule contract the runtime draft fails closed', async () => {
	const updates = installBase();
	// Simulate a build that has not published the typed contract (for example a
	// server older than OSS-510): the exporter stays unavailable and the draft
	// must never be applied through the immediate path.
	setServerFieldSchedulingAdapter({
		available: false,
		async stage() {
			throw new Error('Scheduling server runtime changes is not available in this build yet.');
		}
	});
	const ui = mountBoth();
	try {
		await flush();
		change(control<HTMLSelectElement>(ui.settingsTarget, 'mc_version'), '1.20.6');
		await flush();

		assert.equal(button(ui.settingsTarget, 'Save Changes')?.disabled, true);
		const schedule = button(ui.settingsTarget, 'Schedule for next restart');
		assert.ok(schedule, 'the action is still accounted for');
		assert.equal(schedule.disabled, true);
		assert.match(ui.settingsTarget.textContent ?? '', /not available in this build yet/);
		assert.match(
			ui.settingsTarget.textContent ?? '',
			/once\s+the\s+typed\s+schedule contract is available in this build/,
			'the notice does not promise a schedule path this build cannot offer'
		);
		assert.doesNotMatch(
			ui.settingsTarget.textContent ?? '',
			/can be scheduled for the next restart/,
			'the fail-closed copy is gated on adapter availability'
		);
		assert.equal(updates.length, 0);
	} finally {
		ui.destroy();
	}
});

test('a compatible Next restart append stages the footer draft through the bar', async () => {
	installBase({
		open: true,
		batchId: 'batch-restart',
		window: ConfigApplyWindow.NEXT_RESTART,
		applyAtUnix: 0n,
		idleMinutes: 0,
		revision: 4n,
		items: [{ id: 'item-1', kind: 'config', action: 'update', summary: 'config: motd' }]
	});
	const stages = installStageFixture();
	const ui = mountBoth();
	try {
		await flush();
		change(control<HTMLSelectElement>(ui.settingsTarget, 'mc_version'), '1.20.6');
		await flush();

		const append = button(ui.settingsTarget, 'Add to scheduled batch');
		assert.ok(append, 'the footer offers the reviewed-batch append');
		assert.equal(append.disabled, false);
		append.click();
		await flush(160);

		assert.equal(stages.length, 1);
		assert.deepEqual(stages[0].intent.changes, [
			{
				field: 'mcVersion',
				label: 'Minecraft Version',
				nextRestartOnly: true,
				value: '1.20.6',
				original: '1.21.1'
			}
		]);
		assert.equal(stages[0].options.window.choice, 'next_restart');
		assert.equal(stages[0].options.expectedBatchId, 'batch-restart');
		assert.equal(stages[0].options.expectedRevision, 4);
	} finally {
		ui.destroy();
	}
});

test('an engine append to a non-restart batch is refused without writing', async () => {
	installBase({
		open: true,
		batchId: 'batch-idle',
		window: ConfigApplyWindow.IDLE,
		applyAtUnix: 0n,
		idleMinutes: 9,
		revision: 2n,
		items: [{ id: 'item-1', kind: 'config', action: 'update', summary: 'config: motd' }]
	});
	const stages = installStageFixture();
	const ui = mountBoth();
	try {
		await flush();
		change(control<HTMLSelectElement>(ui.settingsTarget, 'mc_version'), '1.20.6');
		await flush();

		assert.match(
			ui.settingsTarget.textContent ?? '',
			/Scheduled server changes from this section join only a Next restart batch/
		);
		const append = button(ui.barTarget, 'Add to scheduled batch');
		assert.ok(append, 'the bar still reports the reviewed-batch action');
		append.click();
		await flush(120);

		assert.equal(stages.length, 0, 'the incompatible batch is never retargeted');
		assert.ok(
			toasts.some((entry) =>
				entry.includes('Scheduled server changes join only a Next restart batch')
			),
			'the refusal names the window mismatch'
		);
	} finally {
		ui.destroy();
	}
});

test('a late typed-schedule adapter install re-enables the footer without remounting', async () => {
	installBase();
	// Simulate a build without the typed contract before the section mounts. The
	// shipped default adapter is the real StageServerRuntimeUpdate wiring, so the
	// unavailable state has to be installed explicitly.
	setServerFieldSchedulingAdapter({
		available: false,
		async stage() {
			throw new Error('Scheduling server runtime changes is not available in this build yet.');
		}
	});
	const ui = mountBoth();
	try {
		await flush();
		change(control<HTMLSelectElement>(ui.settingsTarget, 'mc_version'), '1.20.6');
		await flush();

		const before = button(ui.settingsTarget, 'Schedule for next restart');
		assert.ok(before, 'the runtime action is accounted for');
		assert.equal(before.disabled, true, 'the unavailable adapter keeps it disabled');
		assert.match(ui.settingsTarget.textContent ?? '', /not available in this build yet/);
		assert.equal(
			button(ui.barTarget, 'Schedule for next restart'),
			undefined,
			'the bar does not offer an unavailable stage'
		);

		// OSS-510 installs after the section mounted. Availability is reactive,
		// so the same mounted footer must enable.
		installStageFixture();
		await flush();

		const after = button(ui.settingsTarget, 'Schedule for next restart');
		assert.ok(after);
		assert.equal(after.disabled, false, 'the late-installed adapter enables the footer');
		assert.ok(
			button(ui.barTarget, 'Schedule for next restart'),
			'the bar follows the same reactive availability'
		);
	} finally {
		ui.destroy();
	}
});

test('the footer refuses to save or schedule while the bar stages that section', async () => {
	const updates = installBase({
		open: true,
		batchId: 'batch-restart',
		window: ConfigApplyWindow.NEXT_RESTART,
		applyAtUnix: 0n,
		idleMinutes: 0,
		revision: 3n,
		items: [{ id: 'item-1', kind: 'config', action: 'update', summary: 'config: motd' }]
	});
	let release!: () => void;
	const gate = new Promise<void>((resolve) => {
		release = resolve;
	});
	let stageCalls = 0;
	setServerFieldSchedulingAdapter({
		available: true,
		async stage(_intent, options) {
			stageCalls += 1;
			await gate;
			return { batchId: options.expectedBatchId || 'batch-restart', revision: 4 };
		}
	});
	const ui = mountBoth();
	try {
		await flush();
		type(control(ui.settingsTarget, 'name'), 'renamed');
		change(control<HTMLSelectElement>(ui.settingsTarget, 'mc_version'), '1.20.6');
		await flush();

		const append = button(ui.settingsTarget, 'Add to scheduled batch');
		const save = button(ui.settingsTarget, 'Save available changes');
		assert.ok(append && save, 'the mixed draft owns both footer actions');
		assert.equal(append.disabled, false);
		assert.equal(save.disabled, false);

		append.click();
		await flush(40);

		assert.equal(stageCalls, 1, 'the bar owns the in-flight stage');
		const appendBusy = button(ui.settingsTarget, 'Add to scheduled batch');
		const saveBusy = button(ui.settingsTarget, 'Save available changes');
		assert.equal(appendBusy?.disabled, true, 'the footer cannot start a second stage');
		assert.equal(saveBusy?.disabled, true, 'the footer cannot save while the stage is in flight');
		saveBusy?.click();
		await flush(20);
		assert.equal(updates.length, 0, 'a racing footer save never reaches the immediate endpoint');

		release();
		await flush(160);
		assert.equal(updates.length, 0);
	} finally {
		release();
		ui.destroy();
	}
});

test('switching a pinned fabric server to vanilla schedules an explicit pin clear', async () => {
	installBase();
	const stages = installStageFixture();
	const pinned = create(ServerSchema, {
		id: 'srv-pinned',
		name: 'pinned',
		description: '',
		port: 25565,
		maxPlayers: 20,
		memory: 4096,
		modLoader: ModLoader.FABRIC,
		mcVersion: '1.21.1',
		loaderVersion: '0.16.5',
		dockerImage: 'image:one',
		status: ServerStatus.RUNNING
	});
	const ui = mountBoth(pinned);
	try {
		await flush();
		change(control<HTMLSelectElement>(ui.settingsTarget, 'mod_loader'), 'vanilla');
		await flush();

		assert.equal(
			ui.settingsTarget.querySelector('#loader_version'),
			null,
			'the destination loader hides the pin control'
		);
		assert.equal(
			button(ui.settingsTarget, 'Save Changes')?.disabled,
			true,
			'a loader switch has no immediate path while active'
		);

		button(ui.settingsTarget, 'Schedule for next restart')!.click();
		await flush(120);
		const scheduleDialog = dialog('Schedule for next restart');
		assert.ok(scheduleDialog);
		button(scheduleDialog, 'Schedule for next restart')!.click();
		await flush(160);

		assert.equal(stages.length, 1);
		assert.deepEqual(stages[0].intent.changes, [
			{
				field: 'modLoader',
				label: 'Mod Loader',
				nextRestartOnly: true,
				value: 'vanilla',
				original: 'fabric'
			},
			{
				field: 'loaderVersion',
				label: 'Loader Version',
				nextRestartOnly: true,
				value: '',
				original: '0.16.5'
			}
		]);
	} finally {
		ui.destroy();
	}
});

test('a whitespace-only Overview name cannot be scheduled', async () => {
	installBase();
	const stages = installStageFixture();
	const ui = mountBoth();
	try {
		await flush();
		type(control(ui.settingsTarget, 'name'), '   ');
		await flush();

		const name = control(ui.settingsTarget, 'name');
		assert.equal(name.getAttribute('aria-invalid'), 'true', 'the invalid field is announced');
		const errorId = name.getAttribute('aria-describedby');
		assert.equal(errorId, 'name-desc', 'the field points at its inline error');
		const error = errorId ? ui.settingsTarget.querySelector(`#${errorId}`) : null;
		assert.equal(error?.getAttribute('role'), 'alert', 'the error is exposed as an alert');
		assert.match(error?.textContent ?? '', /Enter a server name before saving\./);
		assert.equal(
			(ui.settingsTarget.textContent?.match(/Enter a server name before saving\./g) ?? []).length,
			1,
			'the same validation prose is not repeated in the footer'
		);
		assert.doesNotMatch(
			ui.settingsTarget.textContent ?? '',
			/Enter a server name before scheduling\./,
			'the field error replaces the action-specific duplicate'
		);
		const schedule = button(ui.settingsTarget, 'Schedule for next restart');
		assert.ok(schedule, 'the action is still accounted for');
		assert.equal(schedule.disabled, true, 'the empty name blocks the action');
		assert.match(schedule.title, /Correct the highlighted Server Name before scheduling\./);
		assert.equal(
			button(ui.barTarget, 'Schedule for next restart'),
			undefined,
			'the bar does not offer an invalid stage'
		);
		assert.equal(stages.length, 0);
	} finally {
		ui.destroy();
	}
});

test('a mixed blank name and valid memory shows both timing groups in the bar', async () => {
	installBase();
	installStageFixture();
	const ui = mountBoth();
	try {
		await flush();
		type(control(ui.settingsTarget, 'name'), '   ');
		type(control(ui.settingsTarget, 'memory'), '2045');
		await flush();

		const timing = ui.barTarget.querySelector<HTMLElement>('[data-change-timing="overview"]');
		assert.ok(timing, 'the bar shows the mixed section plan');
		assert.match(timing.textContent ?? '', /Fix before saving: Server Name\./);
		assert.match(
			timing.textContent ?? '',
			/Restart required: Memory\./,
			'a valid restart field stays visible beside its invalid sibling'
		);
		assert.equal(
			button(ui.barTarget, 'Schedule for next restart'),
			undefined,
			'the invalid name still withholds the schedule action'
		);
	} finally {
		ui.destroy();
	}
});

test('a stop-only port change names the stopped server in the bar', async () => {
	installBase();
	const ui = mountBoth();
	try {
		await flush();
		type(control(ui.settingsTarget, 'port'), '25566');
		await flush();

		const timing = ui.barTarget.querySelector<HTMLElement>('[data-change-timing="overview"]');
		assert.ok(timing, 'the bar shows the stop-only section plan');
		assert.match(timing.textContent ?? '', /Needs server stopped: Port\./);
		assert.doesNotMatch(timing.textContent ?? '', /Restart required:/);
	} finally {
		ui.destroy();
	}
});

test('active description plus memory saves only the description and keeps memory editable', async () => {
	const updates = installBase();
	const stages = installStageFixture();
	const ui = mountBoth();
	try {
		await flush();
		type(control(ui.settingsTarget, 'description'), 'edited description');
		type(control(ui.settingsTarget, 'memory'), '2045');
		await flush();

		const timing = ui.barTarget.querySelector<HTMLElement>('[data-change-timing="overview"]');
		assert.ok(timing, 'the bar shows the section plan without a hover');
		assert.match(timing.textContent ?? '', /Saves now: Description\./);
		assert.match(timing.textContent ?? '', /Restart required: Memory\./);
		assert.equal(
			(timing.textContent?.match(/Description/g) ?? []).length,
			1,
			'an immediately saveable field is not repeated as restart-required'
		);
		const save = button(ui.barTarget, 'Save now');
		assert.ok(save, 'the same section exposes its safe subset');
		assert.equal(save.disabled, false);
		assert.match(save.title, /Schedule the remaining changes for the next restart/);
		save.click();
		await flush();

		assert.equal(updates.length, 1);
		assert.equal(updates[0].description, 'edited description');
		assert.equal(updates[0].memory, 0, 'memory never enters the immediate request');
		assert.equal(
			control(ui.settingsTarget, 'memory').value,
			'2045',
			'the unsent memory draft stays editable'
		);
		const remaining = button(ui.barTarget, 'Save');
		assert.ok(remaining, 'the bar stays for the remaining draft');
		assert.equal(remaining.disabled, true, 'no second immediate write remains');
		assert.match(remaining.title, /Schedule the remaining changes/);
		assert.ok(
			button(ui.barTarget, 'Schedule for next restart'),
			'the schedule path stays available'
		);
		assert.equal(stages.length, 0, 'saving metadata never stages the batch');
	} finally {
		ui.destroy();
	}
});

test('active metadata-only edits keep the plain Save action and send the safe value', async () => {
	const updates = installBase();
	const ui = mountBoth();
	try {
		await flush();
		type(control(ui.settingsTarget, 'name'), 'renamed');
		await flush();

		const save = button(ui.barTarget, 'Save');
		assert.ok(save, 'a fully immediate section uses the plain Save label');
		assert.equal(save.disabled, false);
		save.click();
		await flush();

		assert.equal(updates.length, 1);
		assert.equal(updates[0].name, 'renamed');
		assert.equal(updates[0].memory, 0);
		assert.equal(ui.barTarget.querySelector('[data-carbon-floating-action-bar]'), null);
	} finally {
		ui.destroy();
	}
});

test('a stopped Overview keeps the whole-form immediate save with its runtime fields', async () => {
	const updates = installBase();
	const stoppedServer = create(ServerSchema, {
		id: 'srv-stopped',
		name: 'stopped',
		description: 'description',
		port: 25565,
		maxPlayers: 20,
		memory: 4096,
		mcVersion: '1.21.1',
		loaderVersion: '',
		dockerImage: 'image:one',
		status: ServerStatus.STOPPED
	});
	const ui = mountBoth(stoppedServer);
	try {
		await flush();
		type(control(ui.settingsTarget, 'name'), 'renamed');
		type(control(ui.settingsTarget, 'memory'), '8192');
		await flush();

		const save = button(ui.barTarget, 'Save');
		assert.ok(save, 'a stopped server keeps the immediate path');
		assert.equal(save.disabled, false);
		assert.equal(
			button(ui.barTarget, 'Schedule for next restart'),
			undefined,
			'a stopped whole-form save has nothing to schedule'
		);
		save.click();
		await flush();

		assert.equal(updates.length, 1);
		assert.equal(updates[0].name, 'renamed');
		assert.equal(updates[0].memory, 8192, 'the stopped runtime value is sent immediately');
	} finally {
		ui.destroy();
	}
});

test('a blank name is excluded while the valid description saves and stays editable', async () => {
	const updates = installBase();
	const ui = mountBoth();
	try {
		await flush();
		type(control(ui.settingsTarget, 'name'), '   ');
		type(control(ui.settingsTarget, 'description'), 'edited description');
		await flush();

		const save = button(ui.barTarget, 'Save now');
		assert.ok(save);
		assert.match(save.title, /Save the fields that can be applied now\./);
		assert.equal(
			(ui.settingsTarget.textContent?.match(/Enter a server name before saving\./g) ?? []).length,
			1,
			'the inline field error is the only copy of the validation'
		);
		save.click();
		await flush();

		assert.equal(updates.length, 1);
		assert.equal(updates[0].description, 'edited description');
		assert.equal(updates[0].name, '', 'the empty name is not sent as a write');
		assert.equal(
			control(ui.settingsTarget, 'name').value,
			'   ',
			'the invalid field stays editable'
		);
		assert.equal(
			control(ui.settingsTarget, 'name').getAttribute('aria-invalid'),
			'true',
			'the field still exposes its invalid state after the partial save'
		);
		assert.match(
			ui.settingsTarget.querySelector('#name-desc')?.textContent ?? '',
			/Enter a server name before saving\./,
			'the inline field error explains why the name was excluded'
		);
	} finally {
		ui.destroy();
	}
});

test('a stopped partial save keeps the excluded invalid name dirty', async () => {
	const updates = installBase();
	const stoppedServer = create(ServerSchema, {
		id: 'srv-stopped-partial',
		name: 'stopped',
		description: 'description',
		port: 25565,
		maxPlayers: 20,
		memory: 4096,
		mcVersion: '1.21.1',
		loaderVersion: '',
		dockerImage: 'image:one',
		status: ServerStatus.STOPPED
	});
	const ui = mountBoth(stoppedServer);
	try {
		await flush();
		type(control(ui.settingsTarget, 'name'), '   ');
		type(control(ui.settingsTarget, 'memory'), '8192');
		await flush();

		const save = button(ui.barTarget, 'Save now');
		assert.ok(save, 'the valid memory write is still offered');
		save.click();
		await flush();

		assert.equal(updates.length, 1);
		assert.equal(updates[0].memory, 8192);
		assert.equal(updates[0].name, '', 'the invalid name is not sent');
		assert.equal(
			control(ui.settingsTarget, 'name').value,
			'   ',
			'the excluded name is not re-baselined as saved'
		);
		const remaining = button(ui.barTarget, 'Save');
		assert.ok(remaining);
		assert.equal(remaining.disabled, true, 'only the invalid draft remains');
		assert.match(remaining.title, /No changed fields can be applied now\./);
		assert.equal(
			(ui.settingsTarget.textContent?.match(/Enter a server name before saving\./g) ?? []).length,
			1,
			'the inline field error is the only copy of the validation'
		);
	} finally {
		ui.destroy();
	}
});

test('clearing the description saves an explicit clear instead of a no-op', async () => {
	const updates = installBase();
	const ui = mountBoth();
	try {
		await flush();
		type(control(ui.settingsTarget, 'description'), '');
		await flush();

		const save = button(ui.barTarget, 'Save');
		assert.ok(save);
		assert.equal(save.disabled, false, 'a deliberate description clear is a real write');
		save.click();
		await flush();

		assert.equal(updates.length, 1);
		assert.equal(updates[0].description, '');
		assert.equal(updates[0].clearDescription, true);
		assert.equal(
			updates[0].name,
			'',
			'an unrelated unchanged name is not sent with the description clear'
		);
		assert.equal(control(ui.settingsTarget, 'description').value, '');
		assert.equal(ui.barTarget.querySelector('[data-carbon-floating-action-bar]'), null);
	} finally {
		ui.destroy();
	}
});

test('a failed description clear keeps the empty draft for retry', async () => {
	const updates = installBase();
	let fail = true;
	(rpcClient as unknown as { server: Record<string, unknown> }).server = {
		updateServer: async (request: Record<string, unknown>) => {
			if (fail) {
				fail = false;
				throw new Error('description clear failed');
			}
			updates.push(request);
			return {};
		}
	};
	const ui = mountBoth();
	try {
		await flush();
		type(control(ui.settingsTarget, 'description'), '');
		await flush();

		button(ui.barTarget, 'Save')!.click();
		await flush();
		assert.equal(updates.length, 0);
		assert.ok(
			toasts.some((entry) => entry.includes('Failed to update server settings')),
			'the failure is reported instead of claiming the clear succeeded'
		);
		assert.equal(control(ui.settingsTarget, 'description').value, '', 'the empty draft is kept');

		const retry = button(ui.barTarget, 'Save');
		assert.ok(retry, 'the retry remains available');
		assert.equal(retry.disabled, false);
		retry.click();
		await flush();
		assert.equal(updates.length, 1);
		assert.equal(updates[0].clearDescription, true);
	} finally {
		ui.destroy();
	}
});

test('a failed metadata save keeps the draft and retry succeeds', async () => {
	const updates = installBase();
	let fail = true;
	(rpcClient as unknown as { server: Record<string, unknown> }).server = {
		updateServer: async (request: Record<string, unknown>) => {
			if (fail) {
				fail = false;
				throw new Error('permission denied');
			}
			updates.push(request);
			return {};
		}
	};
	const ui = mountBoth();
	try {
		await flush();
		type(control(ui.settingsTarget, 'name'), 'renamed');
		await flush();

		button(ui.barTarget, 'Save')!.click();
		await flush();
		assert.equal(updates.length, 0);
		assert.ok(
			toasts.some((entry) => entry.includes('Failed to update server settings')),
			'the existing failed-RPC handling is preserved'
		);
		assert.equal(control(ui.settingsTarget, 'name').value, 'renamed', 'the draft is kept');

		button(ui.barTarget, 'Save')!.click();
		await flush();
		assert.equal(updates.length, 1, 'the retry sends the same unchanged draft once');
		assert.equal(updates[0].name, 'renamed');
	} finally {
		ui.destroy();
	}
});

test('an active Configuration section is never counted as saved by a mixed immediate action', async () => {
	const updates = installBase();
	const configRequests: Array<Record<string, unknown>> = [];
	(rpcClient as unknown as { config: Record<string, unknown> }).config = {
		getServerConfig: async () => ({ categories: activeConfig('live') }),
		getUpdateBatch: async () => closedBatch(),
		updateServerConfig: async (request: Record<string, unknown>) => {
			configRequests.push(request);
			return { categories: activeConfig('live') };
		},
		discardUpdateBatch: async () => ({})
	};

	const settingsTarget = document.createElement('div');
	const configTarget = document.createElement('div');
	const barTarget = document.createElement('div');
	document.body.append(settingsTarget, configTarget, barTarget);
	const settingsUi = mount(ServerSettings as never, {
		target: settingsTarget,
		props: { server }
	});
	const configUi = mount(ServerConfiguration as never, {
		target: configTarget,
		props: { server }
	});
	const barUi = mount(CarbonFloatingActionBar as never, {
		target: barTarget,
		props: { serverId: server.id }
	});
	try {
		await flush();
		type(control(settingsTarget, 'name'), 'renamed');
		editMotd(configTarget, 'scheduled-only');
		await flush();

		const save = button(barTarget, 'Save now');
		assert.ok(save, 'the mixed action labels its partial scope');
		assert.match(save.title, /not confirmed stopped/);
		save.click();
		await flush();

		assert.equal(updates.length, 1, 'the safe Overview metadata saved');
		assert.equal(updates[0].name, 'renamed');
		assert.equal(configRequests.length, 0, 'the active Configuration section never applies now');
		assert.ok(barTarget.querySelector('[data-carbon-floating-action-bar]'));
		assert.match(
			barTarget.querySelector('[role="status"]')?.textContent ?? '',
			/Server Configuration: The server is not confirmed stopped/,
			'the aggregate names the still-unsaved section and its reason'
		);
		assert.ok(button(barTarget, 'Schedule changes'), 'the configuration schedule stays available');
	} finally {
		unmount(settingsUi);
		unmount(configUi);
		unmount(barUi);
		dirtySections.unregister('overview');
		dirtySections.unregister('configuration');
		settingsTarget.remove();
		configTarget.remove();
		barTarget.remove();
	}
});

test('a valid edit typed during Save all keeps Overview out of the fully-saved summary', async () => {
	const updates: Array<Record<string, unknown>> = [];
	let release!: () => void;
	const gate = new Promise<void>((resolve) => {
		release = resolve;
	});
	installBase();
	(rpcClient as unknown as { server: Record<string, unknown> }).server = {
		updateServer: async (request: Record<string, unknown>) => {
			updates.push(request);
			await gate;
			return {};
		}
	};
	const ui = mountBoth();
	const configurationDirty = { value: true };
	const registerConfiguration = () =>
		dirtySections.register({
			id: 'configuration',
			label: 'Server Configuration',
			isDirty: () => configurationDirty.value,
			saving: () => false,
			save: async () => {
				configurationDirty.value = false;
				// Plain fixture state has no signal: re-registering re-emits the
				// registry so the bar sees the completed section, as a real section's
				// reactive state would.
				registerConfiguration();
			},
			undo: () => {}
		});
	registerConfiguration();
	try {
		await flush();
		type(control(ui.settingsTarget, 'name'), 'saved name');
		await flush();
		button(ui.barTarget, 'Save all')!.click();
		await flush(20);
		assert.equal(updates.length, 1, 'Overview started its save first');
		assert.equal(updates[0].name, 'saved name');

		// A newer valid metadata edit arrives while the first request is in flight.
		type(control(ui.settingsTarget, 'description'), 'typed during save');
		await flush(10);
		release();
		await flush(150);

		assert.equal(
			control(ui.settingsTarget, 'description').value,
			'typed during save',
			'the concurrent valid edit is retained'
		);
		const remaining = button(ui.barTarget, 'Save');
		assert.ok(
			remaining,
			`the concurrent edit keeps the bar available: ${ui.barTarget.textContent ?? '<empty>'}`
		);
		assert.equal(remaining.disabled, false, 'the newer valid edit can still be saved');
		assert.match(
			ui.barTarget.querySelector('[role="status"]')?.textContent ?? '',
			/Saved Server Configuration\./,
			'only the fully saved section is counted'
		);
		assert.doesNotMatch(
			ui.barTarget.querySelector('[role="status"]')?.textContent ?? '',
			/Saved 2 sections/,
			'a valid in-flight edit prevents a whole-section success claim'
		);
		assert.doesNotMatch(
			toasts.join(' '),
			/Saved 2 sections/,
			'no aggregate success toast overstates the save'
		);
	} finally {
		release();
		ui.destroy();
		dirtySections.unregister('configuration');
	}
});

test('a newer Overview edit while a later save resolves is not reported as fully saved', async () => {
	const updates = installBase();
	const ui = mountBoth();
	// Let the real Overview register before the later Configuration fixture so
	// Save all starts Overview first, as the production mount order does.
	await flush();
	let releaseConfiguration!: () => void;
	const configurationGate = new Promise<void>((resolve) => {
		releaseConfiguration = resolve;
	});
	let configurationSaves = 0;
	const configurationDirty = { value: true };
	const registerConfiguration = () =>
		dirtySections.register({
			id: 'configuration',
			label: 'Server Configuration',
			isDirty: () => configurationDirty.value,
			saving: () => false,
			save: async () => {
				configurationSaves += 1;
				await configurationGate;
				configurationDirty.value = false;
				registerConfiguration();
			},
			undo: () => {}
		});
	registerConfiguration();
	try {
		await flush();
		type(control(ui.settingsTarget, 'name'), 'saved name');
		await flush();
		button(ui.barTarget, 'Save all')!.click();
		await flush(20);
		assert.equal(updates.length, 1, 'Overview saved first');
		assert.equal(configurationSaves, 1, 'the later Configuration save is still unresolved');

		// The newer valid Overview edit arrives after its own save resolved but
		// before the later Configuration save finishes.
		type(control(ui.settingsTarget, 'description'), 'newer overview edit');
		await flush(10);
		releaseConfiguration();
		await flush(150);

		const status = ui.barTarget.querySelector('[role="status"]')?.textContent ?? '';
		assert.match(status, /Saved Server Configuration\./, 'the clean section is still named');
		assert.doesNotMatch(status, /Saved 2 sections/, 'the newer Overview edit is not fully saved');
		assert.match(
			status,
			/Server Settings: earlier fields saved; newer unsaved changes remain\./,
			'the retained valid Overview draft is still reported'
		);
		assert.doesNotMatch(
			toasts.join(' '),
			/Saved 2 sections/,
			'no aggregate success toast overstates the save'
		);
		assert.equal(
			control(ui.settingsTarget, 'description').value,
			'newer overview edit',
			'the newer Overview edit is retained'
		);
	} finally {
		releaseConfiguration();
		ui.destroy();
		dirtySections.unregister('configuration');
	}
});

test('an edit typed while a metadata save is in flight stays dirty', async () => {
	const updates: Array<Record<string, unknown>> = [];
	let release!: () => void;
	const gate = new Promise<void>((resolve) => {
		release = resolve;
	});
	installBase();
	(rpcClient as unknown as { server: Record<string, unknown> }).server = {
		updateServer: async (request: Record<string, unknown>) => {
			updates.push(request);
			await gate;
			return {};
		}
	};
	const ui = mountBoth();
	try {
		await flush();
		type(control(ui.settingsTarget, 'name'), 'saved name');
		await flush();
		button(ui.barTarget, 'Save')!.click();
		await flush(20);
		type(control(ui.settingsTarget, 'description'), 'typed during save');
		await flush(10);
		release();
		await flush();

		assert.equal(updates.length, 1);
		assert.equal(updates[0].name, 'saved name');
		assert.equal(updates[0].description, '', 'the in-flight save carries the click-time snapshot');
		assert.equal(
			control(ui.settingsTarget, 'description').value,
			'typed during save',
			'the concurrent edit is not dropped'
		);
		const save = button(ui.barTarget, 'Save');
		assert.ok(save, 'the concurrent edit keeps the bar available');
		assert.equal(save.disabled, false);
	} finally {
		ui.destroy();
	}
});
