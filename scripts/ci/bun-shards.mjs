// SPDX-License-Identifier: MPL-2.0
// Run from web/. Bun owns both discovery and the weighted split; never turn
// filenames into CLI filters (a filter can select more than one test file).
import assert from 'node:assert/strict';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const snapshot = join(import.meta.dir, 'bun-timings.json');
const read = (path) => JSON.parse(readFileSync(path, 'utf8'));
const count = (n) => Number.isSafeInteger(n) && n >= 0;

export function timingFiles(path) {
	const { version, files } = read(path);
	assert(version === 1 && files && typeof files === 'object' && !Array.isArray(files), 'invalid Bun timings');
	const paths = Object.keys(files).sort();
	assert(paths.length && paths.every((name) => name && count(files[name])), 'invalid file durations');
	return paths.map((path) => ({ path, ms: files[path] }));
}

function validate(report, lane) {
	assert.equal(report.lane, lane, 'wrong lane');
	assert(report.revision && typeof report.revision === 'string' && report.bun === '1.4.2', 'invalid revision or Bun version');
	assert(count(report.pass) && count(report.skip) && count(report.discovered), 'invalid counts');
	assert(Array.isArray(report.files) && report.files.length, 'empty manifest');
	const paths = report.files.map(({ path, ms }) => {
		assert(typeof path === 'string' && path && count(ms), 'invalid file entry');
		return path;
	});
	assert.equal(new Set(paths).size, paths.length, 'duplicate file');
	if (lane === 'control') assert.equal(paths.length, report.discovered, 'incomplete control');
	return paths;
}

export function verify(control, first, second) {
	const expected = validate(control, 'control');
	const actual = [...validate(first, '1'), ...validate(second, '2')];
	for (const shard of [first, second]) {
		assert.equal(shard.revision, control.revision, 'different revisions');
		assert.equal(shard.discovered, expected.length, 'different discovery counts');
	}
	assert.deepEqual(actual.sort(), expected.sort(), 'shards must cover the control exactly once');
	for (const key of ['pass', 'skip']) assert.equal(first[key] + second[key], control[key], `different ${key} totals`);
}

async function run(lane, output) {
	assert.equal(Bun.version, '1.4.2', 'use the CI Bun version');
	assert.notEqual(process.env.OSS245_LIVE_BROWSER, '1', 'live browser journeys are separate');
	const dir = mkdtempSync(join(tmpdir(), 'bun-shards-'));
	try {
		// Bun writes only executed files to the first timings file under --shard.
		// Use a fresh path: a failed write must not pass off the seed as a result.
		const timings = join(dir, 'actual.json');
		const cmd = [process.execPath, 'test', '--conditions=browser', '--isolate', `--timings=${timings}`, '--update-timings'];
		if (lane !== 'control') {
			timingFiles(snapshot);
			cmd.push(`--shard=${lane}/2`, `--timings=${snapshot}`);
		}
		const child = Bun.spawn(cmd, { stdout: 'inherit', stderr: 'pipe' });
		const chunks = [];
		for await (const chunk of child.stderr) {
			process.stderr.write(chunk);
			chunks.push(chunk);
		}
		const status = await child.exited;
		if (status !== 0) {
			process.exitCode = status || 1;
			return;
		}
		const log = Bun.stripANSI(Buffer.concat(chunks).toString());
		const summary = log.match(/^\s*(\d+) pass\s+(?:(\d+) skip\s+)?0 fail\s+(?:\d+ expect\(\) calls?\s+)?Ran (\d+) tests? across (\d+) files?\./m);
		assert(summary, 'missing Bun test summary');
		const [, passed, skipped = '0', tests, ran] = summary;
		const files = timingFiles(timings);
		assert.equal(files.length, Number(ran), 'timings must contain each executed file once');
		assert.equal(Number(passed) + Number(skipped), Number(tests), 'unexpected test outcomes');
		let discovered = files.length;
		if (lane !== 'control') {
			const selection = log.match(/^--shard=([12])\/2: running (\d+)\/(\d+) test files?$/m);
			assert(selection && selection[1] === lane && Number(selection[2]) === files.length, 'incomplete shard');
			discovered = Number(selection[3]);
		}
		const report = { lane, revision: process.env.GITHUB_SHA || 'local', bun: Bun.version,
			discovered, pass: Number(passed), skip: Number(skipped), files };
		validate(report, lane);
		writeFileSync(output, JSON.stringify(report, null, 2) + '\n', { flag: 'wx' });
	} finally {
		rmSync(dir, { recursive: true, force: true });
	}
}

if (import.meta.main) {
	const [lane, ...args] = process.argv.slice(2);
	if (lane === 'verify' && args.length === 3) {
		const reports = args.map(read);
		verify(...reports);
		console.log(`Verified ${reports[0].discovered} files exactly once (${reports[1].files.length} + ${reports[2].files.length}).`);
	} else if (['control', '1', '2'].includes(lane) && args.length === 1) {
		await run(lane, args[0]);
	} else {
		throw new Error('usage: bun bun-shards.mjs {control|1|2} REPORT | verify CONTROL FIRST SECOND');
	}
}
