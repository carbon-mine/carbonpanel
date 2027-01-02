// SPDX-License-Identifier: MPL-2.0
// Real-DOM seam for the data table's layout class. The library needs
// `table-fixed` so the longest cell cannot widen the row past its card.
import test from 'node:test';
import assert from 'node:assert/strict';
import '../../../../test/dom-setup.mjs';

const { mount, unmount } = await import('svelte');
const { default: DataTable } = await import('./CarbonDataTable.svelte');

function mountTable(props: Record<string, unknown>) {
	const target = document.createElement('div');
	document.body.appendChild(target);
	const instance = mount(DataTable as never, { target, props });
	return {
		table: target.querySelector('table'),
		unmount() {
			unmount(instance);
			target.remove();
		}
	};
}

test('tableClass lands on the table element, not the surrounding card', () => {
	const ui = mountTable({ title: 'Saved revisions', tableClass: 'table-fixed' });
	try {
		assert.ok(ui.table, 'Expected a rendered table');
		assert.ok(ui.table.classList.contains('table-fixed'));
		assert.equal(ui.table.parentElement?.classList.contains('overflow-x-auto'), true);
	} finally {
		ui.unmount();
	}
});

test('the table keeps a full-width default without a caller class', () => {
	const ui = mountTable({ title: 'Saved revisions' });
	try {
		assert.ok(ui.table?.classList.contains('w-full'));
		assert.equal(ui.table?.classList.contains('table-fixed'), false);
	} finally {
		ui.unmount();
	}
});
