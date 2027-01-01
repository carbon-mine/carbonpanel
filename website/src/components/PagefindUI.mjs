// SPDX-License-Identifier: MPL-2.0
import { PagefindUI as DefaultUI } from '@pagefind/default-ui';

export class PagefindUI extends DefaultUI {
	constructor(options) {
		const baseUrl = document.querySelector('[data-docs-search]').dataset.docsSearch;
		super({ ...options, baseUrl, bundlePath: baseUrl + 'pagefind/' });
	}
}
