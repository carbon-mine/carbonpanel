// SPDX-License-Identifier: MPL-2.0
// Real-DOM coverage for the staged-config view after moving from REST to the
// generated StagedConfigService RPCs.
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

const errorToasts: string[] = [];
const successToasts: string[] = [];
mock.module('svelte-sonner', () => ({
	toast: {
		error: (message: unknown) => errorToasts.push(String(message)),
		success: (message: unknown) => successToasts.push(String(message))
	}
}));

const { mount, unmount } = await import('svelte');
const { create } = await import('@bufbuild/protobuf');
const { Code, ConnectError } = await import('@connectrpc/connect');

const { rpcClient } = await import('$lib/api/rpc-client');
const originalStagedConfigClient = rpcClient.stagedConfig;
afterEach(() => {
	errorToasts.length = 0;
	successToasts.length = 0;
	(rpcClient as unknown as { stagedConfig: typeof originalStagedConfigClient }).stagedConfig =
		originalStagedConfigClient;
});
const { StagedConfigChangeSchema } = await import('$lib/proto/carbonpanel/v1/staged_config_pb');
const { default: StagedConfigView } = await import('./staged-config-view.svelte');

const flush = async (ms = 80) => {
	await new Promise((resolve) => setTimeout(resolve, ms));
};

const stagedChange = create(StagedConfigChangeSchema, {
	id: 'staged-1',
	serverId: 'srv-1',
	payload: '{"motd":"Event night!"}',
	applyMode: 'on_restart',
	cronExpr: '0 3 * * *',
	status: 'staged',
	createdAt: '2026-12-01T10:00:00Z'
});

type RequestLike = {
	serverId?: string;
	status?: string;
	changes?: string;
	applyMode?: string;
	cronExpr?: string;
	stagedId?: string;
};

type StagedConfigClient = {
	listStagedChanges: (
		request: RequestLike,
		options?: unknown
	) => Promise<{ changes: unknown[]; count: number }>;
	stageConfigChange: (request: RequestLike, options?: unknown) => Promise<{ change: unknown }>;
	applyStagedChange: (
		request: RequestLike,
		options?: unknown
	) => Promise<{ success: boolean; change: unknown }>;
	discardStagedChange: (request: RequestLike, options?: unknown) => Promise<{ success: boolean }>;
};

function stubStagedConfig(overrides: Partial<StagedConfigClient> = {}) {
	const calls = {
		list: [] as RequestLike[],
		stage: [] as RequestLike[],
		apply: [] as RequestLike[],
		discard: [] as RequestLike[]
	};
	const stub: StagedConfigClient = {
		listStagedChanges: async (request, options) => {
			calls.list.push(request);
			return overrides.listStagedChanges
				? overrides.listStagedChanges(request, options)
				: { changes: [stagedChange], count: 1 };
		},
		stageConfigChange: async (request, options) => {
			calls.stage.push(request);
			return overrides.stageConfigChange
				? overrides.stageConfigChange(request, options)
				: { change: stagedChange };
		},
		applyStagedChange: async (request, options) => {
			calls.apply.push(request);
			return overrides.applyStagedChange
				? overrides.applyStagedChange(request, options)
				: { success: true, change: stagedChange };
		},
		discardStagedChange: async (request, options) => {
			calls.discard.push(request);
			return overrides.discardStagedChange
				? overrides.discardStagedChange(request, options)
				: { success: true };
		}
	};
	(rpcClient as unknown as { stagedConfig: StagedConfigClient }).stagedConfig = stub;
	return { calls, stub };
}

function mountUi() {
	const target = document.createElement('div');
	document.body.appendChild(target);
	const instance = mount(StagedConfigView as never, {
		target,
		props: { serverId: 'srv-1' }
	});
	return {
		target,
		unmount() {
			unmount(instance);
			target.remove();
		}
	};
}

function buttonByText(root: ParentNode, text: string): HTMLButtonElement | undefined {
	return Array.from(root.querySelectorAll('button')).find((button) =>
		button.textContent?.includes(text)
	) as HTMLButtonElement | undefined;
}

function setJsonPayload(target: HTMLElement, value: string): void {
	const textarea = target.querySelector('textarea');
	assert.ok(textarea, 'the stage form exposes a JSON textarea');
	textarea.value = value;
	textarea.dispatchEvent(new Event('input', { bubbles: true }));
}

test('lists staged changes through the generated RPC with the staged filter', async () => {
	const { calls } = stubStagedConfig();
	const ui = mountUi();
	try {
		await flush();
		assert.equal(calls.list.length, 1);
		assert.equal(calls.list[0].serverId, 'srv-1');
		assert.equal(calls.list[0].status, 'staged');
		assert.match(ui.target.textContent ?? '', /1 staged/);
		assert.match(ui.target.textContent ?? '', /on restart/);
		assert.match(ui.target.textContent ?? '', /Event night!/);
	} finally {
		ui.unmount();
	}
});

test('a list failure keeps the empty state and only logs the error', async () => {
	stubStagedConfig({
		listStagedChanges: async () => {
			throw new Error('List failed');
		}
	});
	const ui = mountUi();
	try {
		await flush();
		assert.match(ui.target.textContent ?? '', /No staged changes/);
		assert.deepEqual(errorToasts, []);
	} finally {
		ui.unmount();
	}
});

test('stages the parsed payload as a JSON string and reloads with the staged filter', async () => {
	const { calls } = stubStagedConfig({
		listStagedChanges: async () => ({ changes: [], count: 0 })
	});
	const ui = mountUi();
	try {
		await flush();
		assert.match(ui.target.textContent ?? '', /No staged changes/);

		setJsonPayload(ui.target, '{"motd":"Event night!","difficulty":"hard"}');
		const stage = buttonByText(ui.target, 'Stage change');
		assert.ok(stage, 'the stage form exposes the stage action');
		stage.click();
		await flush();

		assert.equal(calls.stage.length, 1);
		assert.equal(calls.stage[0].serverId, 'srv-1');
		assert.equal(calls.stage[0].changes, '{"motd":"Event night!","difficulty":"hard"}');
		assert.equal(calls.stage[0].applyMode, 'on_restart');
		assert.equal(calls.stage[0].cronExpr, '0 3 * * *');
		assert.deepEqual(successToasts, ['Change staged — applies on next restart']);
		assert.ok(calls.list.length >= 2, 'staging reloads the staged list');
		assert.equal(calls.list.at(-1)?.status, 'staged');
	} finally {
		ui.unmount();
	}
});

test('rejects invalid and empty JSON before calling the stage RPC', async () => {
	const { calls } = stubStagedConfig({
		listStagedChanges: async () => ({ changes: [], count: 0 })
	});
	const ui = mountUi();
	try {
		await flush();

		setJsonPayload(ui.target, '{not json');
		buttonByText(ui.target, 'Stage change')?.click();
		await flush();
		assert.equal(calls.stage.length, 0);
		assert.deepEqual(errorToasts, ['Stage payload must be valid JSON']);

		setJsonPayload(ui.target, '{}');
		buttonByText(ui.target, 'Stage change')?.click();
		await flush();
		assert.equal(calls.stage.length, 0);
		assert.deepEqual(errorToasts.at(-1), 'Stage payload is empty — nothing to record');
	} finally {
		ui.unmount();
	}
});

test('surfaces the ConnectError message when staging fails', async () => {
	stubStagedConfig({
		listStagedChanges: async () => ({ changes: [], count: 0 }),
		stageConfigChange: async () => {
			throw new ConnectError('Cron expression rejected', Code.InvalidArgument);
		}
	});
	const ui = mountUi();
	try {
		await flush();
		setJsonPayload(ui.target, '{"motd":"Event night!"}');
		buttonByText(ui.target, 'Stage change')?.click();
		await flush();
		assert.deepEqual(errorToasts, ['Cron expression rejected']);
	} finally {
		ui.unmount();
	}
});

test('applies a staged change by id and reloads the staged list', async () => {
	const { calls } = stubStagedConfig();
	const ui = mountUi();
	try {
		await flush();
		buttonByText(ui.target, 'Apply now')?.click();
		await flush();

		assert.equal(calls.apply.length, 1);
		assert.equal(calls.apply[0].serverId, 'srv-1');
		assert.equal(calls.apply[0].stagedId, 'staged-1');
		assert.deepEqual(successToasts, ['Staged change applied to live config']);
		assert.ok(calls.list.length >= 2, 'applying reloads the staged list');
	} finally {
		ui.unmount();
	}
});

test('discards a staged change after confirmation and reloads the staged list', async () => {
	const { calls } = stubStagedConfig();
	const ui = mountUi();
	try {
		await flush();
		const discard = ui.target.querySelector('[aria-label="Discard"]') as HTMLButtonElement | null;
		assert.ok(discard, 'the staged change exposes a discard action');
		discard.click();
		await flush();

		const confirm = buttonByText(document.body, 'Discard Change');
		assert.ok(confirm, 'the discard confirmation exposes its confirm action');
		confirm.click();
		await flush();

		assert.equal(calls.discard.length, 1);
		assert.equal(calls.discard[0].serverId, 'srv-1');
		assert.equal(calls.discard[0].stagedId, 'staged-1');
		assert.deepEqual(successToasts, ['Staged change discarded']);
		assert.ok(calls.list.length >= 2, 'discarding reloads the staged list');
	} finally {
		ui.unmount();
	}
});
