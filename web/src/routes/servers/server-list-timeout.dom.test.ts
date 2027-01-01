// SPDX-License-Identifier: MPL-2.0
// Real-DOM coverage for the fleet route's bounded ListServers recovery: a
// request that never settles must replace the skeleton rows with the existing
// failure UI at the deadline, and Retry must load the real inventory.
import test from 'node:test';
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
	page: { url: new URL('http://localhost/servers'), params: {}, data: {} }
}));
mock.module('svelte-sonner', () => ({
	toast: {
		error: () => {},
		success: () => {},
		info: () => {}
	}
}));

const { mount, unmount } = await import('svelte');
const { create } = await import('@bufbuild/protobuf');
const { Code, ConnectError } = await import('@connectrpc/connect');
const { rpcClient } = await import('$lib/api/rpc-client');
const { ServerSchema, ServerStatus } = await import('$lib/proto/carbonpanel/v1/common_pb');
const { serverInventory, withDeadline } = await import('$lib/stores/servers');
const { default: ServersPage } = await import('./+page.svelte');

const originalServerClient = rpcClient.server;

async function until(predicate: () => boolean, timeoutMs = 1000) {
	const deadline = Date.now() + timeoutMs;
	while (Date.now() < deadline) {
		if (predicate()) return;
		await new Promise((resolve) => setTimeout(resolve, 5));
	}
	throw new Error('condition was not reached before the test deadline');
}

test('withDeadline turns a hung call into one DeadlineExceeded and aborts it', async () => {
	let signal: AbortSignal | undefined;
	await assert.rejects(
		withDeadline((next) => {
			signal = next;
			return new Promise<never>(() => {});
		}, 10),
		(error: unknown) => {
			assert.ok(error instanceof ConnectError);
			assert.equal(error.code, Code.DeadlineExceeded);
			return true;
		}
	);
	assert.ok(signal instanceof AbortSignal, 'the deadline is wired to the transport');
	assert.equal(signal.aborted, true, 'the deadline releases the transport');
});

test('withDeadline returns a settled result without waiting for the deadline', async () => {
	const started = Date.now();
	const value = await withDeadline(async () => 'settled', 5_000);
	assert.equal(value, 'settled');
	assert.ok(Date.now() - started < 1_000, 'a settled call does not wait for the deadline');
});

test('Retry supersedes an in-flight background refresh instead of joining it', async () => {
	serverInventory.reset();

	const recovered = [
		create(ServerSchema, {
			id: 'srv-2',
			name: 'recovered-fleet',
			status: ServerStatus.RUNNING
		})
	];
	let calls = 0;
	let abandonBackground: ((error: unknown) => void) | undefined;
	const background = new Promise<never>((_, reject) => {
		abandonBackground = reject;
	});
	(
		rpcClient as unknown as { server: { listServers: (...args: never[]) => Promise<unknown> } }
	).server = {
		listServers: () => {
			calls += 1;
			if (calls === 1) {
				return new Promise((_, reject) => {
					setTimeout(
						() =>
							reject(
								new ConnectError(
									'ListServers did not settle before the deadline.',
									Code.DeadlineExceeded
								)
							),
						20
					);
				});
			}
			// The layout watch can start another hung refresh after the failure.
			if (calls === 2) return background;
			return Promise.resolve({ servers: recovered });
		}
	} as never;

	const target = document.createElement('div');
	document.body.appendChild(target);
	const originalConsoleError = console.error;
	console.error = () => {};
	let instance: ReturnType<typeof mount> | undefined;
	let retried = false;
	let backgroundRefresh: Promise<unknown> | undefined;
	try {
		instance = mount(ServersPage as never, { target });
		const failure = () => target.querySelector('[role="alert"]');
		await until(() => failure() !== null);

		// Simulate the background watch request that is still pending when the
		// user clicks Retry.
		backgroundRefresh = serverInventory.refresh();
		await until(() => calls === 2);
		const retry = Array.from(target.querySelectorAll('button')).find((button) =>
			button.textContent?.includes('Retry')
		);
		assert.ok(retry);
		retried = true;
		retry.click();

		await until(() => target.textContent?.includes('recovered-fleet') === true);
		assert.equal(calls, 3, 'Retry started a fresh ListServers');
		assert.equal(failure(), null, 'Retry cleared the failure surface');
	} finally {
		if (calls >= 2) {
			// Settle the abandoned background request deterministically. On the
			// success path Retry already superseded it, so the inventory must
			// contain this late deadline without the test awaiting it.
			if (!retried) void backgroundRefresh?.catch(() => {});
			abandonBackground?.(
				new ConnectError('ListServers did not settle before the deadline.', Code.DeadlineExceeded)
			);
			await new Promise((resolve) => setTimeout(resolve, 0));
		}
		if (instance) unmount(instance);
		console.error = originalConsoleError;
		target.remove();
		serverInventory.reset();
		(rpcClient as unknown as { server: typeof originalServerClient }).server = originalServerClient;
	}
});

test('a hung ListServers shows Retry at the deadline and Retry loads the fleet', async () => {
	serverInventory.reset();

	const recovered = [
		create(ServerSchema, {
			id: 'srv-1',
			name: 'survival',
			status: ServerStatus.RUNNING
		})
	];
	let calls = 0;
	let options: { headers?: Headers; signal?: AbortSignal } | undefined;
	(
		rpcClient as unknown as { server: { listServers: (...args: never[]) => Promise<unknown> } }
	).server = {
		listServers: (_request: never, next?: { headers?: Headers; signal?: AbortSignal }) => {
			calls += 1;
			options = next;
			if (calls === 1) {
				return new Promise((_, reject) => {
					setTimeout(
						() =>
							reject(
								new ConnectError(
									'ListServers did not settle before the deadline.',
									Code.DeadlineExceeded
								)
							),
						20
					);
				});
			}
			return Promise.resolve({ servers: recovered });
		}
	} as never;

	const target = document.createElement('div');
	document.body.appendChild(target);
	const originalConsoleError = console.error;
	console.error = () => {};
	let instance: ReturnType<typeof mount> | undefined;
	try {
		instance = mount(ServersPage as never, { target });
		const skeleton = () => target.querySelector('[role="status"][aria-label="Loading servers"]');
		const failure = () => target.querySelector('[role="alert"]');
		const retryButton = () =>
			Array.from(target.querySelectorAll('button')).find((button) =>
				button.textContent?.includes('Retry')
			);

		await until(() => skeleton() !== null);
		assert.equal(failure(), null, 'no failure is shown while the request is still pending');
		assert.equal(calls, 1, 'the page starts one ListServers request');
		assert.equal(
			options?.headers?.get('X-Silent-Request'),
			'true',
			'the inventory owns the failure surface, so the call is silent'
		);
		assert.ok(options?.signal instanceof AbortSignal, 'the deadline signal reaches the transport');

		await until(() => failure() !== null);
		assert.equal(skeleton(), null, 'the deadline replaces the skeletons');
		const alert = failure();
		assert.match(alert?.textContent ?? '', /Failed to load servers/);
		assert.match(alert?.textContent ?? '', /timed out/i);

		const retry = retryButton();
		assert.ok(retry, 'the failure surface offers Retry');
		retry.click();
		await until(() => target.textContent?.includes('survival') === true);

		assert.equal(failure(), null, 'a successful retry clears the failure surface');
		assert.match(target.textContent ?? '', /survival/, 'the recovered fleet is rendered');
		assert.equal(calls, 2, 'Retry starts a fresh ListServers request');
	} finally {
		if (instance) unmount(instance);
		console.error = originalConsoleError;
		target.remove();
		serverInventory.reset();
		(rpcClient as unknown as { server: typeof originalServerClient }).server = originalServerClient;
	}
});
