// SPDX-License-Identifier: MPL-2.0
import { build } from 'vite';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { dirname, resolve } from 'node:path';
import { mkdir, lstat, rm, cp, readFile, writeFile, readdir } from 'node:fs/promises';
import { execFileSync } from 'node:child_process';
import { assetCacheKey, homepageAssetURL } from './asset-cache.mjs';

const app = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const root = resolve(app, '..');
const generated = resolve(root, '.website-build');
const output = resolve(generated, 'landing');
const configFile = resolve(app, 'homepage-fragments/vite.config.ts');
const server = resolve(generated, 'fragment-render');
const assets = resolve(output, 'assets/demo');
// A previous build may still have the old standalone HTML or retired assets.
await mkdir(generated, { recursive: true });
if ((await lstat(generated)).isSymbolicLink())
	throw new Error('Refusing linked website build root');
await rm(output, { recursive: true, force: true });
await cp(resolve(root, 'website/marketing-public'), output, {
	recursive: true,
	filter: (path) => !/\.html?$/i.test(path)
});
await build({
	root: app,
	configFile,
	build: {
		ssr: 'homepage-fragments/render.ts',
		outDir: server,
		emptyOutDir: true,
		rollupOptions: { output: { entryFileNames: 'render.mjs' } }
	}
});
await build({
	root: app,
	configFile,
	build: {
		outDir: assets,
		emptyOutDir: true,
		manifest: true,
		rollupOptions: { input: 'homepage-fragments/loader.ts' }
	}
});
const manifest = JSON.parse(await readFile(resolve(assets, '.vite/manifest.json'), 'utf8'));
const entry = manifest['homepage-fragments/loader.ts'];
const cssFile = (await readdir(assets)).find((name) => name.endsWith('.css'));
if (!entry || !cssFile) throw new Error('Missing fragment assets');
// Root tokens must target the shadow host, so typography, density and motion
// roles inherit exactly as they do from :root in the installed application.
const tokens = await readFile(resolve(app, 'src/lib/design-system/tokens.css'), 'utf8');
const hostTokens = tokens.replaceAll(':where(:root)', ':host').replaceAll(':root', ':host');
const tokenFile = `tokens-${assetCacheKey(hostTokens)}.css`;
await writeFile(resolve(assets, tokenFile), hostTokens);
const { fragments } = await import(pathToFileURL(resolve(server, 'render.mjs')).href);
const page = await readFile(resolve(root, 'website/src/pages/index.astro'), 'utf8');
const markup = {
	...fragments([`./assets/demo/${tokenFile}`, `./assets/demo/${cssFile}`]),
	loader: `<script type="module" src="./assets/demo/${entry.file}"></script>`
};
for (const name of Object.keys(markup)) {
	const reference = `set:html={fragments.${name}}`;
	if (page.split(reference).length !== 2) throw new Error(`Expected one ${reference}`);
}
const urls = {};
for (const name of ['styles.css', 'script.js']) {
	const path = `./assets/${name}`;
	urls[path] = homepageAssetURL(page, path, await readFile(resolve(output, 'assets', name)));
}
await writeFile(resolve(server, 'fragments.json'), JSON.stringify({ ...markup, assets: urls }));
await writeFile(
	resolve(assets, 'source.json'),
	JSON.stringify(
		{
			sourceRevision: execFileSync('git', ['rev-parse', 'HEAD'], {
				cwd: root,
				encoding: 'utf8'
			}).trim(),
			fixtureVersion: 5,
			components: ['ServerLifecycleActions', 'StudioModTable', 'ScheduledChanges'],
			data: 'browser-local samples; no connected server'
		},
		null,
		2
	)
);
console.log(`Homepage assets: ${output}; prerendered fragments: ${server}/fragments.json`);
