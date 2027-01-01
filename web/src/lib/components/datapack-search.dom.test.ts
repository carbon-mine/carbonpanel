// SPDX-License-Identifier: MPL-2.0
// Real-DOM coverage for honest datapack provider outcomes: a total outage is
// retryable and never the empty catalog, a partial outage keeps results and
// names the failed provider, and a true empty success keeps the normal copy.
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
mock.module('svelte-sonner', () => ({
	toast: {
		error: () => {},
		success: () => {},
		info: () => {}
	}
}));

const { createClassComponent } = await import('svelte/legacy');
const { rpcClient } = await import('$lib/api/rpc-client');
const { default: DatapackSearch } = await import('./datapack-search.svelte');

const originalDatapack = rpcClient.datapack;
afterEach(() => {
	(rpcClient as unknown as { datapack: typeof originalDatapack }).datapack = originalDatapack;
	document.body.innerHTML = '';
});

const flush = async (ms = 80) => {
	await new Promise((resolve) => setTimeout(resolve, ms));
};

function stubSearch(searchDatapacks: (request: unknown) => Promise<unknown>) {
	(rpcClient as unknown as { datapack: Record<string, unknown> }).datapack = {
		...originalDatapack,
		searchDatapacks
	};
}

function mountSearch() {
	const target = document.createElement('div');
	document.body.appendChild(target);
	const ui = createClassComponent({
		component: DatapackSearch as never,
		target,
		props: {
			gameVersion: '1.21.1',
			actions: () => {}
		}
	});
	return {
		ui,
		destroy() {
			ui.$destroy();
			target.remove();
		}
	};
}

function clickSearch() {
	const button = Array.from(document.body.querySelectorAll('button')).find(
		(candidate) => candidate.textContent?.trim() === 'Search'
	);
	assert.ok(button, 'the search button renders');
	button.click();
}

function clickRetry() {
	const button = Array.from(document.body.querySelectorAll('button')).find(
		(candidate) => candidate.textContent?.trim() === 'Retry'
	);
	assert.ok(button, 'the retry button renders');
	button.click();
}

function datapack(id: string) {
	return {
		id,
		indexer: 'modrinth',
		name: id,
		slug: id,
		summary: `${id} summary`,
		iconUrl: '',
		author: 'author',
		downloadCount: 1n,
		gameVersions: ['1.21.1']
	};
}

test('a total datapack outage is honest and retryable', async () => {
	let searches = 0;
	stubSearch(async () => {
		searches += 1;
		throw new ConnectError(
			'provider search unavailable: no datapack provider responded (modrinth: network error)',
			Code.Unavailable
		);
	});

	const search = mountSearch();
	try {
		clickSearch();
		await flush();
		const text = document.body.textContent ?? '';
		assert.ok(text.includes('provider search unavailable'), 'the outage message is preserved');
		assert.ok(!text.includes('No datapacks found'), 'an outage is not an empty catalog');
		clickRetry();
		await flush();
		assert.equal(searches, 2, 'Retry re-runs the search');
	} finally {
		search.destroy();
	}
});

test('a partial datapack outage keeps results and shows a notice', async () => {
	stubSearch(async () => ({
		datapacks: [datapack('survivor')],
		warnings: ['curseforge: API error, status 503']
	}));

	const search = mountSearch();
	try {
		clickSearch();
		await flush();
		const text = document.body.textContent ?? '';
		assert.ok(text.includes('Some providers are unavailable'), 'partial notice is visible');
		assert.ok(text.includes('curseforge: API error, status 503'), 'failed provider is named');
		assert.ok(text.includes('survivor'), 'surviving results remain visible');
	} finally {
		search.destroy();
	}
});

test('a true empty datapack success keeps the normal empty copy', async () => {
	stubSearch(async () => ({ datapacks: [], warnings: [] }));

	const search = mountSearch();
	try {
		clickSearch();
		await flush();
		const text = document.body.textContent ?? '';
		assert.ok(text.includes('No datapacks found.'), 'normal empty copy is unchanged');
		assert.ok(
			!text.includes('Some providers are unavailable'),
			'empty success has no outage notice'
		);
	} finally {
		search.destroy();
	}
});

test('a total datapack outage after an empty success drops the empty copy', async () => {
	let searches = 0;
	stubSearch(async () => {
		searches += 1;
		if (searches === 1) return { datapacks: [], warnings: [] };
		throw new ConnectError(
			'provider search unavailable: no datapack provider responded (modrinth: network error)',
			Code.Unavailable
		);
	});

	const search = mountSearch();
	try {
		clickSearch();
		await flush();
		assert.ok(
			(document.body.textContent ?? '').includes('No datapacks found.'),
			'the empty success shows the normal empty copy first'
		);

		clickSearch();
		await flush();
		const text = document.body.textContent ?? '';
		assert.ok(text.includes('provider search unavailable'), 'the outage message is visible');
		assert.ok(!text.includes('No datapacks found'), 'the stale empty catalog copy is cleared');
	} finally {
		search.destroy();
	}
});

test('a total datapack outage after a non-empty success drops stale results', async () => {
	let searches = 0;
	stubSearch(async () => {
		searches += 1;
		if (searches === 1) return { datapacks: [datapack('stale-datapack')], warnings: [] };
		throw new ConnectError(
			'provider search unavailable: no datapack provider responded (modrinth: network error)',
			Code.Unavailable
		);
	});

	const search = mountSearch();
	try {
		clickSearch();
		await flush();
		assert.ok(
			(document.body.textContent ?? '').includes('stale-datapack'),
			'the earlier results are visible first'
		);

		clickSearch();
		await flush();
		const text = document.body.textContent ?? '';
		assert.ok(text.includes('provider search unavailable'), 'the outage message is visible');
		assert.ok(!text.includes('stale-datapack'), 'stale results are not left under the outage');
		assert.ok(!text.includes('No datapacks found'), 'an outage is not an empty catalog');
	} finally {
		search.destroy();
	}
});
