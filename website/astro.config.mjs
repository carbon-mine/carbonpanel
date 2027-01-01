// SPDX-License-Identifier: MIT AND MPL-2.0
// This file includes DiscoPanel material under the MIT License,
// Copyright (c) 2025 Nicholas W. Heyer. The MIT license text is in LICENSE
// and still applies to that inherited material.
// Maintainer changes are licensed under the Mozilla Public License, v. 2.0.
// If a copy of the MPL was not distributed with this file, You can obtain
// one at https://mozilla.org/MPL/2.0/.


// @ts-check
import { existsSync, readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';

const websiteOrigin = process.env.WEBSITE_ORIGIN || 'https://carbonpanel.dev';

const manifest = new URL('./src/generated/routes.json', import.meta.url);
/** @typedef {NonNullable<import('@astrojs/starlight/types').StarlightUserConfig['sidebar']>} Sidebar */
/** @type {{route: string, channel: 'stable' | 'nightly', sidebar: Sidebar}[] | undefined} */
const routes = existsSync(manifest) ? JSON.parse(readFileSync(manifest, 'utf8')) : [];
if (!Array.isArray(routes) || !routes.length) {
	throw new Error('Missing staged documentation routes. Run npm run build from website/.');
}

// Starlight's search dialog passes the site base to Pagefind. Keep the dialog,
// but point its UI at the current edition's separately generated search index.
const pagefindUI = fileURLToPath(new URL('./src/components/PagefindUI.mjs', import.meta.url));
export default defineConfig({
	site: websiteOrigin,
	base: process.env.WEBSITE_BASE_PATH || '/',
	build: { assets: process.env.WEBSITE_ASSETS_DIR || '_astro' },
	vite: {
		plugins: [{
			name: 'docs-pagefind-ui',
			enforce: 'pre',
			resolveId(source, importer) {
				if (source === '@pagefind/default-ui' && importer?.includes('/@astrojs/starlight/')) {
					return pagefindUI;
				}
			},
		}],
	},
	trailingSlash: 'always',
	integrations: [
		starlight({
			title: 'Carbon Panel',
			description: 'Set up Carbon Panel, configure your installation, and find help.',
			disable404Route: true,
			pagefind: false,
			routeMiddleware: './src/routeMiddleware.ts',
			components: {
				Head: './src/components/SocialHead.astro',
				SiteTitle: './src/components/SiteTitle.astro',
				Banner: './src/components/VersionBanner.astro',
				Search: './src/components/Search.astro',
			},
			customCss: ['./src/styles/custom.css'],
			favicon: '/favicon.png',
			social: [
				{ icon: 'github', label: 'GitHub', href: 'https://github.com/carbon-mine/carbonpanel' },
			],
			sidebar: routes.map(({ route, sidebar }) => ({ label: route, items: sidebar })),
		}),
	],
});
