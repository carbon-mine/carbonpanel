// SPDX-License-Identifier: MPL-2.0
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { compile } from 'svelte/compiler';
import { render } from 'svelte/server';

// Render the real component so the assertions describe the markup that ships.
const source = readFileSync(new URL('./CarbonTabs.svelte', import.meta.url), 'utf8');
const compiledResult = compile(source, { filename: 'CarbonTabs.svelte', generate: 'server' });
const compiled = compiledResult.js.code.replace(
	"'svelte/internal/server'",
	JSON.stringify(import.meta.resolve('svelte/internal/server'))
);
const { default: Tabs } = await import(
	`data:text/javascript;base64,${Buffer.from(compiled).toString('base64')}`
);

const tabs = Array.from({ length: 12 }, (_, i) => ({ id: `tab-${i}`, label: `Section ${i}` }));

function classListOf(html: string, tag: string): string[][] {
	const match = html.match(new RegExp(`<${tag}\\b[^>]*class="([^"]*)"`, 'g')) ?? [];
	return match.map((element) => element.match(/class="([^"]*)"/)![1].split(/\s+/));
}

test('the tablist compiles without the interactive-focus warning', () => {
	// The handler belongs to each tab. Putting it on the tablist made the
	// compiler demand a tabindex for an interactive role, which would add a
	// second focus stop before the selected tab.
	const codes = compiledResult.warnings.map((warning) => warning.code);
	assert.deepEqual(codes, []);
});

test('the tab strip never grows a scrollbar', () => {
	const html = render(Tabs, { props: { tabs, selectedTab: 'tab-0' } }).body;
	const strip = classListOf(html, 'div').find((classes: string[]) =>
		classes.includes('scroll-strip')
	);

	assert.ok(strip, 'The tab list must use the scroll-strip utility');
	// scroll-strip is the single place that defines how a strip scrolls, so the
	// bar cannot reappear because a caller passed a different overflow class.
	assert.ok(!strip.includes('overflow-x-auto'), 'The strip must not set overflow-x itself');
});

test('tabs do not shrink or wrap, so the bar height cannot change', () => {
	const html = render(Tabs, { props: { tabs, selectedTab: 'tab-0' } }).body;
	const buttons = classListOf(html, 'button');

	assert.equal(buttons.length, tabs.length);
	for (const classes of buttons) {
		assert.ok(classes.includes('shrink-0'), 'A tab must not shrink below its label');
		assert.ok(classes.includes('whitespace-nowrap'), 'A tab label must not wrap');
	}
});

test('opt-in wrap keeps every tab in view at narrow widths', () => {
	// A single-row strip can scroll a late tab into view, but at rest the
	// remaining tabs are clipped. Callers that cannot afford that opt into
	// wrapping; the moving underline is omitted because it only describes one
	// row, while the selected tab keeps its background and weight.
	const html = render(Tabs, { props: { tabs, selectedTab: 'tab-0', wrap: true } }).body;
	const strip = classListOf(html, 'div').find((classes: string[]) =>
		classes.includes('scroll-strip')
	);
	assert.ok(strip, 'The tab list must use the scroll-strip utility');
	assert.ok(strip.includes('flex-wrap'), 'wrap must let tabs flow onto more rows');
	assert.doesNotMatch(html, /pointer-events-none absolute bottom-0/, 'no single-row underline');
	assert.match(source, /indicatorWidth > 0 && !wrap/, 'wrapped rows must not reuse one underline');
});

test('the selection indicator paints above the active tab background', () => {
	// The active tab carries an opaque background over the full strip height,
	// including the 2px zone where the indicator lives (backgrounds paint
	// under transparent borders). Without its own stacking level the accent
	// bar disappears under the active tab.
	assert.match(
		source,
		/pointer-events-none absolute bottom-0 left-0 z-20/,
		'indicator must stack above the z-10 tab buttons'
	);
});

test('the selection indicator stays inside the strip', () => {
	// The indicator only exists after layout, so it is asserted on the component
	// source. A negative offset would be clipped by the strip's hidden vertical
	// overflow, which is why it sits on the strip's inner bottom edge instead.
	assert.match(source, /bottom-0\b/);
	assert.doesNotMatch(source, /bottom-\[-1px\]/);
});
