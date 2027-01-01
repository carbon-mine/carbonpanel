// SPDX-License-Identifier: MPL-2.0

/** Keeps the revealed edge a few pixels clear of the bar's own top edge. */
const FLOATING_BAR_GAP_PX = 8;

/**
 * Bring an element out from under the fixed Unsaved changes bar.
 *
 * The bar is `position: fixed`, so it contributes to neither the page scroll
 * extent nor an inner form scrollport. Measure how much of the element is
 * covered by the bar and scroll the nearest scrollable ancestor directly.
 * `scrollIntoView` with `scroll-padding` cannot satisfy the covered amount when
 * the published clearance is taller than that scrollport, so callers that know
 * the exact element use this instead. When no ancestor scrolls, the page does.
 */
export function revealAboveFloatingBar(element: HTMLElement | null): void {
	if (!element || typeof element.getBoundingClientRect !== 'function') return;
	const bar = document.querySelector<HTMLElement>('[data-carbon-floating-action-bar]');
	const barTop = bar?.getBoundingClientRect().top ?? window.innerHeight;
	const overflow = element.getBoundingClientRect().bottom - (barTop - FLOATING_BAR_GAP_PX);
	if (overflow <= 0) return;
	let node: HTMLElement | null = element.parentElement;
	while (node) {
		const style = getComputedStyle(node);
		if (/(auto|scroll)/.test(style.overflowY) && node.scrollHeight > node.clientHeight) {
			node.scrollTop += overflow;
			return;
		}
		node = node.parentElement;
	}
	window.scrollBy(0, overflow);
}

/**
 * Follow focus inside a form so a field never sits behind the bar.
 *
 * The callback fires after native focus scrolling and whenever the bar
 * publishes a new clearance (mount, resize, layout). The caller owns the
 * element filter and returns the cleanup.
 */
export function watchFloatingBarClearance(
	isCandidate: () => HTMLElement | null,
	onReveal: (element: HTMLElement) => void
): () => void {
	let frame = 0;
	const reveal = () => {
		cancelAnimationFrame(frame);
		frame = requestAnimationFrame(() => {
			const element = isCandidate();
			if (element) onReveal(element);
		});
	};
	const observer = new MutationObserver(reveal);
	observer.observe(document.documentElement, {
		attributes: true,
		attributeFilter: ['data-carbon-floating-bar-visible', 'style']
	});
	window.addEventListener('resize', reveal);
	reveal();
	return () => {
		observer.disconnect();
		window.removeEventListener('resize', reveal);
		cancelAnimationFrame(frame);
	};
}
