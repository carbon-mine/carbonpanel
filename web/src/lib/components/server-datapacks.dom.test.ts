// SPDX-License-Identifier: MPL-2.0
// Real-DOM coverage for the Datapacks tab: a delete failure already toasted by
// the RPC interceptor adds no component toast, while an unmarked failure still
// toasts exactly once.
import test, { afterEach } from 'node:test';
import assert from 'node:assert/strict';
import { Code, ConnectError } from '@connectrpc/connect';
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

mock.module('$lib/utils/chunked-upload', () => ({
	uploadFile: async (file: File) => ({ sessionId: `session-${file.name}` }),
	cancelUpload: async () => {}
}));

const { mount, unmount } = await import('svelte');
const { create } = await import('@bufbuild/protobuf');

mock.module('$lib/components/datapack-browser-dialog.svelte', () => ({ default: () => null }));

const { rpcClient } = await import('$lib/api/rpc-client');
const { refreshScheduledBatch } = await import('$lib/stores/scheduled-batch');
const originalDatapackClient = rpcClient.datapack;
const originalConfigClient = rpcClient.config;
let configStubbed = false;
afterEach(() => {
	errorToasts.length = 0;
	successToasts.length = 0;
	configStubbed = false;
	(rpcClient as unknown as { datapack: typeof originalDatapackClient }).datapack =
		originalDatapackClient;
	(rpcClient as unknown as { config: typeof originalConfigClient }).config = originalConfigClient;
});
const { InstalledDatapackSchema } = await import('$lib/proto/carbonpanel/v1/datapack_pb');
const { ServerSchema, ServerStatus } = await import('$lib/proto/carbonpanel/v1/common_pb');
const { default: ServerDatapacks } = await import('./server-datapacks.svelte');

const flush = async (ms = 80) => {
	await new Promise((resolve) => setTimeout(resolve, ms));
};

function taggedError(message: string): Error {
	return Object.assign(new Error(message), { __rpcToasted: true });
}

const datapack = create(InstalledDatapackSchema, {
	fileName: 'example.zip',
	displayName: 'Example',
	size: 2048n,
	packFormat: '48'
});

type DatapackUploadRequest = {
	serverId?: string;
	uploadSessionId?: string;
	fileName?: string;
	stage?: boolean;
	expectedBatchId?: string;
	expectedBatchRevision?: bigint;
};

type DatapackClient = {
	listDatapacks: () => Promise<{ datapacks: unknown[] }>;
	deleteDatapack: () => Promise<unknown>;
	uploadDatapack: (request?: DatapackUploadRequest) => Promise<unknown>;
	installDatapack: (request?: {
		serverId?: string;
		datapackId?: string;
		gameVersion?: string;
		indexer?: string;
		stage?: boolean;
		expectedBatchId?: string;
		expectedBatchRevision?: bigint;
	}) => Promise<unknown>;
};

function stubDatapackClient(overrides: Partial<DatapackClient> = {}): DatapackClient {
	const stub: DatapackClient = {
		listDatapacks: async () => ({ datapacks: [datapack] }),
		deleteDatapack: async () => ({}),
		uploadDatapack: async () => ({}),
		installDatapack: async () => ({}),
		...overrides
	};
	(rpcClient as unknown as { datapack: DatapackClient }).datapack = stub;
	return stub;
}

type ConfigClient = {
	getUpdateBatch: (request?: { serverId?: string }) => Promise<{
		open: boolean;
		batchId: string;
		window: number;
		applyAtUnix: bigint;
		idleMinutes: number;
		revision: bigint;
		legacyCron: boolean;
		items: unknown[];
	}>;
};

function stubConfigClient(overrides: Partial<ConfigClient> = {}): ConfigClient {
	configStubbed = true;
	const stub: ConfigClient = {
		getUpdateBatch: async () => ({
			open: false,
			batchId: '',
			window: 0,
			applyAtUnix: 0n,
			idleMinutes: 0,
			revision: 0n,
			legacyCron: false,
			items: []
		}),
		...overrides
	};
	(rpcClient as unknown as { config: ConfigClient }).config = stub;
	return stub;
}

type BatchRead = Awaited<ReturnType<ConfigClient['getUpdateBatch']>>;

const server = create(ServerSchema, {
	id: 'srv-1',
	name: 'survival',
	containerId: 'container-1',
	status: ServerStatus.RUNNING,
	mcVersion: '1.21'
});

function mountUi() {
	if (!configStubbed) stubConfigClient();
	const target = document.createElement('div');
	document.body.appendChild(target);
	const instance = mount(ServerDatapacks as never, { target, props: { server } });
	return {
		target,
		unmount() {
			unmount(instance);
			target.remove();
		}
	};
}

function clickDelete(target: HTMLElement): void {
	const button = target.querySelector('[aria-label="Delete Example"]') as HTMLButtonElement | null;
	assert.ok(button, 'the installed datapack exposes a delete action');
	button.click();
}

function selectUpload(target: HTMLElement, name: string): void {
	const input = target.querySelector<HTMLInputElement>('input[type="file"]');
	assert.ok(input, 'the datapacks tab renders a file input');
	Object.defineProperty(input, 'files', {
		configurable: true,
		value: [new File(['zip'], name, { type: 'application/zip' })]
	});
	input.dispatchEvent(new Event('change', { bubbles: true }));
}

function selectStaged(target: HTMLElement): void {
	const radio = target.querySelector<HTMLInputElement>('input[value="scheduled"]');
	assert.ok(radio, 'the datapacks tab exposes the staged install choice');
	radio.click();
}

test('a tagged datapack-delete failure adds no component toast', async () => {
	stubDatapackClient({
		deleteDatapack: async () => {
			throw taggedError('Delete rejected.');
		}
	});
	const ui = mountUi();
	try {
		await flush();
		clickDelete(ui.target);
		await flush();
		assert.deepEqual(errorToasts, []);
	} finally {
		ui.unmount();
	}
});

test('an unmarked datapack-delete failure produces exactly one component toast', async () => {
	stubDatapackClient({
		deleteDatapack: async () => {
			throw new Error('plain failure');
		}
	});
	const ui = mountUi();
	try {
		await flush();
		clickDelete(ui.target);
		await flush();
		assert.deepEqual(errorToasts, ['plain failure']);
	} finally {
		ui.unmount();
	}
});

test('the staged choice uploads through the existing batch instead of the live world', async () => {
	const uploads: DatapackUploadRequest[] = [];
	stubDatapackClient({
		uploadDatapack: async (request) => {
			uploads.push(request ?? {});
			return { staged: true };
		}
	});
	const batchReads: string[] = [];
	stubConfigClient({
		getUpdateBatch: async (request) => {
			batchReads.push(request?.serverId ?? '');
			return {
				open: true,
				batchId: 'batch-1',
				window: 0,
				applyAtUnix: 0n,
				idleMinutes: 0,
				revision: 1n,
				legacyCron: false,
				items: []
			};
		}
	});
	const ui = mountUi();
	try {
		await flush();
		selectUpload(ui.target, 'live-pack.zip');
		await flush();
		assert.equal(uploads.length, 1);
		assert.equal(uploads[0].stage, false, 'the default keeps the existing live install path');
		assert.deepEqual(batchReads, ['srv-1'], 'the mount reads the one shared batch');

		selectStaged(ui.target);
		await flush();
		const hint = ui.target.querySelector('[data-testid="datapack-stage-hint"]');
		assert.ok(hint, 'the staged choice explains that the live world is unchanged');

		selectUpload(ui.target, 'staged-pack.zip');
		await flush();
		assert.equal(uploads.length, 2);
		assert.equal(uploads[1].stage, true, 'only the stage flag changes, not the install payload');
		assert.equal(uploads[1].fileName, 'staged-pack.zip');
		assert.equal(uploads[1].expectedBatchId, 'batch-1', 'the reviewed batch identity travels');
		assert.equal(uploads[1].expectedBatchRevision, 1n, 'the reviewed revision travels');
		assert.deepEqual(
			batchReads,
			['srv-1', 'srv-1'],
			'the shared scheduled-batch read is refreshed after staging'
		);
		assert.match(successToasts.at(-1) ?? '', /Scheduled update card/);
	} finally {
		ui.unmount();
	}
});

test('a legacy cron batch disables staging but leaves the direct install available', async () => {
	stubConfigClient({
		getUpdateBatch: async () => ({
			open: true,
			batchId: 'legacy-1',
			window: 0,
			applyAtUnix: 0n,
			idleMinutes: 0,
			revision: 0n,
			legacyCron: true,
			items: []
		})
	});
	const uploads: DatapackUploadRequest[] = [];
	stubDatapackClient({
		uploadDatapack: async (request) => {
			uploads.push(request ?? {});
			return {};
		}
	});
	const ui = mountUi();
	try {
		await flush();
		const radio = ui.target.querySelector<HTMLInputElement>('input[value="scheduled"]');
		assert.ok(radio);
		assert.equal(radio.disabled, true, 'legacy cron cannot take a staged datapack');
		const status = ui.target.querySelector('[data-testid="datapack-stage-status"]');
		assert.match(status?.textContent ?? '', /legacy cron/i);
		assert.match(status?.textContent ?? '', /Install now is still available/);

		selectUpload(ui.target, 'direct.zip');
		await flush();
		assert.equal(uploads.length, 1);
		assert.equal(uploads[0].stage, false, 'the direct path is not status-gated');
	} finally {
		ui.unmount();
	}
});

test('a failed batch read disables staging and its retry restores the choice', async () => {
	let reads = 0;
	stubConfigClient({
		getUpdateBatch: async () => {
			reads += 1;
			if (reads === 1) throw new Error('unavailable');
			return {
				open: false,
				batchId: '',
				window: 0,
				applyAtUnix: 0n,
				idleMinutes: 0,
				revision: 0n,
				legacyCron: false,
				items: []
			};
		}
	});
	const ui = mountUi();
	try {
		await flush();
		const radio = ui.target.querySelector<HTMLInputElement>('input[value="scheduled"]');
		assert.ok(radio);
		assert.equal(radio.disabled, true, 'an unknown batch cannot take a staged datapack');
		const status = ui.target.querySelector('[data-testid="datapack-stage-status"]');
		assert.ok(status, ui.target.innerHTML);
		assert.equal(status?.getAttribute('role'), 'alert');
		assert.match(status?.textContent ?? '', /Could not read the scheduled batch/);

		const retry = Array.from(ui.target.querySelectorAll('button')).find((button) =>
			button.textContent?.includes('Retry')
		);
		assert.ok(retry, 'the inline control offers the shared read retry');
		retry.click();
		await flush();
		assert.equal(radio.disabled, false, 'a settled read restores staging');
	} finally {
		ui.unmount();
	}
});

test('a transient same-server refresh keeps the staged choice and blocks live upload', async () => {
	let resolveRefresh: (value: BatchRead) => void = () => {};
	let reads = 0;
	const eligible: BatchRead = {
		open: true,
		batchId: 'batch-1',
		window: 0,
		applyAtUnix: 0n,
		idleMinutes: 0,
		revision: 1n,
		legacyCron: false,
		items: []
	};
	stubConfigClient({
		getUpdateBatch: async () => {
			reads += 1;
			if (reads === 1) return eligible;
			return await new Promise<BatchRead>((resolve) => {
				resolveRefresh = resolve;
			});
		}
	});
	stubDatapackClient();
	const ui = mountUi();
	try {
		await flush();
		selectStaged(ui.target);
		await flush();
		const staged = ui.target.querySelector<HTMLInputElement>('input[value="scheduled"]');
		const upload = ui.target.querySelector<HTMLButtonElement>('[data-testid="datapack-upload"]');
		assert.ok(staged);
		assert.ok(upload);
		assert.equal(staged.checked, true);
		assert.equal(upload.disabled, false);

		const refresh = refreshScheduledBatch('srv-1');
		await flush();
		assert.equal(staged.checked, true, 'a transient refresh keeps the staged selection');
		assert.equal(
			upload.disabled,
			true,
			'a staged selection cannot upload live while eligibility is unknown'
		);
		const status = ui.target.querySelector('[data-testid="datapack-stage-status"]');
		assert.match(status?.textContent ?? '', /Reading the scheduled batch/);

		resolveRefresh(eligible);
		await refresh;
		await flush();
		assert.equal(staged.checked, true, 'the settled eligible read keeps the staged choice');
		assert.equal(upload.disabled, false, 'the settled eligible read restores upload');
	} finally {
		ui.unmount();
	}
});

test('a staged refusal refreshes the reviewed batch and reports once', async () => {
	const reads: string[] = [];
	stubConfigClient({
		getUpdateBatch: async (request) => {
			reads.push(request?.serverId ?? '');
			return {
				open: false,
				batchId: '',
				window: 0,
				applyAtUnix: 0n,
				idleMinutes: 0,
				revision: 0n,
				legacyCron: false,
				items: []
			};
		}
	});
	const uploads: DatapackUploadRequest[] = [];
	stubDatapackClient({
		uploadDatapack: async (request) => {
			uploads.push(request ?? {});
			throw new Error('The scheduled batch changed since it was reviewed.');
		}
	});
	const ui = mountUi();
	try {
		await flush();
		selectStaged(ui.target);
		await flush();
		selectUpload(ui.target, 'refused.zip');
		await flush();
		assert.equal(uploads.length, 1);
		assert.equal(uploads[0].stage, true);
		assert.equal(uploads[0].expectedBatchId, '', 'no open batch was reviewed');
		assert.equal(uploads[0].expectedBatchRevision, 0n);
		assert.deepEqual(
			errorToasts,
			['The scheduled batch changed since it was reviewed.'],
			'the refusal is reported once'
		);
		assert.deepEqual(reads, ['srv-1', 'srv-1'], 'the refusal refreshes the shared batch');
	} finally {
		ui.unmount();
	}
});

test('a failed-precondition refusal falls back to the live choice', async () => {
	const reads: string[] = [];
	stubConfigClient({
		getUpdateBatch: async (request) => {
			reads.push(request?.serverId ?? '');
			return {
				open: false,
				batchId: '',
				window: 0,
				applyAtUnix: 0n,
				idleMinutes: 0,
				revision: 0n,
				legacyCron: false,
				items: []
			};
		}
	});
	stubDatapackClient({
		uploadDatapack: async () => {
			throw new ConnectError(
				'The scheduled batch changed since it was reviewed.',
				Code.FailedPrecondition
			);
		}
	});
	const ui = mountUi();
	try {
		await flush();
		selectStaged(ui.target);
		await flush();
		selectUpload(ui.target, 'refused.zip');
		await flush();
		const live = ui.target.querySelector<HTMLInputElement>('input[value="now"]');
		const staged = ui.target.querySelector<HTMLInputElement>('input[value="scheduled"]');
		assert.ok(live && staged, 'the install timing choices remain mounted');
		assert.equal(live.checked, true, 'the refusal returns to the live choice');
		assert.equal(staged.checked, false);
		const upload = ui.target.querySelector<HTMLInputElement>('input[type="file"]');
		assert.ok(upload, 'the upload input remains mounted');
		assert.equal(upload.disabled, false, 'the refused upload re-enables');
		assert.deepEqual(reads, ['srv-1', 'srv-1'], 'the refusal refreshes the shared batch');
	} finally {
		ui.unmount();
	}
});
