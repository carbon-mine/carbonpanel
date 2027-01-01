// SPDX-License-Identifier: MPL-2.0
// Real-DOM coverage for the shared provenance presentation: the facts stay
// individually labelled, the conflict explanation stays outside the fact grid,
// and routine uncertainty does not acquire alarm styling.

import test from 'node:test';
import assert from 'node:assert/strict';
import { create } from '@bufbuild/protobuf';
import { timestampFromDate } from '@bufbuild/protobuf/wkt';
// @ts-expect-error -- Bun supplies this test-only module; the app tsconfig omits Bun types.
import { mock } from 'bun:test';
import '../../../../test/dom-setup.mjs';

// The component imports the shared Carbon barrel, which reaches the shell.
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
import {
	PlayerConfidence,
	PlayerDataSource,
	PlayerObservationSchema,
	type PlayerObservation
} from '$lib/proto/carbonpanel/v1/player_pb';

const { mount, unmount } = await import('svelte');
const { default: PlayerProvenance } = await import('./PlayerProvenance.svelte');

function mountProvenance(observation: PlayerObservation | undefined, compact = false) {
	const target = document.createElement('div');
	document.body.appendChild(target);
	const instance = mount(PlayerProvenance as never, {
		target,
		props: { observation, compact }
	});
	return {
		target,
		unmount() {
			unmount(instance);
			target.remove();
		}
	};
}

test('non-compact provenance separates labelled facts from the conflict explanation', () => {
	const ui = mountProvenance(
		create(PlayerObservationSchema, {
			source: PlayerDataSource.ON_DISK_NBT,
			observedAt: timestampFromDate(new Date('2024-06-01T12:00:00Z')),
			confidence: PlayerConfidence.CONFLICT,
			applicability: 'Java edition only',
			conflictNote: 'Two NBT files disagreed'
		})
	);
	try {
		const facts = ui.target.querySelector('dl');
		assert.ok(facts, 'source, confidence, observation and applicability use a fact grid');
		const labels = Array.from(facts.querySelectorAll('dt')).map((node) => node.textContent?.trim());
		assert.deepEqual(labels, ['Source', 'Confidence', 'Observed', 'Applies to']);
		assert.match(facts.textContent ?? '', /On-disk NBT/);
		assert.match(facts.textContent ?? '', /Conflict/);
		assert.match(facts.textContent ?? '', /Java edition only/);
		assert.match(facts.textContent ?? '', /Non-authoritative/);

		const conflict = Array.from(ui.target.querySelectorAll('p')).find((node) =>
			node.textContent?.includes('Conflict note:')
		);
		assert.ok(conflict, 'the conflict explanation is its own paragraph');
		assert.equal(conflict.closest('dl'), null, 'the explanation is not one of the fact values');
		assert.match(conflict.textContent ?? '', /Two NBT files disagreed/);
	} finally {
		ui.unmount();
	}
});

test('stale provenance stays neutral instead of using the warning palette', () => {
	const ui = mountProvenance(
		create(PlayerObservationSchema, {
			source: PlayerDataSource.PRESENCE,
			observedAt: timestampFromDate(new Date('2024-06-01T12:00:00Z')),
			confidence: PlayerConfidence.STALE
		}),
		true
	);
	try {
		assert.match(ui.target.textContent ?? '', /Stale/);
		assert.match(ui.target.textContent ?? '', /Non-authoritative/);
		assert.match(ui.target.textContent ?? '', /Observed/);
		assert.doesNotMatch(
			ui.target.innerHTML,
			/--tag-yellow|text-warning/,
			'stale is routine uncertainty, not an alarm'
		);
	} finally {
		ui.unmount();
	}
});

test('a missing observation is described honestly instead of inventing facts', () => {
	const ui = mountProvenance(undefined);
	try {
		assert.match(ui.target.textContent ?? '', /No provenance reported/);
		assert.match(ui.target.textContent ?? '', /non-authoritative/);
		assert.equal(ui.target.querySelector('dl'), null, 'no fact grid is invented');
	} finally {
		ui.unmount();
	}
});
