// SPDX-License-Identifier: MPL-2.0
import { createHash } from 'node:crypto';

/** A short, deterministic cache key derived from an asset's built bytes. */
export function assetCacheKey(bytes) {
	return createHash('sha256').update(bytes).digest('hex').slice(0, 12);
}

/** Require one keyed Astro binding, with no duplicate or hand-versioned URL. */
export function homepageAssetURL(page, assetPath, bytes) {
	const binding = `{fragments.assets["${assetPath}"]}`;
	if (page.includes(`${assetPath}?`)) {
		throw new Error(`Expected no manual-version "${assetPath}" references`);
	}
	if (!page.includes(binding) || page.split(assetPath).length !== 2) {
		throw new Error(`Expected one ${binding} reference`);
	}
	return `${assetPath}?v=${assetCacheKey(bytes)}`;
}
