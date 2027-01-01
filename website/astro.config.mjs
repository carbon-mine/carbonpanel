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
const routes = existsSync(manifest) ? JSON.parse(readFileSync(manifest, 'utf8')) : undefined;
if (routes !== undefined && (!Array.isArray(routes) || !routes.length)) {
	throw new Error('Expected at least one generated documentation route.');
}

// Starlight's search dialog passes the site base to Pagefind. Keep the dialog,
// but point its UI at the current edition's separately generated search index.
const pagefindUI = fileURLToPath(new URL('./src/components/PagefindUI.mjs', import.meta.url));
export default defineConfig({
	site: websiteOrigin,
	base: process.env.WEBSITE_BASE_PATH || '/',
	build: { assets: process.env.WEBSITE_ASSETS_DIR || '_astro' },
	vite: {
		plugins: routes ? [{
			name: 'docs-pagefind-ui',
			enforce: 'pre',
			resolveId(source, importer) {
				if (source === '@pagefind/default-ui' && importer?.includes('/@astrojs/starlight/')) {
					return pagefindUI;
				}
			},
		}] : [],
	},
	trailingSlash: 'always',
	integrations: [
		starlight({
			title: 'Carbon Panel',
			description: 'Set up Carbon Panel, configure your installation, and find help.',
			disable404Route: Boolean(routes),
			pagefind: !routes,
			routeMiddleware: routes ? './src/routeMiddleware.ts' : undefined,
			components: {
				Head: './src/components/SocialHead.astro',
				SiteTitle: './src/components/SiteTitle.astro',
				Banner: routes ? './src/components/VersionBanner.astro' : './src/components/DevelopmentBanner.astro',
				Search: './src/components/Search.astro',
			},
			logo: {
				dark: './public/brand-mark-light.svg',
				light: './public/brand-mark-dark.svg',
				alt: '',
			},
			customCss: ['./src/styles/custom.css'],
			favicon: '/favicon.png',
			social: [
				{ icon: 'github', label: 'GitHub', href: 'https://github.com/carbon-mine/carbonpanel' },
			],
			// A local preview has unversioned content and no generated route manifest.
			sidebar: routes ? routes.map(({ route, sidebar }) => ({ label: route, items: sidebar })) : [
				{ label: 'Documentation home', slug: 'docs' },
				{ label: 'Introduction', slug: 'docs/introduction' },
				{
					label: 'Getting Started',
					items: [
						{ label: 'Docker Compose', slug: 'docs/getting-started/docker-compose' },
						{ label: 'Proxmox (existing guest)', slug: 'docs/getting-started/proxmox' },
						{ label: 'Prebuilt Binaries', slug: 'docs/getting-started/prebuilt-binaries' },
						{ label: 'Building from Source', slug: 'docs/getting-started/build-from-source' },
					],
				},
				{ label: 'Configuration', slug: 'docs/configuration' },
				{
					label: 'Guides',
					items: [
						{
							label: 'Modpacks and content',
							items: [
								{ label: 'Modpack Studio', slug: 'docs/guides/modpack-studio' },
								{ label: 'Configure a new server', slug: 'docs/guides/server-setup' },
								{ label: 'Server datapacks', slug: 'docs/guides/server-datapacks' },
							],
						},
						{
							label: 'Server operations',
							items: [
								{ label: 'Staged updates', slug: 'docs/guides/staged-updates' },
								{ label: 'Sleep and wake', slug: 'docs/guides/sleep-and-wake' },
								{ label: 'Proxy routing', slug: 'docs/guides/proxy-routing' },
								{ label: 'Server Backups', slug: 'docs/guides/backups' },
							],
						},
						{
							label: 'Accounts and sign-in',
							items: [
								{ label: 'Two-factor authentication', slug: 'docs/guides/two-factor-authentication' },
							],
						},
						{
							label: 'OIDC',
							items: [
								{ label: 'Link a local admin', slug: 'docs/guides/oidc/admin-linking' },
								{ label: 'Keycloak', slug: 'docs/guides/oidc/keycloak' },
								{ label: 'Authelia', slug: 'docs/guides/oidc/authelia' },
								{ label: 'Okta', slug: 'docs/guides/oidc/okta' },
								{ label: 'authentik', slug: 'docs/guides/oidc/authentik' },
								{ label: 'Google', slug: 'docs/guides/oidc/google' },
								{ label: 'Discord', slug: 'docs/guides/oidc/discord' },
							],
						},
					],
				},
				{ label: 'FAQ', slug: 'docs/faq' },
				{ label: 'Troubleshooting', slug: 'docs/troubleshooting' },
				{ label: 'API Reference', slug: 'docs/api' },
				{ label: 'Changelog', slug: 'docs/changelog' },
				{ label: 'Documentation version', slug: 'docs/versions' },
				{ label: 'Contributing', slug: 'docs/contributing' },
				{ label: 'Design system', link: 'design-system/' },
			],
		}),
	],
});
