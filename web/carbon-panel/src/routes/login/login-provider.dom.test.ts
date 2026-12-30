// SPDX-License-Identifier: MPL-2.0
// The sign-in page labels its OIDC action with a recognised provider name and
// keeps the generic SSO label when the backend does not report one.

import test, { after, beforeEach } from 'node:test';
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
	page: { url: new URL('http://localhost/login'), params: {}, data: {}, state: {} }
}));
mock.module('svelte-sonner', () => ({
	toast: { error: () => {}, success: () => {}, info: () => {} }
}));

const { rpcClient } = await import('$lib/api/rpc-client');
const { authStore } = await import('$lib/stores/auth');
const { mount, unmount } = await import('svelte');
const { default: LoginPage } = await import('./+page.svelte');

const authClient = rpcClient.auth as unknown as Record<string, unknown>;
const realAuthMethods = Object.fromEntries(
	['getAuthStatus', 'logout', 'getCurrentUser'].map((name) => [
		name,
		(authClient[name] as (...args: unknown[]) => unknown).bind(authClient)
	])
);

let providerName = 'Discord';
Object.assign(authClient, {
	getAuthStatus: async () => ({
		localAuthEnabled: true,
		oidcEnabled: true,
		oidcProviderName: providerName,
		firstUserSetup: false,
		allowRegistration: false,
		anonymousAccessEnabled: false
	}),
	logout: async () => ({}),
	getCurrentUser: async () => ({ user: null, permissions: [], canLinkOidc: false })
});

after(() => {
	Object.assign(authClient, realAuthMethods);
});

beforeEach(async () => {
	await authStore.logout();
});

const flush = async (ms = 60) => {
	await new Promise((resolve) => setTimeout(resolve, ms));
};

async function renderLogin() {
	const target = document.createElement('div');
	document.body.appendChild(target);
	const instance = mount(LoginPage as never, { target });
	await flush();
	return {
		target,
		unmount() {
			unmount(instance);
			target.remove();
		}
	};
}

test('Discord OIDC shows a Discord sign-in button', async () => {
	providerName = 'Discord';
	const ui = await renderLogin();
	try {
		const button = ui.target.querySelector<HTMLButtonElement>('[data-testid="auth-oidc-login"]');
		assert.ok(button, 'the OIDC sign-in button is shown');
		assert.equal(button.textContent?.trim(), 'Sign in with Discord');
		assert.equal(
			ui.target.textContent?.includes('Sign in with SSO'),
			false,
			'the generic label is replaced'
		);
	} finally {
		ui.unmount();
	}
});

test('OIDC without a recognised provider keeps the generic SSO label', async () => {
	providerName = '';
	const ui = await renderLogin();
	try {
		const button = ui.target.querySelector<HTMLButtonElement>('[data-testid="auth-oidc-login"]');
		assert.ok(button, 'the OIDC sign-in button is shown');
		assert.equal(button.textContent?.trim(), 'Sign in with SSO');
	} finally {
		ui.unmount();
	}
});
