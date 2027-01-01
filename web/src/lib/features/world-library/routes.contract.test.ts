// SPDX-License-Identifier: MPL-2.0
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

function route(segment: string): string {
	return readFileSync(new URL(`../../../routes/library/${segment}`, import.meta.url), 'utf8');
}

const list = route('+page.svelte');
const detail = route('[id]/+page.svelte');
const importPage = route('import/+page.svelte');
const wizard = route('new/+page.svelte');

for (const [name, source] of [
	['list', list],
	['detail', detail],
	['import', importPage],
	['wizard', wizard]
] as const) {
	test(`${name} route follows the page-header and token contract`, () => {
		const markup = source.slice(source.indexOf('</script>'));
		const firstCarbon = markup.indexOf('<Carbon');
		assert.ok(firstCarbon >= 0, `${name} must render a Carbon primitive`);
		assert.match(
			markup.slice(firstCarbon),
			/^<CarbonPageHeader/,
			`${name} must start with CarbonPageHeader`
		);
		assert.doesNotMatch(source, /class="[^"]*\bp-[68]\b/, `${name} must not add a page gutter`);
		assert.doesNotMatch(
			source,
			/#[0-9a-fA-F]{3,8}\b/,
			`${name} must not use arbitrary hex colours`
		);
		assert.match(
			source,
			/border-border|bg-card|text-foreground/,
			`${name} must use semantic tokens`
		);
		assert.match(source, /resolve\(/, `${name} must navigate through resolve()`);
		assert.doesNotMatch(source, /href="\/(?!\/)/, `${name} must not hard-code internal hrefs`);
		assert.match(
			source,
			/focus-ring/,
			`${name} must expose a visible focus ring on interactive links`
		);
	});
}

test('library list has grouped controls and distinct loading, empty, no-match and error states', () => {
	assert.match(list, /<CarbonSearch/);
	assert.match(list, /aria-label="Search saved revisions"/);
	assert.match(list, /aria-label="Filter revisions by edition"/);
	assert.match(list, /aria-sort=\{sortMode === key/);
	assert.match(list, /label="Saved world revisions"/);
	assert.match(list, /hidden w-\[18%\] min-\[360px\]:table-cell/);
	assert.match(list, /role="alert"|CarbonErrorState/);
	assert.match(list, /No saved library revisions yet/);
	assert.match(list, /No matching revisions/);
	assert.match(list, /aria-label=\{?["']Loading world library/);
	assert.match(list, /\{#each filtered as entry \(entry\.id\)\}/);
	assert.match(list, /<CarbonDataTable/);
	assert.match(list, /aria-label="Refresh running server worlds"/);
	assert.match(list, /<h2 id="running-worlds-heading"/);
	assert.match(list, /Running server worlds/);
});

test('saved revisions table fits desktop rows and exposes long names', () => {
	// Fixed column shares keep every visible column inside the table instead of
	// letting the longest name blow the row past the card and hide "Updated"
	// behind a scrollbar written off with `.scrollbar-width: none`.
	assert.match(list, /tableClass="table-fixed library-revisions-table"/);
	for (const share of ['w-[30%]', 'w-[18%]', 'w-[16%]']) {
		assert.ok(list.includes(share), `header must declare the ${share} column share`);
	}
	assert.match(list, /w-\[30%\][\s\S]*w-\[18%\][\s\S]*w-\[16%\]/);
	assert.match(list, /title=\{entry\.name\}/);
	assert.match(list, /<td class="min-w-0 px-3 py-3\.5">/);
	assert.doesNotMatch(list, /min-w-\[12rem\]/);
});

test('current revision cell wraps its shortened id and exposes the full value', () => {
	// table-fixed gives Current revision a 16% share, but shortId() still emits
	// 17 unbreakable characters for a real rev_ + 64-hex id ("rev_" + 12 + "…" + 4).
	// break-all keeps that string inside its cell instead of painting over Updated;
	// title preserves the full identifier. This source contract can only prove the
	// hooks are present: the browser lane at 1280-1460 must measure the rendered
	// wrap and confirm the Updated column is not overlapped.
	assert.match(
		list,
		/<td\s+class="[^"]*\bbreak-all\b[^"]*"\s+title=\{entry\.currentRevisionId\}\s*>\s*\{shortId\(entry\.currentRevisionId\)\}/
	);
});

test('narrow table safety net keeps fixed and scroll-region tables real tables', () => {
	// The global <=767px `table { display:block; overflow-x:auto }` rule makes
	// table-layout:fixed a no-op and gives a scroll-region table its own hidden
	// scroller. These opt-outs restore the intended owner of the overflow.
	const css = readFileSync(new URL('../../../app.css', import.meta.url), 'utf8');
	assert.match(
		css,
		/\.library-revisions-table,\s*\.scroll-region > table\s*\{\s*display: table;\s*overflow: visible;/
	);
});

test('the running-worlds refresh keeps the shared Carbon icon-button hit area', () => {
	assert.match(
		list,
		/<CarbonButton[\s\S]*kind="ghost"[\s\S]*size="md"[\s\S]*iconOnly[\s\S]*aria-label="Refresh running server worlds"/
	);
});

test('library map is a same-route modal for the exact running server world', () => {
	assert.match(list, /runningWorldMapKey\(server\.id, level\)/);
	assert.match(
		list,
		/<WorldViewWorkspace[\s\S]*serverId=\{mapRef\.serverId\}[\s\S]*worldKey=\{mapKey \?\? undefined\}[\s\S]*presentation="dialog"/
	);
	assert.match(list, /<CarbonModal[\s\S]*open=\{mapRequested\}/);
	assert.match(list, /restoreFocusTo=\{mapTrigger\}/);
	assert.match(list, /\{#if mapRequested\}[\s\S]*<WorldViewWorkspace/);
	assert.match(
		list,
		/for \(const key of \['map', 'dimension', 'x', 'z', 'layer'\]\) url\.searchParams\.delete\(key\)/
	);
	assert.equal(
		(list.match(/eslint-disable-next-line svelte\/no-navigation-without-resolve/g) ?? []).length,
		2,
		'only the two query-string map navigations may opt out of resolve()'
	);
	assert.doesNotMatch(list, /eslint-disable svelte\/no-navigation-without-resolve/);
	assert.doesNotMatch(
		list,
		/href=\{[^}]*map=/,
		'the library must not navigate to the server route for a map'
	);
});

test('library map rejects wrong-kind and empty world references before rendering', () => {
	// The route trusts runningWorldMapRef, which is covered directly in
	// running-worlds.test.ts for LIBRARY_BINDING and empty server/level keys.
	assert.match(list, /runningWorldMapRef\(mapKey \?\? undefined\)/);
	assert.doesNotMatch(list, /decodeWorldKey\(mapKey/);
	assert.match(list, /The map link does not identify a running server world\./);
	assert.match(list, /Invalid World View link/);
	assert.doesNotMatch(list, /'unknown level'/);
});

test('library map views are read-only without implying server commands are unavailable', () => {
	assert.match(
		list,
		/Map viewing is read-only; server commands remain available only with their own permissions\./
	);
	assert.doesNotMatch(list, /Viewing is read-only and does not change the server/);
});

test('library query-string navigations handle aborted navigation rejections', () => {
	assert.equal(
		(list.match(/void goto\(url, \{[^}]*\}\)\.catch\(\(\) => undefined\);/g) ?? []).length,
		2,
		'both map query navigations must catch aborted goto() rejections'
	);
	assert.doesNotMatch(list, /void goto\(url, \{[^}]*\}\);/);
});

test('live worlds stay secondary to saved revisions and distinguish pending reads', () => {
	const revisions = list.indexOf('id="saved-revisions-heading"');
	const live = list.indexOf('id="running-worlds-heading"');
	assert.ok(revisions >= 0 && live > revisions, 'saved revisions must lead the page hierarchy');
	assert.match(list, /const observed = Object\.hasOwn\(references, server\.id\)/);
	assert.match(list, /ref\?\.state === 'unavailable'/);
	assert.match(list, /!observed[\s\S]*Loading map\.\.\./);
	assert.match(list, /else if ref\?\.level[\s\S]*View map[\s\S]*Map unavailable/);
});

test('live world edition labels recognise the Bedrock image', () => {
	assert.match(list, /itzg\/minecraft-bedrock-server/);
	assert.match(list, /edition === 'bedrock'[\s\S]*'Bedrock'/);
});

test('detail tabs wrap and data tables become visible keyboard scroll regions', () => {
	// At 390px the four labels need more width than the panel has. Wrapping
	// keeps every tab reachable without a hidden scroll strip or page gutter.
	assert.match(detail, /<CarbonTabs \{tabs\} bind:selectedTab idPrefix="world" wrap \/>/);
	// Narrow tables still need sideways room, so the overflow is a named,
	// focusable region with a visible bar rather than invisible clipping.
	assert.equal((detail.match(/class="scroll-region focus-ring hidden md:block"/g) ?? []).length, 4);
	for (const label of [
		'Revision history',
		'Active bindings',
		'Compatibility findings',
		'Import jobs'
	]) {
		assert.ok(detail.includes(`aria-label="${label}"`), `missing scroll region ${label}`);
	}
	// Below md the same rows render as cards so no column sits off-screen at
	// rest; the desktop scroll regions are the only horizontal owners.
	assert.equal((detail.match(/class="divide-y divide-border md:hidden"/g) ?? []).length, 4);
	assert.doesNotMatch(detail, /class="overflow-x-auto"/);
});

test('detail route shows classified findings, gating, binding and explicit recovery', () => {
	assert.match(detail, /checkCompatibility/);
	assert.match(detail, /confidencePresentation/);
	assert.match(detail, /Unknown findings gate binding/);
	assert.match(detail, /bindingGateReason\(report\.overall, unknownFindings\.length\)/);
	assert.match(detail, /verdictGatesBinding\(report\?\.overall\)/);
	assert.match(detail, /gatedByVerdict/);
	assert.doesNotMatch(detail, /isUnknownConfidence\(report\?\.overall\)/);
	assert.match(detail, /operationOutcomePresentation\(pendingOperation\.outcome\)/);
	assert.match(detail, /resolveOperation/);
	assert.match(detail, /No silent retry|not retried automatically|resolve it before trying again/i);
	assert.match(detail, /aria-live="assertive"/);
	assert.match(detail, /unbindWorld/);
	assert.match(detail, /consistencyPresentation/);
	assert.doesNotMatch(detail, /resolveWorldOperation[\s\S]{0,80}catch[\s\S]{0,80}bindWorld/);
});

test('import route separates artifact import from manual prebuilt-world import', () => {
	assert.match(importPage, /searchWorldArtifacts/);
	assert.match(importPage, /getProviderCapabilities/);
	assert.match(importPage, /A modpack or datapack is not a prebuilt world/);
	assert.match(importPage, /No automated prebuilt-world discovery/);
	assert.match(importPage, /D11/);
	assert.match(importPage, /Planet Minecraft/);
	assert.match(importPage, /MinecraftMaps/);
	assert.match(importPage, /Marketplace/);
	assert.match(importPage, /projectTypes = \[[^\]]*modpack[^\]]*datapack/);
	assert.match(importPage, /<CarbonEmptyState/);
});

test('wizard is grouped, schema-derived and previews before creating', () => {
	for (const label of ['Basic', 'Worldgen', 'Gameplay', 'Datapacks', 'Advanced / Expert']) {
		assert.ok(wizard.includes(label), `missing wizard group ${label}`);
	}
	assert.match(wizard, /getWorldConfigSchema/);
	assert.match(wizard, /control\.group/);
	assert.match(wizard, /stepFor\(control\)/);
	assert.match(wizard, /classificationPresentation/);
	assert.match(wizard, /isUnsafeClassification/);
	assert.match(wizard, /applies: \{control\.appliesWhen/i);
	assert.match(wizard, /previewWorldConfig/);
	assert.match(wizard, /createWorld\(/);
	assert.match(wizard, /preview\.validationErrors/);
	assert.match(wizard, /preview\.conflicts/);
	assert.ok(
		wizard.indexOf('previewWorldConfig') < wizard.indexOf('createWorld('),
		'preview must precede creation'
	);
	assert.match(wizard, /<CarbonAccordionItem/);
});

test('production store composes every required RPC through create(Schema, ...)', () => {
	const store = readFileSync(new URL('../../stores/world-library.ts', import.meta.url), 'utf8');
	assert.match(store, /rpcClient\.world/);
	for (const method of [
		'listWorldEntries',
		'getWorldEntry',
		'listRevisions',
		'getRevision',
		'listBindings',
		'listImportJobs',
		'importWorld',
		'checkCompatibility',
		'bindWorld',
		'unbindWorld',
		'resolveWorldOperation',
		'getWorldConfigSchema',
		'previewWorldConfig',
		'createWorldFromConfig',
		'searchWorldArtifacts',
		'getProviderCapabilities'
	]) {
		assert.ok(store.includes(method), `store is missing ${method}`);
	}
	assert.match(store, /create\(ListWorldEntriesRequestSchema/);
	assert.match(store, /create\(CreateWorldFromConfigRequestSchema/);
	assert.match(store, /silentCallOptions/);
});
