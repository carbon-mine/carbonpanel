// SPDX-License-Identifier: MPL-2.0
// Real-DOM coverage for the migrated Additional Ports and Docker Overrides
// editors. These mount the actual Svelte components and drive their public
// controls rather than asserting on source text.
import test from 'node:test';
import assert from 'node:assert/strict';
import type { DockerOverrides } from '$lib/proto/carbonpanel/v1/common_pb';
// @ts-expect-error -- Bun supplies this test-only module; the app tsconfig omits Bun types.
import { mock } from 'bun:test';
import '../../../test/dom-setup.mjs';

mock.module('$app/navigation', () => ({
	goto: () => Promise.resolve(),
	invalidateAll: () => Promise.resolve(),
	onNavigate: () => {},
	beforeNavigate: () => {},
	afterNavigate: () => {},
	pushState: () => {},
	replaceState: () => {},
	preloadData: () => Promise.resolve()
}));
mock.module('$app/paths', () => ({
	resolve: (path: string) => path,
	asset: (path: string) => path
}));
mock.module('$app/env', () => ({ browser: true }));
mock.module('$app/state', () => ({
	page: { url: new URL('http://localhost/'), params: {}, data: {}, state: {} }
}));
mock.module('svelte-sonner', () => ({
	toast: { error: () => {}, success: () => {}, info: () => {} }
}));

const { mount, unmount } = await import('svelte');
const { create, toJson } = await import('@bufbuild/protobuf');
const { AdditionalPortSchema, DockerOverridesSchema } =
	await import('$lib/proto/carbonpanel/v1/common_pb');
const { default: AdditionalPortsEditor } = await import('./additional-ports-editor.svelte');
const { default: DockerOverridesEditor } = await import('./docker-overrides-editor.svelte');

const flush = async (ms = 40) => {
	await new Promise((resolve) => setTimeout(resolve, ms));
};

function mountUi(Component: unknown, props: Record<string, unknown> = {}) {
	const target = document.createElement('div');
	document.body.appendChild(target);
	const instance = mount(Component as never, { target, props });
	return {
		target,
		instance,
		unmount() {
			unmount(instance);
			target.remove();
		}
	};
}

function controlByAriaLabel(root: ParentNode, label: string): HTMLElement {
	const control = Array.from(root.querySelectorAll<HTMLElement>('input, select, textarea')).find(
		(element) => element.getAttribute('aria-label') === label
	);
	assert.ok(control, `a control named "${label}" should render`);
	return control;
}

function fill(control: HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement, value: string) {
	control.value = value;
	control.dispatchEvent(new Event('input', { bubbles: true }));
	control.dispatchEvent(new Event('change', { bubbles: true }));
}

function toggle(control: HTMLInputElement, checked: boolean) {
	control.checked = checked;
	control.dispatchEvent(new Event('change', { bubbles: true }));
}

function buttonByText(root: ParentNode, text: string): HTMLButtonElement {
	const button = Array.from(root.querySelectorAll<HTMLButtonElement>('button')).find((candidate) =>
		candidate.textContent?.includes(text)
	);
	assert.ok(button, `a button labelled "${text}" should render`);
	return button;
}

function checkboxByLabel(root: ParentNode, text: string): HTMLInputElement {
	const label = Array.from(root.querySelectorAll('label')).find((candidate) =>
		candidate.textContent?.includes(text)
	);
	const checkbox = label?.querySelector<HTMLInputElement>('input[type="checkbox"]');
	assert.ok(checkbox, `a checkbox labelled "${text}" should render`);
	return checkbox;
}

test('additional ports add and remove rows with defaults and accessible names', async () => {
	const emitted: unknown[][] = [];
	const ui = mountUi(AdditionalPortsEditor, {
		ports: [],
		usedPorts: {},
		onchange: (ports: unknown[]) => emitted.push(ports)
	});
	try {
		assert.match(ui.target.textContent ?? '', /No additional ports configured/);

		buttonByText(ui.target, 'Add Port').click();
		await flush(0);

		const name = controlByAriaLabel(ui.target, 'Name for additional port 1') as HTMLInputElement;
		const container = controlByAriaLabel(
			ui.target,
			'Container port for additional port 1'
		) as HTMLInputElement;
		const host = controlByAriaLabel(
			ui.target,
			'Host port for additional port 1'
		) as HTMLInputElement;
		const protocol = controlByAriaLabel(
			ui.target,
			'Protocol for additional port 1'
		) as HTMLSelectElement;
		const expose = controlByAriaLabel(
			ui.target,
			'Expose additional port 1 publicly'
		) as HTMLInputElement;

		assert.equal(name.value, '');
		assert.equal(container.value, '25566');
		assert.equal(host.value, '25566');
		assert.equal(protocol.value, 'tcp');
		assert.equal(expose.checked, false);
		assert.ok(ui.target.querySelector('[aria-label="Remove additional port 1"]'));

		const added = emitted.at(-1) as Array<Record<string, unknown>>;
		assert.equal(added.length, 1);
		assert.equal(added[0].containerPort, 25566);
		assert.equal(added[0].hostPort, 25566);
		assert.equal(added[0].protocol, 'tcp');
		assert.equal(added[0].exposePublic, false);

		(
			ui.target.querySelector('[aria-label="Remove additional port 1"]') as HTMLButtonElement
		).click();
		await flush(0);
		assert.match(ui.target.textContent ?? '', /No additional ports configured/);
		assert.deepEqual(emitted.at(-1), []);
	} finally {
		ui.unmount();
	}
});

test('additional ports edits name, ports, protocol and public exposure', async () => {
	const emitted: Array<Array<Record<string, unknown>>> = [];
	const port = create(AdditionalPortSchema, {
		name: 'BlueMap',
		containerPort: 8100,
		hostPort: 8100,
		protocol: 'tcp'
	});
	const ui = mountUi(AdditionalPortsEditor, {
		ports: [port],
		usedPorts: {},
		onchange: (ports: unknown[]) => emitted.push(ports as Array<Record<string, unknown>>)
	});
	try {
		fill(
			controlByAriaLabel(ui.target, 'Name for additional port 1') as HTMLInputElement,
			'BlueMap Web'
		);
		fill(
			controlByAriaLabel(ui.target, 'Container port for additional port 1') as HTMLInputElement,
			'8101'
		);
		fill(
			controlByAriaLabel(ui.target, 'Host port for additional port 1') as HTMLInputElement,
			'9000'
		);
		fill(
			controlByAriaLabel(ui.target, 'Protocol for additional port 1') as HTMLSelectElement,
			'udp'
		);
		toggle(
			controlByAriaLabel(ui.target, 'Expose additional port 1 publicly') as HTMLInputElement,
			true
		);
		await flush(0);

		const updated = emitted.at(-1)?.[0];
		assert.ok(updated);
		assert.equal(updated.name, 'BlueMap Web');
		assert.equal(updated.containerPort, 8101);
		assert.equal(updated.hostPort, 9000);
		assert.equal(updated.protocol, 'udp');
		assert.equal(updated.exposePublic, true);
		assert.equal(ui.target.querySelector('[role="alert"]'), null, 'a valid row has no error');
	} finally {
		ui.unmount();
	}
});

test('additional ports validates used, out-of-range and duplicate host ports', async () => {
	const first = create(AdditionalPortSchema, {
		name: 'First',
		containerPort: 8100,
		hostPort: 8100,
		protocol: 'tcp'
	});
	const second = create(AdditionalPortSchema, {
		name: 'Second',
		containerPort: 8200,
		hostPort: 8200,
		protocol: 'tcp'
	});
	const ui = mountUi(AdditionalPortsEditor, {
		ports: [first, second],
		usedPorts: { 9000: true }
	});
	try {
		const firstHost = controlByAriaLabel(
			ui.target,
			'Host port for additional port 1'
		) as HTMLInputElement;
		const secondHost = controlByAriaLabel(
			ui.target,
			'Host port for additional port 2'
		) as HTMLInputElement;

		fill(firstHost, '9000');
		await flush(0);
		assert.match(ui.target.textContent ?? '', /Port 9000 is already in use/);
		assert.equal(firstHost.getAttribute('aria-invalid'), 'true');
		const describedBy = firstHost.getAttribute('aria-describedby');
		assert.ok(describedBy, 'the invalid field points at its error text');
		assert.match(document.getElementById(describedBy ?? '')?.textContent ?? '', /already in use/);

		fill(firstHost, '70000');
		await flush(0);
		assert.match(ui.target.textContent ?? '', /Port must be between 1 and 65535/);

		fill(firstHost, '8200');
		await flush(0);
		assert.match(ui.target.textContent ?? '', /Duplicate port 8200\/tcp/);
		assert.equal(secondHost.value, '8200', 'the other row keeps its own value');
	} finally {
		ui.unmount();
	}
});

test('additional ports keeps controls disabled when the editor is disabled', async () => {
	const port = create(AdditionalPortSchema, {
		name: 'Disabled',
		containerPort: 8100,
		hostPort: 8100,
		protocol: 'tcp'
	});
	const ui = mountUi(AdditionalPortsEditor, { ports: [port], disabled: true });
	try {
		assert.equal(buttonByText(ui.target, 'Add Port').disabled, true);
		assert.equal(
			(controlByAriaLabel(ui.target, 'Name for additional port 1') as HTMLInputElement).disabled,
			true
		);
		assert.equal(
			(ui.target.querySelector('[aria-label="Remove additional port 1"]') as HTMLButtonElement)
				.disabled,
			true
		);
	} finally {
		ui.unmount();
	}
});

test('docker overrides add, edit and remove environment variables and labels', async () => {
	const emitted: Array<Record<string, unknown> | undefined> = [];
	const ui = mountUi(DockerOverridesEditor, {
		overrides: undefined,
		collapsible: false,
		onchange: (overrides: Record<string, unknown> | undefined) => emitted.push(overrides)
	});
	try {
		assert.match(ui.target.textContent ?? '', /No environment variables configured/);
		assert.match(ui.target.textContent ?? '', /No labels configured/);

		buttonByText(ui.target, 'Add Variable').click();
		await flush(0);
		assert.deepEqual(emitted.at(-1)?.environment, { VAR_0: '' });

		fill(controlByAriaLabel(ui.target, 'Environment variable 1 name') as HTMLInputElement, 'MODE');
		await flush(0);
		// Renaming the key re-keys the row, so resolve the value field afresh.
		fill(
			controlByAriaLabel(ui.target, 'Environment variable 1 value') as HTMLInputElement,
			'creative'
		);
		await flush(0);
		assert.deepEqual(emitted.at(-1)?.environment, { MODE: 'creative' });

		buttonByText(ui.target, 'Add Label').click();
		await flush(0);
		fill(controlByAriaLabel(ui.target, 'Label 1 name') as HTMLInputElement, 'com.example.role');
		await flush(0);
		// Renaming the key re-keys the row, so resolve the value field afresh.
		fill(controlByAriaLabel(ui.target, 'Label 1 value') as HTMLInputElement, 'web');
		await flush(0);
		assert.deepEqual(emitted.at(-1)?.labels, { 'com.example.role': 'web' });

		(
			ui.target.querySelector(
				'[aria-label="Remove environment variable MODE"]'
			) as HTMLButtonElement
		).click();
		await flush(0);
		assert.deepEqual(emitted.at(-1)?.environment, {});

		(
			ui.target.querySelector('[aria-label="Remove label com.example.role"]') as HTMLButtonElement
		).click();
		await flush(0);
		assert.deepEqual(emitted.at(-1)?.labels ?? {}, {}, 'removing the last label clears the map');
	} finally {
		ui.unmount();
	}
});

test('docker overrides add, edit and remove volume mounts', async () => {
	const emitted: Array<Record<string, unknown> | undefined> = [];
	const ui = mountUi(DockerOverridesEditor, {
		overrides: undefined,
		collapsible: false,
		onchange: (overrides: Record<string, unknown> | undefined) => emitted.push(overrides)
	});
	try {
		assert.match(ui.target.textContent ?? '', /No volume mounts configured/);
		buttonByText(ui.target, 'Add Volume').click();
		await flush(0);

		const added = emitted.at(-1)?.volumes as Array<Record<string, unknown>>;
		assert.equal(added.length, 1);
		assert.equal(added[0].source, '');
		assert.equal(added[0].target, '');
		assert.equal(added[0].type, 'bind');
		assert.equal(added[0].readOnly, false);
		assert.equal(added[0].createDir, false);

		fill(controlByAriaLabel(ui.target, 'Volume mount 1 source') as HTMLInputElement, '/host/data');
		fill(controlByAriaLabel(ui.target, 'Volume mount 1 target') as HTMLInputElement, '/data');
		fill(
			controlByAriaLabel(ui.target, 'Mount type for volume mount 1') as HTMLSelectElement,
			'volume'
		);
		toggle(checkboxByLabel(ui.target, 'Read Only'), true);
		await flush(0);

		const edited = emitted.at(-1)?.volumes as Array<Record<string, unknown>>;
		assert.equal(edited[0].source, '/host/data');
		assert.equal(edited[0].target, '/data');
		assert.equal(edited[0].type, 'volume');
		assert.equal(edited[0].readOnly, true);

		toggle(checkboxByLabel(ui.target, 'Pre-create Dir'), true);
		await flush(0);
		const precreated = emitted.at(-1)?.volumes as Array<Record<string, unknown>>;
		assert.equal(precreated[0].createDir, true);
		assert.equal(precreated[0].readOnly, false, 'pre-create and read-only stay exclusive');

		(ui.target.querySelector('[aria-label="Remove volume mount 1"]') as HTMLButtonElement).click();
		await flush(0);
		assert.match(ui.target.textContent ?? '', /No volume mounts configured/);
		assert.deepEqual(emitted.at(-1)?.volumes, [], 'removing the last mount clears the list');
	} finally {
		ui.unmount();
	}
});

test('docker overrides parse resource, network, DNS and entrypoint fields', async () => {
	const emitted: Array<Record<string, unknown> | undefined> = [];
	const ui = mountUi(DockerOverridesEditor, {
		overrides: undefined,
		collapsible: false,
		onchange: (overrides: Record<string, unknown> | undefined) => emitted.push(overrides)
	});
	try {
		const cpu = ui.target.querySelector<HTMLInputElement>('#cpu-limit');
		const cpuset = ui.target.querySelector<HTMLInputElement>('#cpuset-cpus');
		const memory = ui.target.querySelector<HTMLInputElement>('#memory-limit');
		const network = ui.target.querySelector<HTMLInputElement>('#network-mode');
		const restart = ui.target.querySelector<HTMLInputElement>('#restart-policy');
		const dns = ui.target.querySelector<HTMLInputElement>('#dns-servers');
		const entrypoint = ui.target.querySelector<HTMLInputElement>('#entrypoint');
		assert.ok(cpu && cpuset && memory && network && restart && dns && entrypoint);

		assert.equal(
			ui.target.querySelector('label[for="cpu-limit"]')?.textContent?.trim(),
			'CPU Limit (cores)'
		);
		assert.equal(
			ui.target.querySelector('label[for="memory-limit"]')?.textContent?.trim(),
			'Memory request (MB)'
		);
		const advisory = memory.getAttribute('aria-describedby');
		assert.ok(advisory);
		assert.match(document.getElementById(advisory ?? '')?.textContent ?? '', /advisory/);

		fill(cpu, '2.5');
		fill(cpuset, '0-3');
		fill(memory, '2048');
		fill(network, 'host');
		fill(restart, 'always');
		fill(dns, '8.8.8.8, 1.1.1.1');
		fill(entrypoint, '/bin/sh, -c, echo "hello"');
		toggle(ui.target.querySelector<HTMLInputElement>('#privileged-mode') as HTMLInputElement, true);
		await flush(0);

		const overrides = emitted.at(-1);
		assert.ok(overrides);
		assert.equal(overrides.cpuLimit, 2.5);
		assert.equal(overrides.cpusetCpus, '0-3');
		assert.equal(overrides.memoryLimit, 2048n);
		assert.equal(overrides.networkMode, 'host');
		assert.equal(overrides.restartPolicy, 'always');
		assert.deepEqual(overrides.dns, ['8.8.8.8', '1.1.1.1']);
		assert.deepEqual(overrides.entrypoint, ['/bin/sh', '-c', 'echo "hello"']);
		assert.equal(overrides.privileged, true);
	} finally {
		ui.unmount();
	}
});

test('docker overrides memory input keeps MiB values faithful and parity with JSON', async () => {
	// Known correct saved MiB on reopen.
	const ui1 = mountUi(DockerOverridesEditor, {
		overrides: create(DockerOverridesSchema, { memoryLimit: 2048n }),
		collapsible: false,
		onchange: () => {}
	});
	try {
		const memory = ui1.target.querySelector<HTMLInputElement>('#memory-limit');
		assert.ok(memory);
		assert.equal(memory.value, '2048');
	} finally {
		ui1.unmount();
	}

	// Existing large stored value displayed faithfully with no implicit normalization.
	const large = 9007199254740993n;
	const ui2 = mountUi(DockerOverridesEditor, {
		overrides: create(DockerOverridesSchema, { memoryLimit: large }),
		collapsible: false,
		onchange: () => {}
	});
	try {
		const memory = ui2.target.querySelector<HTMLInputElement>('#memory-limit');
		assert.ok(memory);
		assert.equal(memory.value, large.toString());
	} finally {
		ui2.unmount();
	}

	// Clear to the protobuf default, which is omitted from the wire payload.
	const emitted: Array<Record<string, unknown> | undefined> = [];
	const ui3 = mountUi(DockerOverridesEditor, {
		overrides: create(DockerOverridesSchema, {
			memoryLimit: 2048n,
			shmSize: 67108864n,
			extraHosts: ['fixture.local:127.0.0.1']
		}),
		collapsible: false,
		onchange: (overrides: Record<string, unknown> | undefined) => emitted.push(overrides)
	});
	try {
		const memory = ui3.target.querySelector<HTMLInputElement>('#memory-limit');
		assert.ok(memory);
		fill(memory, '');
		await flush(0);
		const cleared = emitted.at(-1) as DockerOverrides | undefined;
		assert.equal(cleared?.memoryLimit, 0n);
		assert.ok(cleared);
		const clearedJson = toJson(DockerOverridesSchema, cleared);
		assert.ok(typeof clearedJson === 'object' && clearedJson !== null);
		assert.ok(!('memoryLimit' in clearedJson));
		assert.equal(cleared?.shmSize, 67108864n);
		assert.deepEqual(cleared?.extraHosts, ['fixture.local:127.0.0.1']);

		fill(memory, '4096');
		await flush(0);
		assert.equal((emitted.at(-1) as Record<string, unknown>).memoryLimit, 4096n);
	} finally {
		ui3.unmount();
	}
});

test('docker overrides refuses invalid JSON and applies valid JSON', async () => {
	const emitted: Array<Record<string, unknown> | undefined> = [];
	const ui = mountUi(DockerOverridesEditor, {
		overrides: undefined,
		collapsible: false,
		onchange: (overrides: Record<string, unknown> | undefined) => emitted.push(overrides)
	});
	try {
		buttonByText(ui.target, 'JSON Editor').click();
		await flush(0);

		const textarea = ui.target.querySelector<HTMLTextAreaElement>('textarea');
		assert.ok(textarea);
		fill(textarea, '{not json');
		await flush(0);

		const alert = ui.target.querySelector('[role="alert"]');
		assert.ok(alert);
		assert.match(alert.textContent ?? '', /Invalid JSON/);
		assert.equal(textarea.getAttribute('aria-invalid'), 'true');
		const describedBy = textarea.getAttribute('aria-describedby');
		assert.equal(describedBy, 'docker-overrides-json-error');
		assert.equal(document.getElementById(describedBy)?.getAttribute('role'), 'alert');
		assert.equal(buttonByText(ui.target, 'Apply JSON').disabled, true);
		assert.equal(emitted.length, 0, 'invalid JSON never reaches onchange');

		fill(textarea, '{"environment":{"MODE":"json"},"memoryLimit":1024}');
		await flush(0);
		assert.equal(ui.target.querySelector('[role="alert"]'), null);
		buttonByText(ui.target, 'Apply JSON').click();
		await flush(0);

		const overrides = emitted.at(-1);
		assert.ok(overrides);
		assert.deepEqual(overrides.environment, { MODE: 'json' });
		assert.equal(overrides.memoryLimit, 1024n);
		assert.match(ui.target.textContent ?? '', /Environment Variables/);
	} finally {
		ui.unmount();
	}
});
