// SPDX-License-Identifier: MPL-2.0
import { defineRouteMiddleware } from '@astrojs/starlight/route-data';

export const onRequest = defineRouteMiddleware(({ locals }) => {
	const page = locals.starlightRoute;
	const path = `/${page.id}/`;
	// The stable prefix also contains Nightly, candidates and immutable versions.
	const group = page.sidebar
		.filter((entry) => entry.type === 'group' && path.startsWith(entry.label))
		.sort((a, b) => b.label.length - a.label.length)[0];
	if (group?.type !== 'group') throw new Error(`No documentation route for ${path}`);

	page.sidebar = group.entries;
	page.siteTitleHref = import.meta.env.BASE_URL + group.label.slice(1);
	// Starlight computed pagination over all groups. Each group starts with
	// its home and ends with the design system, which has no Starlight page.
	if (path === group.label) page.pagination.prev = undefined;
	for (const entry of page.head) {
		if (entry.tag === 'link' && entry.attrs?.rel === 'sitemap') {
			entry.attrs.href = page.siteTitleHref + 'sitemap-index.xml';
		}
		if (entry.tag === 'link' && entry.attrs?.rel === 'shortcut icon') {
			entry.attrs.href = page.siteTitleHref + 'favicon.png';
		}
	}
});
