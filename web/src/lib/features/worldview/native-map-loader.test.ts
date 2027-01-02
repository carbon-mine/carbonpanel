// SPDX-License-Identifier: MPL-2.0
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { setImmediate } from 'node:timers/promises';
import { CHUNKS_PER_TILE, tileKey, type TileResult } from './native-map';
import { createNativeTileLoader } from './native-map-loader';

const session = '/api/v1/worldview/map/session_01-abc/';

const flush = () => new Promise((resolve) => setTimeout(resolve, 20));

function withNow<T>(now: number, fn: () => Promise<T>): Promise<T> {
	const original = Date.now;
	Date.now = () => now;
	return fn().finally(() => {
		Date.now = original;
	});
}

test('a saved incomplete tile with live:false gets a finite recheck deadline near RECHECK_DELAY_MS and can be refetched', async () => {
	const t0 = 1_700_000_000_000;
	const incomplete: TileResult = {
		status: 'saved',
		src: 'data:image/png;base64,inc',
		chunks: 10,
		provisionalChunks: 0,
		savedAt: null,
		regionModified: '"r-1"'
	};
	const complete: TileResult = {
		status: 'saved',
		src: 'data:image/png;base64,full',
		chunks: CHUNKS_PER_TILE,
		provisionalChunks: 0,
		savedAt: null,
		regionModified: '"r-2"'
	};
	const requests: { finish: (result: TileResult) => void }[] = [];
	let result: TileResult | undefined;
	const loader = createNativeTileLoader(
		session,
		'overworld',
		(next) => (result = next.get('0:0')),
		() => new Promise((finish) => requests.push({ finish })),
		{ live: false }
	);
	try {
		await withNow(t0, async () => {
			loader.setVisible([{ x: 0, z: 0 }]);
			await setImmediate();
			assert.equal(requests.length, 1);
			requests[0].finish(incomplete);
			await setImmediate();
		});
		assert.equal(result, incomplete);

		// Not due just before the recheck deadline.
		await withNow(t0 + 30_000 - 1, async () => {
			loader.setVisible([{ x: 0, z: 0 }]);
			await setImmediate();
		});
		assert.equal(requests.length, 1, 'incomplete saved tile should not recheck before deadline');

		// Due at/after the recheck deadline - proves finite and near RECHECK_DELAY_MS.
		await withNow(t0 + 30_000 + 1, async () => {
			loader.setVisible([{ x: 0, z: 0 }]);
			await setImmediate();
		});
		assert.equal(requests.length, 2, 'incomplete saved tile should recheck after finite deadline');
		requests[1].finish(complete);
		await setImmediate();
		assert.equal(result, complete);
	} finally {
		loader.dispose();
	}
});

test('a complete saved tile with live:false keeps an Infinity recheck deadline', async () => {
	const t0 = 1_700_000_000_000;
	const complete: TileResult = {
		status: 'saved',
		src: 'data:image/png;base64,full',
		chunks: CHUNKS_PER_TILE,
		provisionalChunks: 0,
		savedAt: null,
		regionModified: '"r-1"'
	};
	const requests: { finish: (result: TileResult) => void }[] = [];
	const loader = createNativeTileLoader(
		session,
		'overworld',
		() => undefined,
		() => new Promise((finish) => requests.push({ finish })),
		{ live: false }
	);
	try {
		await withNow(t0, async () => {
			loader.setVisible([{ x: 0, z: 0 }]);
			await setImmediate();
			requests[0].finish(complete);
			await setImmediate();
		});

		// Far in the future: a complete tile should never be rechecked while live is off.
		await withNow(t0 + 365 * 24 * 60 * 60 * 1000, async () => {
			loader.setVisible([{ x: 0, z: 0 }]);
			await flush();
		});
		assert.equal(requests.length, 1, 'complete saved tile should not recheck when live is off');
	} finally {
		loader.dispose();
	}
});

test('setLive(false) retimes an offscreen cached tile so it does not revalidate when panned back', async () => {
	const t0 = 1_700_000_000_000;
	const saved: TileResult = {
		status: 'saved',
		src: 'data:image/png;base64,',
		chunks: CHUNKS_PER_TILE,
		provisionalChunks: 0,
		savedAt: null,
		regionModified: '"r-1"'
	};
	const requests: { key: string; finish: (result: TileResult) => void }[] = [];
	const loader = createNativeTileLoader(
		session,
		'overworld',
		() => undefined,
		(_root, tile) => new Promise((finish) => requests.push({ key: tileKey(tile), finish })),
		{ live: true, liveRecheckDelayMs: 60_000 }
	);
	try {
		// Load tile while visible and live.
		await withNow(t0, async () => {
			loader.setVisible([{ x: 0, z: 0 }]);
			await setImmediate();
			assert.equal(requests.length, 1);
			requests[0].finish(saved);
			await setImmediate();
		});

		// Pan away so the tile is offscreen but retained in cache.
		await withNow(t0 + 1_000, async () => {
			loader.setVisible([{ x: 10, z: 10 }]);
			await setImmediate();
			for (const req of requests.slice(1)) req.finish({ status: 'empty' });
			await setImmediate();
		});
		const countAfterPan = requests.length;

		// Turn live off while the original tile is offscreen.
		await withNow(t0 + 2_000, async () => {
			loader.setLive(false);
			await flush();
		});
		const countAfterLiveOff = requests.length;

		// Pan back well after the old live deadline; it must not revalidate.
		await withNow(t0 + 120_000, async () => {
			loader.setVisible([{ x: 0, z: 0 }]);
			await flush();
		});
		const requestsForOrigin = requests.filter((r) => r.key === '0:0');
		assert.equal(
			requestsForOrigin.length,
			1,
			'offscreen tile retimed by setLive(false) should not revalidate when panned back'
		);
		assert.equal(
			countAfterLiveOff,
			countAfterPan,
			'setLive(false) should not fetch offscreen tiles'
		);
	} finally {
		loader.dispose();
	}
});
