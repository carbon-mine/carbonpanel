// SPDX-License-Identifier: MPL-2.0
// Real-DOM coverage for the server-detail form clearance contract. The fixed
// Unsaved changes bar reserves its published height in the form scrollport and
// follows focus, so a field that was focused before the bar appeared is lifted
// above it instead of sitting behind it.
import test, { afterEach } from 'node:test';
import assert from 'node:assert/strict';
import '../../../../test/dom-setup.mjs';

const { mount, unmount, createRawSnippet } = await import('svelte');
const { default: ServerTabPanel } = await import('./ServerTabPanel.svelte');

const flush = async (ms = 40) => {
	await new Promise((resolve) => setTimeout(resolve, ms));
};

function mountPanel(reserveFloatingBar: boolean) {
	const target = document.createElement('div');
	document.body.appendChild(target);
	const children = createRawSnippet(() => ({
		render: () =>
			'<div id="scroller" style="overflow-y: auto"><input id="late-field" /><button id="last-action" type="button">Save</button></div>'
	}));
	const instance = mount(ServerTabPanel as never, {
		target,
		props: {
			title: 'Server Settings',
			mode: 'form',
			reserveFloatingBar,
			children
		}
	});
	return {
		target,
		unmount() {
			unmount(instance);
			target.remove();
		}
	};
}

function mountBar(top: number) {
	const bar = document.createElement('div');
	bar.setAttribute('data-carbon-floating-action-bar', 'true');
	bar.getBoundingClientRect = () =>
		({ top, bottom: top + 80, left: 0, right: 390, width: 390, height: 80 }) as DOMRect;
	document.body.appendChild(bar);
	return bar;
}

function defineBox(
	element: HTMLElement,
	box: { scrollHeight: number; clientHeight: number; bottom: number }
) {
	Object.defineProperty(element, 'scrollHeight', { configurable: true, value: box.scrollHeight });
	Object.defineProperty(element, 'clientHeight', { configurable: true, value: box.clientHeight });
	element.getBoundingClientRect = () =>
		({
			top: box.bottom - 24,
			bottom: box.bottom,
			left: 0,
			right: 390,
			width: 390,
			height: 24
		}) as DOMRect;
}

afterEach(() => {
	document.documentElement.removeAttribute('style');
	document.documentElement.removeAttribute('data-carbon-floating-bar-visible');
	document.querySelectorAll('[data-carbon-floating-action-bar]').forEach((bar) => bar.remove());
});

test('a reserved form body carries the bar clearance spacer and scroll padding', () => {
	const ui = mountPanel(true);
	try {
		const section = ui.target.querySelector('[data-server-tab-panel]');
		assert.equal(section?.getAttribute('data-reserve-floating-bar'), 'true');
		const spacer = ui.target.querySelector('[data-server-tab-bar-clearance]');
		assert.ok(spacer, 'the trailing spacer extends the scroll extent');
		assert.ok(
			spacer?.closest('.server-tab-body--form'),
			'the spacer lives inside the form scrollport, not the page flow'
		);
	} finally {
		ui.unmount();
	}
});

function pxTerms(value: string): number[] {
	return [...value.matchAll(/(-?\d+(?:\.\d+)?)px/g)].map((match) => Number(match[1]));
}

function injectedDeclaration(selectorFragment: string, property: string): string {
	for (const style of Array.from(document.querySelectorAll('style'))) {
		const text = style.textContent ?? '';
		for (const match of text.matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
			if (!match[1].includes(selectorFragment)) continue;
			const declaration = new RegExp(`(?:^|;)\\s*${property}\\s*:\\s*([^;]+)`, 'i').exec(match[2]);
			if (declaration) return declaration[1].trim();
		}
	}
	return '';
}

/** Resolve the two Carbon tokens the mounted component's rule consumes. */
function resolveClearance(declaration: string, barHeight: number): number {
	const resolved = declaration
		.replace(/var\(--carbon-floating-bar-clearance,\s*0px\)/g, `${barHeight}px`)
		.replace(/var\(--carbon-space-4\)/g, '12px'); // app.css: 0.75rem at a 16px root
	const terms = pxTerms(resolved);
	assert.ok(terms.length > 0, `expected px terms in "${declaration}"`);
	return terms.reduce((sum, term) => sum + term, 0);
}

test('the reserved scrollport keeps the last form control above the bar hit area', async () => {
	// Narrow server view (390x844) where the bar publishes its measured 140px
	// footprint from the bottom of the viewport, so it owns y=704..844.
	const viewportHeight = 844;
	const barHeight = 140;
	const bar = mountBar(viewportHeight - barHeight);
	const root = document.documentElement;
	root.style.setProperty('--carbon-floating-bar-clearance', `${barHeight}px`);

	const ui = mountPanel(true);
	try {
		await flush();
		const body = ui.target.querySelector<HTMLElement>('.server-tab-body--form');
		const spacer = ui.target.querySelector<HTMLElement>('[data-server-tab-bar-clearance]');
		const lastControl = ui.target.querySelector<HTMLElement>('#last-action');
		assert.ok(body);
		assert.ok(spacer);
		assert.ok(lastControl);
		defineBox(body, {
			scrollHeight: 1600,
			clientHeight: viewportHeight,
			bottom: viewportHeight
		});

		// The spacer is the last thing in the scrollport, after every control,
		// so the reserved extent is what scrolls into view at the end.
		assert.ok(
			lastControl.compareDocumentPosition(spacer) & Node.DOCUMENT_POSITION_FOLLOWING,
			'the clearance spacer trails the last interactive control'
		);

		// The rule the mounted panel injects is the one that sizes the spacer.
		const spacerRule = injectedDeclaration('.server-tab-bar-clearance', 'block-size');
		assert.ok(spacerRule, 'the mounted panel injects a spacer block-size rule');
		assert.match(
			spacerRule,
			/var\(--carbon-floating-bar-clearance,\s*0px\)/,
			'the spacer reserves the bar token the component publishes'
		);
		const reserved = resolveClearance(spacerRule, barHeight);
		assert.equal(reserved, barHeight + 12, 'the spacer reserves the bar plus one Carbon step');

		// Keyboard-driven scrollIntoView uses the same reservation on the body.
		const bodyRule = injectedDeclaration('.server-tab-body--form', 'scroll-padding-bottom');
		assert.match(
			bodyRule,
			/var\(--carbon-floating-bar-clearance,\s*0px\)/,
			'the reserved form body pads with the published token'
		);
		assert.equal(
			resolveClearance(bodyRule, barHeight),
			reserved,
			'the scrollport padding matches the trailing spacer'
		);

		// Scrolled to its end, the spacer is all that separates the last
		// control from the bottom of the scrollport, so the control's bottom
		// lands `reserved` px above the viewport bottom — above the bar top.
		const lastControlBottom = viewportHeight - reserved;
		assert.ok(
			lastControlBottom <= bar.getBoundingClientRect().top,
			`last control bottom ${lastControlBottom} must clear the bar top ${bar.getBoundingClientRect().top}`
		);
	} finally {
		ui.unmount();
	}
});

test('focus in a reserved form lifts the field above a mounted bar', async () => {
	const bar = mountBar(600);
	const ui = mountPanel(true);
	try {
		const scroller = ui.target.querySelector<HTMLElement>('#scroller');
		const input = ui.target.querySelector<HTMLInputElement>('#late-field');
		assert.ok(scroller);
		assert.ok(input);
		defineBox(scroller, { scrollHeight: 1200, clientHeight: 400, bottom: 900 });
		defineBox(input, { scrollHeight: 0, clientHeight: 24, bottom: 640 });
		bar.getBoundingClientRect = () =>
			({ top: 600, bottom: 680, left: 0, right: 390, width: 390, height: 80 }) as DOMRect;

		input.focus();
		await flush();

		assert.equal(
			scroller.scrollTop,
			48,
			'40px covered plus the 8px gap is scrolled out of the form scrollport'
		);
	} finally {
		ui.unmount();
	}
});

test('a bar that mounts after focus still brings the focused field clear', async () => {
	const ui = mountPanel(true);
	try {
		const scroller = ui.target.querySelector<HTMLElement>('#scroller');
		const input = ui.target.querySelector<HTMLInputElement>('#late-field');
		assert.ok(scroller);
		assert.ok(input);
		defineBox(scroller, { scrollHeight: 1200, clientHeight: 400, bottom: 900 });
		defineBox(input, { scrollHeight: 0, clientHeight: 24, bottom: 640 });

		input.focus();
		await flush();
		assert.equal(scroller.scrollTop, 0, 'no bar means no clearance scroll');

		mountBar(600);
		document.documentElement.setAttribute('data-carbon-floating-bar-visible', 'true');
		document.documentElement.style.setProperty('--carbon-floating-bar-clearance', '380px');
		await flush();

		assert.equal(scroller.scrollTop, 48, 'the bar mount re-reveals the focused field');
	} finally {
		ui.unmount();
	}
});

test('a panel without the reserve contract keeps its old scroll behavior', async () => {
	mountBar(600);
	const ui = mountPanel(false);
	try {
		const scroller = ui.target.querySelector<HTMLElement>('#scroller');
		const input = ui.target.querySelector<HTMLInputElement>('#late-field');
		assert.ok(scroller);
		assert.ok(input);
		defineBox(scroller, { scrollHeight: 1200, clientHeight: 400, bottom: 900 });
		defineBox(input, { scrollHeight: 0, clientHeight: 24, bottom: 640 });

		assert.equal(ui.target.querySelector('[data-server-tab-bar-clearance]'), null);

		input.focus();
		await flush(80);
		assert.equal(scroller.scrollTop, 0, 'only opted-in server-detail forms move');
	} finally {
		ui.unmount();
	}
});
