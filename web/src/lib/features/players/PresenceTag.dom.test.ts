// SPDX-License-Identifier: MPL-2.0
// Real-DOM coverage for the presence tag: the rendered label and tone must
// match the observation the adjacent prose describes.

import test from 'node:test';
import assert from 'node:assert/strict';
import { timestampFromDate } from '@bufbuild/protobuf/wkt';
// @ts-expect-error -- Bun supplies this test-only module; the app tsconfig omits Bun types.
import { mock } from 'bun:test';
import '../../../../test/dom-setup.mjs';

// Stub only SvelteKit's virtual app modules so the real CarbonTag renders.
mock.module('$app/state', () => ({
	page: { url: new URL('http://localhost/'), params: {}, data: {} }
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
import { PlayerPresence } from '$lib/proto/carbonpanel/v1/player_pb';
import type { Timestamp } from '@bufbuild/protobuf/wkt';

const { mount, unmount } = await import('svelte');
const { default: PresenceTag } = await import('./PresenceTag.svelte');

function mountTag(presence: PlayerPresence, lastSeen: Timestamp | null = null) {
	const target = document.createElement('div');
	document.body.appendChild(target);
	const instance = mount(PresenceTag as never, {
		target,
		props: { presence, lastSeen }
	});
	return {
		target,
		unmount() {
			unmount(instance);
			target.remove();
		}
	};
}

test('an unobserved OFFLINE identity renders Never observed with a cool-gray tag', () => {
	const ui = mountTag(PlayerPresence.OFFLINE);
	try {
		assert.match(ui.target.textContent ?? '', /Never observed/);
		assert.doesNotMatch(ui.target.textContent ?? '', /Offline/);
		assert.match(ui.target.innerHTML, /--tag-cool-gray/);
		assert.doesNotMatch(ui.target.innerHTML, /--tag-gray/);
	} finally {
		ui.unmount();
	}
});

test('an observed OFFLINE identity still renders Offline with the neutral tag', () => {
	const ui = mountTag(PlayerPresence.OFFLINE, timestampFromDate(new Date('2024-06-01T12:00:00Z')));
	try {
		assert.match(ui.target.textContent ?? '', /Offline/);
		assert.doesNotMatch(ui.target.textContent ?? '', /Never observed/);
		assert.match(ui.target.innerHTML, /--tag-gray/);
		assert.doesNotMatch(ui.target.innerHTML, /--tag-cool-gray/);
	} finally {
		ui.unmount();
	}
});

test('an online identity keeps the green protocol label', () => {
	const ui = mountTag(PlayerPresence.ONLINE);
	try {
		assert.match(ui.target.textContent ?? '', /Online/);
		assert.match(ui.target.innerHTML, /--tag-green/);
	} finally {
		ui.unmount();
	}
});
