// SPDX-License-Identifier: MPL-2.0
// Check literal Python test commands, not path filters, comments or examples.
// Runner eligibility and test IDs are separate from this registration check.
import { test } from 'bun:test';
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';

const root = resolve(import.meta.dir, '../..');

// These scripts need arguments or a direct __main__ call. Importing them
// with unittest would silently select zero tests.
const standalone = new Map([
	['-m deploy.node.installer.test_node_installer_fixture', 'deploy/node/installer/test_node_installer_fixture.py'],
	['scripts/test-ignore-policies.py --docker', 'scripts/test-ignore-policies.py'],
	['scripts/test_mcp_real_binary.py --help | grep -F -- --binary', 'scripts/test_mcp_real_binary.py'],
	['-m scripts.mcp.test_mcp_real_binary --binary "$RUNNER_TEMP/carbonpanel-mcp" --evidence validation/mcp/mcp-real-binary-smoke.json', 'scripts/mcp/test_mcp_real_binary.py']
]);
const standalonePaths = new Set(standalone.values());

function registrations(workflows) {
	const paths = new Set();
	for (const workflow of workflows) {
		for (const job of Object.values(workflow.jobs)) {
			for (const { run } of job.steps ?? []) {
				// Require literal commands; do not interpret heredocs as shell code.
				if (!run || run.includes('<<')) continue;
				for (const line of run.replace(/\\\r?\n/g, ' ').split('\n')) {
					if (line.trim() === 'bash deploy/node/lxc/run-fixtures.sh') {
						paths.add('deploy/node/lxc/tests/test_node_lxc.py');
						continue;
					}
					const command = line.trim().match(/^python3?\s+(.+)$/)?.[1];
					if (!command) continue;
					if (standalone.has(command)) {
						paths.add(standalone.get(command));
						continue;
					}
					const args = command.split(/\s+/);
					if (args[0] !== '-m' || args[1] !== 'unittest') continue;
					const names = args.slice(2).filter(name => name !== '-v');
					if (!names.every(name => /^(?:scripts|deploy)(?:\.\w+)*\.test_\w+$/.test(name))) continue;
					for (const name of names) {
						const path = name.replaceAll('.', '/') + '.py';
						if (!standalonePaths.has(path)) paths.add(path);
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

test('partial runs, standalone commands passed to unittest and heredocs do not register', () => {
	const commands = [
		'python3 scripts/website/test_showcase_assets.py ShowcaseAssetsTest',
		'python3 -m unittest scripts.mcp.test_mcp_real_binary',
		'python3 -m unittest deploy.node.installer.test_node_installer_fixture',
		'python3 -m unittest scripts.test_pilot -k only_one',
		"cat <<'EOF'\npython3 -m unittest scripts.test_pilot\nEOF"
	];
	for (const run of commands) {
		assert.deepEqual([...registrations([{ jobs: { checks: { steps: [{ run }] } } }])], [], run);
	}
});

test('demo workflow selects its Python family, not unrelated files', () => {
	const path = resolve(root, '.github/workflows/public-demo-contract.yml');
	const workflow = Bun.YAML.parse(readFileSync(path, 'utf8'));
	for (const event of ['pull_request', 'push']) {
		const globs = workflow.on[event].paths.map(pattern => new Bun.Glob(pattern));
		const selected = file => globs.some(glob => glob.match('scripts/demo/' + file));
		for (const file of ['__init__.py', 'public_demo_artifact.py', 'test_public_demo_checkpoint.py']) {
			assert.ok(selected(file), event + ': ' + file);
		}
		for (const file of ['other.py', 'public_demo_artifact.py.bak', 'nested/public_demo_artifact.py']) {
			assert.ok(!selected(file), event + ': ' + file);
		}
	}
});

test('deployment registration distinguishes unittest modules from standalone fixtures', () => {
	const run = [
		'python3 -m unittest deploy.node.vm.test_node_vm_build scripts.node.test_node_vm_arm64_acceptance',
		'python3 -m unittest deploy.node.installer.test_node_installer_fixture',
		'# bash deploy/node/lxc/run-fixtures.sh',
	].join('\n');
	const commands = text => [...registrations([{ jobs: { checks: { steps: [{ run: text }] } } }])];
	assert.deepEqual(commands(run), [
		'deploy/node/vm/test_node_vm_build.py', 'scripts/node/test_node_vm_arm64_acceptance.py'
	]);
	assert.deepEqual(commands('python3 -m deploy.node.installer.test_node_installer_fixture'),
		['deploy/node/installer/test_node_installer_fixture.py']);
	assert.deepEqual(commands('bash deploy/node/lxc/run-fixtures.sh'),
		['deploy/node/lxc/tests/test_node_lxc.py']);
});

test('tracked script and deployment test suites have explicit workflow commands', () => {
	const tracked = execFileSync('git', ['ls-files', '-z', '--', '.github/workflows', 'scripts', 'deploy'], {
		cwd: root, encoding: 'utf8'
	}).split('\0');
	const suites = tracked.filter(path => /^(scripts|deploy)\//.test(path) && /\/(?:test[_-].+|.+\.test)\.py$/.test(path));
	assert.ok(suites.length > 0, 'empty Python test inventory');
	const workflows = tracked.filter(path => /^\.github\/workflows\/[^/]+\.ya?ml$/.test(path));
	const registered = registrations(workflows.map(path => Bun.YAML.parse(readFileSync(resolve(root, path), 'utf8'))));
	assert.deepEqual(suites.filter(path => !registered.has(path)), []);
});
