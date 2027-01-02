// SPDX-License-Identifier: MPL-2.0
import { describe, expect, test } from 'bun:test';
import { assetCacheKey, homepageAssetURL } from './asset-cache.mjs';

const page =
	'<link rel="stylesheet" href={fragments.assets["./assets/styles.css"]} />' +
	'<script is:inline src={fragments.assets["./assets/script.js"]}></script>';

function keyed(css, script) {
	return {
		styles: homepageAssetURL(page, './assets/styles.css', css),
		script: homepageAssetURL(page, './assets/script.js', script)
	};
}

describe('homepage asset cache keys', () => {
	test('keys are stable and use the pinned ?v=<12 lowercase hex> format', () => {
		const urls = keyed('css', 'js');
		expect(urls).toEqual(keyed('css', 'js'));
		expect(urls.styles).toBe(`./assets/styles.css?v=${assetCacheKey('css')}`);
		expect(urls.script).toBe(`./assets/script.js?v=${assetCacheKey('js')}`);
		for (const url of Object.values(urls)) expect(url).toMatch(/\?v=[0-9a-f]{12}$/);
	});

	test('a CSS-only change alters only the stylesheet key', () => {
		const before = keyed('css', 'js');
		const after = keyed('css changed', 'js');
		expect(after.styles).not.toBe(before.styles);
		expect(after.script).toBe(before.script);
	});

	test('a keyed reference does not excuse manual references for the same asset', () => {
		for (const query of ['?v=20261113f', '?version=2', '?version']) {
			const manual = `<link rel="stylesheet" href="./assets/styles.css${query}" />`;
			for (const source of [page + manual, manual + manual]) {
				expect(() => homepageAssetURL(source, './assets/styles.css', 'css')).toThrow(
					'Expected no manual-version "./assets/styles.css" references'
				);
			}
		}
	});

	test('missing, duplicated and unkeyed references fail closed', () => {
		const unkeyed = '<link rel="stylesheet" href="./assets/styles.css" />';
		for (const source of ['', page + page, unkeyed, page + unkeyed]) {
			expect(() => homepageAssetURL(source, './assets/styles.css', 'css')).toThrow(
				'Expected one {fragments.assets["./assets/styles.css"]} reference'
			);
		}
	});
});
