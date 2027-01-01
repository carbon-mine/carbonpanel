// SPDX-License-Identifier: MPL-2.0
// Test-only reactive page URL. SvelteKit's `$app/state` page object is
// reactive; a plain object would hide URL-driven derivations from DOM tests.
// eslint-disable-next-line svelte/prefer-svelte-reactivity -- mirrors SvelteKit's URL-valued page state.
export const pageState = $state({ url: new URL('http://localhost/') });

/** @param {{ href: string }} url */
export function navigate(url) {
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- mirrors SvelteKit navigation.
	pageState.url = new URL(url.href);
}
