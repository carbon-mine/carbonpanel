// SPDX-License-Identifier: MPL-2.0
// Regression coverage for the OSS-185 duplicate-toast repair. The interceptor
// already toasts and tags transport failures, so the server action handlers must
// not add a second toast for those; ordinary errors must still be reported once.
//
// Limit: this drives the shared handler seam (interceptor -> report helper)
// rather than mounting the servers route components. Mounting the detail route
// would pull in its full child-component graph, so the two page wirings are
// asserted from source below.
import test, { afterEach } from 'node:test';
import assert from 'node:assert/strict';
// @ts-expect-error -- Bun supplies this test-only module; the app tsconfig omits Bun types.
import { mock } from 'bun:test';
import fs from 'node:fs';
import path from 'node:path';
// Load the same Headers implementation the DOM tests use before the RPC module
// creates `silentCallOptions`; mixing Bun and Happy DOM Headers would drop the
// silent header.
import '../../../../test/dom-setup.mjs';

const errorToasts: string[] = [];
mock.module('svelte-sonner', () => ({
	toast: {
		error: (message: unknown) => errorToasts.push(String(message)),
		success: () => {}
	}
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
	page: { url: new URL('http://localhost/servers/test'), params: { id: 'test' }, data: {} }
}));

const { Code, ConnectError } = await import('@connectrpc/connect');
const { authInterceptor, wasRpcErrorToasted } = await import('$lib/api/rpc-client');
const { reportServerActionFailure } = await import('./action-failure');

afterEach(() => {
	errorToasts.length = 0;
});

type FakeRequest = {
	header: Headers;
	service: { typeName: string };
	method: { name: string };
};

function fakeRequest(): FakeRequest {
	return {
		header: new Headers(),
		service: { typeName: 'carbonpanel.v1.ServerService' },
		method: { name: 'StartServer' }
	};
}

async function toastedFailure(message: string): Promise<unknown> {
	const next = async (): Promise<never> => {
		throw new ConnectError(message, Code.FailedPrecondition);
	};
	const invokeInterceptor = authInterceptor(next as never) as (
		request: FakeRequest
	) => Promise<unknown>;
	try {
		await invokeInterceptor(fakeRequest());
	} catch (error) {
		return error;
	}
	assert.fail('the interceptor must reject a failed call');
}

test('a toasted RPC failure produces exactly one error toast across interceptor and handler', async () => {
	const error = await toastedFailure('Node is not running');
	assert.equal(wasRpcErrorToasted(error), true);
	assert.deepEqual(errorToasts, ['Node is not running'], 'the interceptor reports the failure');

	reportServerActionFailure('start', error);

	assert.equal(errorToasts.length, 1, 'the handler must not repeat an interceptor toast');
});

test('an ordinary error still produces exactly one error toast with its message', () => {
	reportServerActionFailure('delete', new Error('disk full'));

	assert.deepEqual(errorToasts, ['Failed to delete server: disk full']);
});

test('an untagged failure without a message keeps the generic fallback once', () => {
	reportServerActionFailure('export', 'not an Error');

	assert.deepEqual(errorToasts, ['Failed to export server: Unknown error']);
});

test('both server routes report action failures through the guarded helper', () => {
	const detail = fs.readFileSync(
		path.resolve(import.meta.dirname, '../../../routes/servers/[id]/+page.svelte'),
		'utf-8'
	);
	const list = fs.readFileSync(
		path.resolve(import.meta.dirname, '../../../routes/servers/+page.svelte'),
		'utf-8'
	);

	for (const [name, source] of [
		['detail', detail],
		['list', list]
	] as const) {
		assert.match(
			source,
			/import \{ reportServerActionFailure \} from '\$lib\/features\/servers\/action-failure'/,
			`${name} must use the shared failure reporter`
		);
		assert.doesNotMatch(
			source,
			/toast\.error\(\s*`Failed to \$\{/,
			`${name} must not keep an unguarded action-failure toast`
		);
	}
});
