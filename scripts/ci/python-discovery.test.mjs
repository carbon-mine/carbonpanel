// SPDX-License-Identifier: MPL-2.0
// Check literal Python test commands, not path filters, comments or examples.
// Runner eligibility and test IDs are separate from this registration check.
import { test } from 'bun:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';

const root = resolve(import.meta.dir, '../..');

function registrations(workflows) {
	const paths = new Set();
	for (const workflow of workflows) {
		for (const job of Object.values(workflow.jobs)) {
			for (const { run } of job.steps ?? []) {
				if (!run) continue;
				for (const line of run.replace(/\\\r?\n/g, ' ').split('\n')) {
					const [python, ...args] = line.trim().split(/\s+#|[;&|<>]/, 1)[0].trim().split(/\s+/);
					if (!/^python3?$/.test(python)) continue;
					if (args[0] === '-m' && args[1] === 'unittest') {
						for (const name of args.slice(2)) {
							if (/^scripts(?:\.\w+)*\.test_\w+$/.test(name)) {
								paths.add(name.replaceAll('.', '/') + '.py');
							}
						}
					} else if (args[0] === '-m' && args[1] === 'scripts.mcp.test_mcp_real_binary' && args.includes('--binary')) {
						// A standalone smoke command, not a unittest module.
						paths.add('scripts/mcp/test_mcp_real_binary.py');
					} else if (args[0]?.startsWith('scripts/') && args[0].endsWith('.py')) {
						paths.add(args[0]);
					}
				}
			}
		}
	}
	return paths;
}

test('a path filter, commented command or single class cannot register a suite', () => {
	const run = [
		'# python3 -m unittest scripts.test_pilot',
		'python3 -m unittest scripts.ci.test_pilot && echo scripts.test_pilot',
		'python3 -m unittest scripts.ci.test_pilot; echo scripts.test_pilot',
		'python3 -m unittest scripts.test_pilot.OneCase # scripts.test_pilot',
		'python3 -m unittest \\',
		'  scripts.ci.test_pilot'
	].join('\n');
	const workflow = { on: { push: { paths: ['scripts/test_pilot.py'] } }, jobs: { checks: { steps: [{ run }] } } };
	assert.deepEqual([...registrations([workflow])], ['scripts/ci/test_pilot.py']);
});

test('tracked script test suites have explicit workflow commands', () => {
	const tracked = execFileSync('git', ['ls-files', '-z', '--', '.github/workflows', 'scripts'], {
		cwd: root, encoding: 'utf8'
	}).split('\0');
	const suites = tracked.filter(path => path.startsWith('scripts/') && /\/(?:test[_-].+|.+\.test)\.py$/.test(path));
	assert.ok(suites.length > 0, 'empty Python test inventory');
	const workflows = tracked.filter(path => /^\.github\/workflows\/[^/]+\.ya?ml$/.test(path));
	const registered = registrations(workflows.map(path => Bun.YAML.parse(readFileSync(resolve(root, path), 'utf8'))));
	assert.deepEqual(suites.filter(path => !registered.has(path)), []);
});
