// SPDX-License-Identifier: MPL-2.0
import { test } from 'bun:test';
import assert from 'node:assert/strict';
import { copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { timingFiles, verify } from './bun-shards.mjs';

function fixture() {
	const dir = mkdtempSync(join(tmpdir(), 'bun-shard-fixture-'));
	const script = join(dir, 'bun-shards.mjs');
	copyFileSync(join(import.meta.dir, 'bun-shards.mjs'), script);
	function write(path, data) {
		mkdirSync(dirname(join(dir, path)), { recursive: true });
		writeFileSync(join(dir, path), data);
	}
	function run(args, live = '0') {
		return Bun.spawnSync([process.execPath, script, ...args], {
			cwd: dir, env: { ...process.env, OSS245_LIVE_BROWSER: live }
		});
	}
	function success(...args) {
		const result = run(args);
		assert.equal(result.exitCode, 0, result.stderr.toString());
	}
	function report(lane, name) {
		success(lane, name);
		return JSON.parse(readFileSync(join(dir, name), 'utf8'));
	}
	return { dir, write, run, success, report };
}

test('production snapshot parses without freezing inventory or durations', () => {
	const files = timingFiles(join(import.meta.dir, 'bun-timings.json'));
	assert(files.length > 0);
	const paths = files.map(({ path }) => path);
	assert.equal(new Set(paths).size, paths.length);
	assert.deepEqual(paths, [...paths].sort());
	for (const { path, ms } of files) {
		assert.equal(typeof path, 'string');
		assert(path);
		assert(Number.isSafeInteger(ms) && ms >= 0);
	}
});

test('real Bun discovery and weighted execution match the isolated browser control exactly once', () => {
	const { dir, write, report, success } = fixture();
	try {
		write('node_modules/probe/package.json', JSON.stringify({ exports: { browser: './yes.js', default: './no.js' } }));
		write('node_modules/probe/yes.js', 'export default true');
		write('node_modules/probe/no.js', 'export default false');
		write('node_modules/probe/ignored.test.js', 'throw Error("not discovered")');
		const paths = ['-heavy.test.js', 'a.test.ts', "dir/[id] ' & β.test.mjs", 'nested/a.test.ts', 'z.spec.ts'];
		for (const path of paths) {
			write(path, `import { test, expect } from 'bun:test';
				import browser from 'probe';
				test('browser and fresh global', () => {
					expect(browser).toBe(true);
					expect(globalThis.seen).toBeUndefined();
					globalThis.seen = true;
				});`);
		}
		write('e2e/journey.spec.ts', `import {test} from 'bun:test'; test.skip('live only', () => {});`);
		const weights = { version: 1, files: { '-heavy.test.js': 9000, 'e2e/journey.spec.ts': 1, 'removed.test.ts': 12 } };
		for (const path of paths.slice(1, -1)) weights.files[path] = 1;
		write('bun-timings.json', JSON.stringify(weights));
		const control = report('control', 'all.json');
		const first = report('1', 'one.json');
		const second = report('2', 'two.json');
		const names = (result) => result.files.map(({ path }) => path);
		assert.deepEqual(names(control), [...paths, 'e2e/journey.spec.ts'].sort());
		assert.equal(control.pass, paths.length);
		assert.equal(control.skip, 1);
		assert.deepEqual(names(first), ['-heavy.test.js']);
		assert.deepEqual(names(report('2', 'repeat.json')), names(second));
		assert.equal(readFileSync(join(dir, 'bun-timings.json'), 'utf8'), JSON.stringify(weights));
		success('verify', 'all.json', 'one.json', 'two.json');
	} finally {
		rmSync(dir, { recursive: true, force: true });
	}
});

test('timingFiles refuses malformed shapes and negative durations', () => {
	const { dir, write } = fixture();
	try {
		write('malformed.json', JSON.stringify({ version: 1, files: [] }));
		write('negative.json', JSON.stringify({ version: 1, files: { 'a.test.js': -1 } }));
		assert.throws(() => timingFiles(join(dir, 'malformed.json')), /invalid Bun timings/);
		assert.throws(() => timingFiles(join(dir, 'negative.json')), /invalid file durations/);
	} finally {
		rmSync(dir, { recursive: true, force: true });
	}
});

test('nonzero child fails its shard without publishing success; live and invalid lanes are refused', () => {
	const { dir, write, run } = fixture();
	try {
		write('a.test.js', 'process.exit(23)');
		write('b.test.js', `import {test} from 'bun:test'; test('ok', () => {});`);
		write('bun-timings.json', JSON.stringify({ version: 1, files: { 'a.test.js': 1, 'b.test.js': 1 } }));
		assert.equal(run(['1', 'bad.json']).exitCode, 23);
		assert.match(run(['control', 'bad.json'], '1').stderr.toString(), /live browser journeys/);
		assert.match(run(['3', 'bad.json']).stderr.toString(), /usage:/);
		assert(!existsSync(join(dir, 'bad.json')));
	} finally {
		rmSync(dir, { recursive: true, force: true });
	}
});

test('verify rejects duplicate, missing, unexpected and mismatched evidence', () => {
	const common = { revision: 'abc', bun: '1.4.2', discovered: 2, pass: 1, skip: 0 };
	const a = { path: 'a.test.ts', ms: 0 };
	const b = { path: 'b.test.ts', ms: 1 };
	const first = { ...common, lane: '1', files: [a] };
	const second = { ...common, lane: '2', files: [b] };
	const control = { ...common, lane: 'control', pass: 2, files: [a, b] };
	verify(control, first, second);
	assert.throws(() => verify({ ...control, files: [a, a] }, first, second), /duplicate/);
	for (const change of [
		{ files: [b, b] }, { files: [] }, { files: [a] }, { files: [{ ...b, path: 'unknown' }] },
		{ discovered: 3 }, { lane: '1' }, { revision: 'def' }, { pass: 0 }, { skip: 1 }
	]) assert.throws(() => verify(control, first, { ...second, ...change }));
});
