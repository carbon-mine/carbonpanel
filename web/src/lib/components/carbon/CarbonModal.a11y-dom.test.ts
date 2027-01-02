// SPDX-License-Identifier: MPL-2.0
// Real-DOM regressions for the CarbonModal keyboard boundary and close target.
// A renderer iframe must not be a tab stop, a collapsed accordion must not
// extend the boundary, and a native <summary> disclosure must keep the normal
// Tab order through the footer. The close control keeps its 32px target when
// the narrow-viewport media safety net is in play.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import '../../../../test/dom-setup.mjs';

const { createRawSnippet, mount, unmount } = await import('svelte');
const { default: CarbonModal } = await import('./CarbonModal.svelte');

const flush = async (ms = 80) => {
	await new Promise((resolve) => setTimeout(resolve, ms));
};

const mapContent = createRawSnippet(() => ({
	render: () => `
		<div data-testid="modal-content">
			<button type="button" data-testid="first-control">First</button>
			<iframe data-testid="map-frame" title="World map" tabindex="-1" srcdoc="<p>map</p>"></iframe>
			<button type="button" data-testid="last-control">Last</button>
		</div>
	`
}));

const collapsedAccordionContent = createRawSnippet(() => ({
	render: () => `
		<div data-testid="modal-content">
			<button type="button" data-testid="first-control">First reachable</button>
			<button type="button" data-testid="last-control">Last reachable</button>
			<div inert data-testid="collapsed-accordion-panel">
				<div class="grid grid-rows-[0fr]">
					<div class="overflow-hidden">
						<button type="button" data-testid="collapsed-control">Hidden overlay control</button>
					</div>
				</div>
			</div>
		</div>
	`
}));

const disclosureContent = createRawSnippet(() => ({
	render: () => `
		<div data-testid="modal-content">
			<button type="button" data-testid="first-control">First</button>
			<details data-testid="closed-disclosure">
				<summary data-testid="closed-summary">What happens when this runs?</summary>
				<p>Closed detail text.</p>
			</details>
			<details open data-testid="open-disclosure">
				<summary data-testid="open-summary">More details</summary>
				<button type="button" data-testid="details-control">Details action</button>
			</details>
		</div>
	`
}));

function press(key: string, shiftKey = false) {
	const event = new KeyboardEvent('keydown', {
		key,
		shiftKey,
		bubbles: true,
		cancelable: true
	});
	window.dispatchEvent(event);
	return event.defaultPrevented;
}

// Model the browser's native sequential order for the synthetic controls, so a
// Tab the trap leaves alone can be followed without a real layout engine. The
// component under test still decides when to intercept and where to wrap.
function tabStops(container: HTMLElement): HTMLElement[] {
	return Array.from(
		container.querySelectorAll<HTMLElement>(
			'a[href], button, input, select, textarea, summary, [tabindex]'
		)
	).filter((el) => {
		const explicitTabIndex = el.getAttribute('tabindex');
		if (explicitTabIndex !== null && Number(explicitTabIndex) < 0) return false;
		if (el.tagName !== 'SUMMARY' && el.tabIndex < 0) return false;
		if (el instanceof HTMLInputElement && el.type === 'hidden') return false;
		if ((el as HTMLButtonElement).disabled) return false;
		const closedDisclosure = el.closest('details:not([open])');
		if (closedDisclosure && !el.closest('summary')) return false;
		return true;
	});
}

function pressTab(dialog: HTMLElement, shiftKey = false) {
	const active = document.activeElement as HTMLElement | null;
	const prevented = press('Tab', shiftKey);
	if (prevented) return true;

	const stops = tabStops(dialog);
	const index = active ? stops.indexOf(active) : -1;
	if (index !== -1) {
		const next = stops[(index + (shiftKey ? -1 : 1) + stops.length) % stops.length];
		next.focus();
	}
	return false;
}

test('a non-tabbable map iframe cannot escape the modal Tab trap or Escape close', async () => {
	const host = document.createElement('div');
	document.body.appendChild(host);
	const instance = mount(CarbonModal as never, {
		target: host,
		props: {
			open: true,
			title: 'World View',
			description: 'Running world map',
			hasFooter: false,
			children: mapContent
		}
	});

	try {
		await flush(100);
		const dialog = document.querySelector<HTMLElement>('[role="dialog"]');
		assert.ok(dialog, 'the modal rendered');

		const iframe = dialog.querySelector<HTMLIFrameElement>('[data-testid="map-frame"]');
		assert.ok(iframe, 'the map iframe rendered inside the dialog');
		assert.equal(iframe.tabIndex, -1, 'the iframe is not a keyboard tab stop');
		assert.equal(
			iframe.matches('[tabindex]:not([tabindex="-1"])'),
			false,
			'the modal focusable selector excludes the map iframe'
		);

		const firstControl = dialog.querySelector<HTMLButtonElement>('[data-testid="first-control"]');
		const lastControl = dialog.querySelector<HTMLButtonElement>('[data-testid="last-control"]');
		const close = dialog.querySelector<HTMLButtonElement>('button[aria-label="Close modal"]');
		assert.ok(firstControl && lastControl && close);

		lastControl.focus();
		press('Tab');
		assert.equal(document.activeElement, close, 'Tab wraps to the first dialog control');
		assert.notEqual(document.activeElement, iframe, 'Tab never lands on the map iframe');

		close.focus();
		press('Tab', true);
		assert.equal(document.activeElement, lastControl, 'Shift+Tab wraps to the last dialog control');
		assert.notEqual(document.activeElement, iframe, 'Shift+Tab never lands on the map iframe');

		press('Escape');
		await flush(100);
		assert.equal(
			document.querySelector('[role="dialog"]'),
			null,
			'Escape still closes the modal with the map iframe present'
		);
	} finally {
		unmount(instance);
		host.remove();
	}
});

test('a collapsed inert accordion panel cannot extend the modal Tab boundary', async () => {
	// CarbonAccordionItem marks its collapsed body inert. Those descendants can
	// still have layout in the DOM, so they must be filtered by ancestry, not
	// only by offsetParent/dimensions, or the trap treats a hidden control as
	// the last stop and lets Tab escape to <body>.
	const host = document.createElement('div');
	document.body.appendChild(host);
	const instance = mount(CarbonModal as never, {
		target: host,
		props: {
			open: true,
			title: 'World View',
			description: 'Running world map',
			hasFooter: false,
			children: collapsedAccordionContent
		}
	});

	try {
		await flush(100);
		const dialog = document.querySelector<HTMLElement>('[role="dialog"]');
		assert.ok(dialog, 'the modal rendered');

		const close = dialog.querySelector<HTMLButtonElement>('button[aria-label="Close modal"]');
		const firstControl = dialog.querySelector<HTMLButtonElement>('[data-testid="first-control"]');
		const lastControl = dialog.querySelector<HTMLButtonElement>('[data-testid="last-control"]');
		const collapsedControl = dialog.querySelector<HTMLButtonElement>(
			'[data-testid="collapsed-control"]'
		);
		assert.ok(firstControl && lastControl && close && collapsedControl);
		assert.ok(
			collapsedControl.closest('[inert]'),
			'the collapsed control is inside an inert panel'
		);

		lastControl.focus();
		press('Tab');
		assert.equal(
			document.activeElement,
			close,
			'Tab wraps from the true last reachable control to the first dialog control'
		);
		assert.notEqual(document.activeElement, collapsedControl, 'Tab never lands in the inert panel');

		close.focus();
		press('Tab', true);
		assert.equal(
			document.activeElement,
			lastControl,
			'Shift+Tab wraps from the first control to the true last reachable control'
		);
		assert.notEqual(
			document.activeElement,
			collapsedControl,
			'Shift+Tab never lands in the inert panel'
		);
	} finally {
		unmount(instance);
		host.remove();
	}
});

test('a summary disclosure keeps the forward and reverse Tab order through the footer', async () => {
	// <summary> is natively focusable and appears before the dialog footer.
	// Missing it from the trap made activeIndex -1, so forward Tab wrapped to
	// the header close and the footer actions were reachable only backwards.
	const host = document.createElement('div');
	document.body.appendChild(host);
	const instance = mount(CarbonModal as never, {
		target: host,
		props: {
			open: true,
			title: 'Schedule changes',
			secondaryButtonText: 'Cancel',
			primaryButtonText: 'Save',
			children: disclosureContent
		}
	});

	try {
		await flush(100);
		const dialog = document.querySelector<HTMLElement>('[role="dialog"]');
		assert.ok(dialog, 'the modal rendered');

		const close = dialog.querySelector<HTMLButtonElement>('button[aria-label="Close modal"]');
		const firstControl = dialog.querySelector<HTMLButtonElement>('[data-testid="first-control"]');
		const closedSummary = dialog.querySelector<HTMLElement>('[data-testid="closed-summary"]');
		const openSummary = dialog.querySelector<HTMLElement>('[data-testid="open-summary"]');
		const detailsControl = dialog.querySelector<HTMLButtonElement>(
			'[data-testid="details-control"]'
		);
		assert.ok(close && firstControl && closedSummary && openSummary && detailsControl);

		const footerAction = (label: string) => {
			const button = Array.from(dialog.querySelectorAll<HTMLButtonElement>('button')).find(
				(candidate) => candidate.textContent?.trim() === label
			);
			assert.ok(button, `${label} footer action rendered`);
			return button;
		};
		const cancel = footerAction('Cancel');
		const save = footerAction('Save');

		// Forward: the closed disclosure's summary leads into the sibling open
		// disclosure, then its action, then the footer, then wraps to the header.
		closedSummary.focus();
		assert.equal(document.activeElement, closedSummary);
		assert.equal(
			pressTab(dialog),
			false,
			'forward Tab from the summary is left to the native tab order'
		);
		assert.equal(document.activeElement, openSummary, 'forward Tab reaches the sibling summary');
		for (const [label, target] of [
			['the open disclosure action', detailsControl],
			['Cancel', cancel],
			['Save', save]
		] as const) {
			pressTab(dialog);
			assert.equal(document.activeElement, target, `forward Tab reaches ${label}`);
		}
		assert.equal(pressTab(dialog), true, 'forward Tab from the last footer action is trapped');
		assert.equal(document.activeElement, close, 'forward Tab wraps to the header close');

		// Reverse: symmetric order from the header close back out through the
		// footer and disclosures, then a final wrap from the first control.
		close.focus();
		assert.equal(pressTab(dialog, true), true, 'Shift+Tab from the first control is trapped');
		assert.equal(document.activeElement, save, 'Shift+Tab wraps to the last footer action');
		for (const [label, target] of [
			['Cancel', cancel],
			['the open disclosure action', detailsControl],
			['the open disclosure summary', openSummary],
			['the closed disclosure summary', closedSummary],
			['the first body control', firstControl]
		] as const) {
			pressTab(dialog, true);
			assert.equal(document.activeElement, target, `Shift+Tab reaches ${label}`);
		}
		assert.equal(
			pressTab(dialog, true),
			false,
			'Shift+Tab from the first body control is left to the native tab order'
		);
		assert.equal(document.activeElement, close, 'Shift+Tab reaches the header close');
		assert.equal(pressTab(dialog, true), true, 'Shift+Tab from the first control is trapped');
		assert.equal(document.activeElement, save, 'Shift+Tab wraps to the last footer action');
	} finally {
		unmount(instance);
		host.remove();
	}
});

test('the modal close control keeps its 32px target contract', async () => {
	// A 32px control must not be able to shrink below its target when the header
	// is tight at a narrow width. The icon is sized by the control, not by the
	// narrow-viewport media safety net.
	const host = document.createElement('div');
	document.body.appendChild(host);
	const instance = mount(CarbonModal as never, {
		target: host,
		props: {
			open: true,
			title: 'A title long enough to compete for header width',
			description: 'A description that also competes for the same header row.',
			hasFooter: false
		}
	});

	try {
		await flush(100);
		const dialog = document.querySelector<HTMLElement>('[role="dialog"]');
		assert.ok(dialog, 'the modal rendered');

		const close = dialog.querySelector<HTMLButtonElement>('button[aria-label="Close modal"]');
		assert.ok(close, 'the close control rendered');
		for (const token of [
			'inline-flex',
			'h-8',
			'min-h-8',
			'w-8',
			'min-w-8',
			'shrink-0',
			'items-center',
			'justify-center'
		]) {
			assert.ok(
				close.classList.contains(token),
				`the close control keeps the ${token} sizing contract`
			);
		}

		const icon = close.querySelector<SVGSVGElement>('svg');
		assert.ok(icon, 'the close icon rendered');
		for (const token of ['h-4', 'w-4', 'shrink-0']) {
			assert.ok(icon.classList.contains(token), `the close icon keeps ${token}`);
		}
	} finally {
		unmount(instance);
		host.remove();
	}
});

test('the narrow-viewport media safety net leaves inline SVG icons at control size', () => {
	// The <=767px safety net must constrain replaced content (photos, video,
	// canvas), not the inline SVG icons that controls size themselves. Including
	// svg here made the close glyph follow a shrinking header instead of the
	// control's own 32px target.
	const css = readFileSync(new URL('../../../app.css', import.meta.url), 'utf8').replace(
		/\r\n/g,
		'\n'
	);
	const narrow = css.match(/@media \(max-width: 767px\) \{([\s\S]*?)\n\}/);
	assert.ok(narrow, 'app.css keeps the narrow-viewport safety net');
	assert.doesNotMatch(
		narrow[1],
		/(^|[\s,])svg(?=[\s,{])/m,
		'inline SVG icons must not be resized by the narrow-viewport safety net'
	);
	assert.match(
		narrow[1],
		/img,\s*video,\s*canvas\s*\{/,
		'replaced content keeps the narrow-viewport width and height guard'
	);
});
