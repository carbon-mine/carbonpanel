// SPDX-License-Identifier: MPL-2.0
// The empty at-time input must ask for a time instead of showing an invented
// 1970 instant. Happy DOM keeps the real native input element, so this checks
// the placeholder and value the operator actually sees. The disclosure test
// drives the real dialog's Tab boundary through its open consequences summary.
import test from 'node:test';
import assert from 'node:assert/strict';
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
	page: { url: new URL('http://localhost/'), params: {}, data: {} }
}));

const { mount, unmount } = await import('svelte');
const { default: ScheduleChangesDialog } = await import('./ScheduleChangesDialog.svelte');

const flush = async (ms = 80) => {
	await new Promise((resolve) => setTimeout(resolve, ms));
};

function button(root: ParentNode, label: string): HTMLButtonElement | undefined {
	return Array.from(root.querySelectorAll('button')).find(
		(candidate) => candidate.textContent?.trim() === label
	) as HTMLButtonElement | undefined;
}

function removeButton(root: ParentNode, summary: string): HTMLButtonElement {
	const found = root.querySelector<HTMLButtonElement>(
		`button[aria-label="Remove scheduled change: ${summary}"]`
	);
	assert.ok(found, `remove control for ${summary}`);
	return found;
}

// The trap only intercepts at its boundary; in between it leaves the event to
// the browser. This models the browser's sequential order so a test can follow
// a Tab the dialog deliberately did not cancel.
function pressTab(dialog: HTMLElement, shiftKey = false): boolean {
	const event = new KeyboardEvent('keydown', {
		key: 'Tab',
		shiftKey,
		bubbles: true,
		cancelable: true
	});
	window.dispatchEvent(event);
	if (!event.defaultPrevented) {
		const stops = Array.from(
			dialog.querySelectorAll<HTMLElement>(
				'a[href], button, input, select, textarea, summary, [tabindex]'
			)
		).filter((el) => !el.hasAttribute('disabled') && el.getAttribute('tabindex') !== '-1');
		const index = stops.indexOf(document.activeElement as HTMLElement);
		stops[(index + (shiftKey ? -1 : 1) + stops.length) % stops.length]?.focus();
	}
	return event.defaultPrevented;
}

async function mountDialog(props: Record<string, unknown>) {
	const target = document.createElement('div');
	document.body.appendChild(target);
	const instance = mount(ScheduleChangesDialog as never, {
		target,
		props: { open: true, ...props }
	});
	await flush();
	const dialog = document.querySelector<HTMLElement>('[role="dialog"]');
	assert.ok(dialog, 'the schedule dialog is open');
	return {
		dialog,
		cleanup: () => {
			unmount(instance);
			target.remove();
		}
	};
}

test('an empty at-time input shows the Choose a time placeholder, not 1970', async () => {
	const target = document.createElement('div');
	document.body.appendChild(target);
	const instance = mount(ScheduleChangesDialog as never, {
		target,
		props: {
			open: true,
			mode: 'schedule',
			onsubmit: async () => {}
		}
	});

	try {
		await flush(0);
		const dialog = document.querySelector<HTMLElement>('[role="dialog"]');
		assert.ok(dialog, 'the schedule dialog is open');
		const atTime = dialog.querySelector<HTMLInputElement>('input[type="radio"][value="at_time"]');
		assert.ok(atTime, 'the at-time choice renders');
		atTime.click();
		await flush(20);

		const field = dialog.querySelector<HTMLInputElement>('input[type="datetime-local"]');
		assert.ok(field, 'the datetime input renders for at-time');
		assert.equal(field.value, '', 'no timestamp is invented for an empty at-time draft');
		assert.equal(field.placeholder, 'Choose a time');
		assert.doesNotMatch(dialog.textContent ?? '', /1970/);
		assert.match(dialog.textContent ?? '', /Saved as UTC\./);
		assert.match(dialog.textContent ?? '', /timezone is used for this picker\./);
	} finally {
		unmount(instance);
		target.remove();
	}
});

test('the editable form explains each window without repeating it in a summary banner', async () => {
	const { dialog, cleanup } = await mountDialog({
		mode: 'schedule',
		onsubmit: async () => {}
	});

	const assertNoBanner = () => {
		assert.equal(dialog.querySelector('.schedule-summary'), null, 'the apply-mode banner is gone');
		assert.doesNotMatch(dialog.textContent ?? '', /not yet applied/i);
	};

	try {
		assertNoBanner();
		assert.match(dialog.textContent ?? '', /The batch waits for the next start or restart\./);

		(dialog.querySelector('input[type="radio"][value="idle"]') as HTMLInputElement).click();
		await flush(20);
		const idle = dialog.querySelector('input[type="number"]') as HTMLInputElement;
		assert.ok(idle, 'the idle field renders');
		assert.equal(idle.value, '15');
		assert.match(dialog.textContent ?? '', /A player joining resets the wait\./);
		assertNoBanner();

		idle.value = '30';
		idle.dispatchEvent(new InputEvent('input', { bubbles: true, composed: true }));
		await flush(20);
		assert.doesNotMatch(dialog.textContent ?? '', /After 30 idle minutes/);
		assertNoBanner();

		(dialog.querySelector('input[type="radio"][value="at_time"]') as HTMLInputElement).click();
		await flush(20);
		const atTime = dialog.querySelector('input[type="datetime-local"]') as HTMLInputElement;
		assert.ok(atTime, 'the timed field renders');
		atTime.value = '2030-01-02T03:04';
		atTime.dispatchEvent(new InputEvent('input', { bubbles: true, composed: true }));
		await flush(20);
		assert.match(dialog.textContent ?? '', /Saved as UTC ·/);
		assertNoBanner();

		(dialog.querySelector('input[type="radio"][value="next_restart"]') as HTMLInputElement).click();
		await flush(20);
		assert.equal(dialog.querySelector('input[type="datetime-local"]'), null);
		assert.equal(dialog.querySelector('input[type="number"]'), null);
		assertNoBanner();
	} finally {
		cleanup();
	}
});

test('a next-restart-only batch keeps only that window and the runtime note', async () => {
	const { dialog, cleanup } = await mountDialog({
		mode: 'schedule',
		nextRestartOnly: true,
		onsubmit: async () => {}
	});

	try {
		assert.ok(dialog.querySelector('input[type="radio"][value="next_restart"]'));
		assert.equal(dialog.querySelector('input[type="radio"][value="idle"]'), null);
		assert.equal(dialog.querySelector('input[type="radio"][value="at_time"]'), null);
		assert.match(dialog.textContent ?? '', /Scheduled server changes are applied by the restart/);
		assert.equal(dialog.querySelector('.schedule-summary'), null);
	} finally {
		cleanup();
	}
});

const reviewItems = [
	{ id: 'item-1', label: 'Configuration', summary: 'config: motd (first)' },
	{ id: 'item-2', label: 'Mod', summary: 'installed.jar' },
	{ id: 'item-3', label: 'Datapack', summary: 'terrain.zip' }
];

test('create and edit reuse the same dialog; edit adds the review-only content controls', async () => {
	const create = await mountDialog({ mode: 'schedule', onsubmit: async () => {} });
	try {
		assert.doesNotMatch(create.dialog.textContent ?? '', /Changes in this schedule/);
		assert.equal(
			create.dialog.querySelector('ul[aria-label="Scheduled changes under review"]'),
			null
		);
		assert.ok(button(create.dialog, 'Schedule changes'), 'create keeps its scheduling decision');
	} finally {
		create.cleanup();
	}

	const edit = await mountDialog({
		mode: 'edit',
		items: reviewItems,
		itemCount: reviewItems.length,
		initial: { choice: 'next_restart', applyAtUnix: 0, idleMinutes: 0 },
		onsubmit: async () => {}
	});
	try {
		assert.match(edit.dialog.textContent ?? '', /Changes in this schedule/);
		const list = edit.dialog.querySelector('[aria-label="Scheduled changes under review"]');
		assert.ok(list, 'the reviewed changes are listed');
		for (const item of reviewItems) {
			assert.match(list.textContent ?? '', new RegExp(item.label));
			assert.match(
				list.textContent ?? '',
				new RegExp(item.summary.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'))
			);
			assert.ok(removeButton(edit.dialog, item.summary), `a remove control exists for ${item.id}`);
		}
		assert.doesNotMatch(edit.dialog.textContent ?? '', /Add unsaved changes/);
		assert.ok(button(edit.dialog, 'Save schedule'), 'edit keeps the schedule-window save');
	} finally {
		edit.cleanup();
	}
});

test('removing a reviewed change is explicit and does not stack a second dialog', async () => {
	const removed: string[] = [];
	const { dialog, cleanup } = await mountDialog({
		mode: 'edit',
		items: reviewItems,
		itemCount: reviewItems.length,
		onsubmit: async () => {},
		onremove: async (itemId: string) => {
			removed.push(itemId);
		}
	});

	try {
		removeButton(dialog, 'installed.jar').click();
		await flush(20);
		assert.equal(
			document.querySelectorAll('[role="dialog"]').length,
			1,
			'destructive confirmation stays inside the review dialog'
		);
		const group = dialog.querySelector('[role="group"][aria-label="Remove Mod?"]');
		assert.ok(group, 'the changed row asks before removing');
		assert.match(group.textContent ?? '', /never apply/);
		assert.ok(button(group as HTMLElement, 'Cancel'), 'removal can be cancelled');
		assert.equal(
			document.activeElement?.textContent?.trim(),
			'Remove change',
			'the confirmation focuses its danger action'
		);

		button(group as HTMLElement, 'Cancel')!.click();
		await flush(20);
		assert.equal(
			document.activeElement,
			removeButton(dialog, 'installed.jar'),
			'cancel returns focus to the originating remove control'
		);

		removeButton(dialog, 'installed.jar').click();
		await flush(20);
		const reopened = dialog.querySelector('[role="group"][aria-label="Remove Mod?"]');
		assert.ok(reopened, 'the confirmation can be reopened');
		button(reopened as HTMLElement, 'Remove change')!.click();
		await flush(40);
		assert.deepEqual(removed, ['item-2'], 'only the chosen change is removed');
		assert.equal(document.activeElement?.textContent?.trim(), 'Changes in this schedule');
	} finally {
		cleanup();
	}
});

test('Escape does not close the review while a removal is in flight', async () => {
	let release: () => void = () => {};
	const gate = new Promise<void>((resolve) => {
		release = resolve;
	});
	const { dialog, cleanup } = await mountDialog({
		mode: 'edit',
		items: reviewItems,
		itemCount: reviewItems.length,
		onsubmit: async () => {},
		onremove: async () => {
			await gate;
		}
	});

	try {
		removeButton(dialog, 'installed.jar').click();
		await flush(20);
		const group = dialog.querySelector('[role="group"][aria-label="Remove Mod?"]');
		assert.ok(group);
		button(group as HTMLElement, 'Remove change')!.click();
		await flush(20);

		document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
		await flush(60);
		assert.ok(
			document.querySelector('[role="dialog"]'),
			'the dialog stays open while the removal owns the request'
		);

		release();
		await flush(80);
		assert.ok(document.querySelector('[role="dialog"]'), 'the settled review is still on screen');
	} finally {
		cleanup();
	}
});

test('a removal failure stays inline in the review dialog', async () => {
	const { dialog, cleanup } = await mountDialog({
		mode: 'edit',
		items: reviewItems,
		itemCount: reviewItems.length,
		onsubmit: async () => {},
		onremove: async () => {
			throw new Error('[failed_precondition] The scheduled batch changed since it was reviewed.');
		}
	});

	try {
		removeButton(dialog, 'config: motd (first)').click();
		await flush(20);
		const group = dialog.querySelector('[role="group"][aria-label="Remove Configuration?"]');
		assert.ok(group, 'the row asks before removing');
		button(group as HTMLElement, 'Remove change')!.click();
		await flush(40);

		const alert = dialog.querySelector('[role="alert"]');
		assert.ok(alert, 'the refusal is reported inline');
		assert.match(alert.textContent ?? '', /changed since it was reviewed/);
		assert.doesNotMatch(alert.textContent ?? '', /\[failed_precondition\]/);
		assert.equal(document.activeElement, alert, 'focus moves to the inline failure');
	} finally {
		cleanup();
	}
});

test('the last removal leaves an empty review with only a close action', async () => {
	let closed = 0;
	const { dialog, cleanup } = await mountDialog({
		mode: 'edit',
		items: [],
		itemCount: 0,
		onsubmit: async () => {},
		onclose: () => closed++
	});

	try {
		assert.match(dialog.textContent ?? '', /No scheduled changes remain/);
		assert.equal(dialog.querySelector('fieldset'), null, 'an empty batch has no window decision');
		assert.equal(button(dialog, 'Save schedule'), undefined);
		assert.ok(button(dialog, 'Close'), 'the empty review can be closed');
		button(dialog, 'Close')!.click();
		await flush(20);
		assert.equal(closed, 1);
	} finally {
		cleanup();
	}
});

test('whole-batch deletion keeps an inline confirmation and a single focus trap', async () => {
	let deleted = 0;
	const { dialog, cleanup } = await mountDialog({
		mode: 'edit',
		items: reviewItems,
		itemCount: reviewItems.length,
		onsubmit: async () => {},
		onremove: async () => {},
		onremovebatch: async () => {
			deleted += 1;
		}
	});

	try {
		button(dialog, 'Delete scheduled batch')!.click();
		await flush(20);
		assert.equal(document.querySelectorAll('[role="dialog"]').length, 1);
		const group = dialog.querySelector('[role="group"][aria-label="Delete the scheduled batch?"]');
		assert.ok(group, 'deleting the batch asks for confirmation');
		assert.match(group.textContent ?? '', /never apply/);
		assert.equal(
			document.activeElement?.textContent?.trim(),
			'Delete batch',
			'the batch confirmation focuses its danger action'
		);
		button(group as HTMLElement, 'Cancel')!.click();
		await flush(20);
		assert.equal(
			document.activeElement?.textContent?.trim(),
			'Delete scheduled batch',
			'cancel returns focus to the batch delete control'
		);

		button(dialog, 'Delete scheduled batch')!.click();
		await flush(20);
		const reopened = dialog.querySelector(
			'[role="group"][aria-label="Delete the scheduled batch?"]'
		);
		assert.ok(reopened, 'batch deletion can be reopened');
		button(reopened as HTMLElement, 'Delete batch')!.click();
		await flush(40);
		assert.equal(deleted, 1);
	} finally {
		cleanup();
	}
});

test('edit mode changes only the schedule window and keeps legacy batches read-only', async () => {
	const submitted: unknown[] = [];
	const edit = await mountDialog({
		mode: 'edit',
		items: reviewItems,
		itemCount: reviewItems.length,
		initial: { choice: 'next_restart', applyAtUnix: 0, idleMinutes: 0 },
		onsubmit: async (draft: unknown) => {
			submitted.push(draft);
		}
	});

	try {
		(edit.dialog.querySelector('input[type="radio"][value="idle"]') as HTMLInputElement).click();
		await flush(20);
		const idle = edit.dialog.querySelector('input[type="number"]') as HTMLInputElement;
		idle.value = '7';
		idle.dispatchEvent(new InputEvent('input', { bubbles: true, composed: true }));
		await flush(20);
		button(edit.dialog, 'Save schedule')!.click();
		await flush(40);
		assert.deepEqual(submitted, [{ choice: 'idle', applyAtUnix: 0, idleMinutes: 7 }]);
	} finally {
		edit.cleanup();
	}

	const legacy = await mountDialog({
		mode: 'edit',
		items: reviewItems,
		itemCount: reviewItems.length,
		legacy: true,
		onsubmit: async () => {}
	});
	try {
		assert.equal(legacy.dialog.querySelector('[role="radiogroup"]'), null);
		assert.equal(button(legacy.dialog, 'Save schedule'), undefined);
		assert.match(legacy.dialog.textContent ?? '', /legacy cron trigger/);
		assert.ok(button(legacy.dialog, 'Close without changing the window'));
		assert.ok(legacy.dialog.querySelector('[aria-label="Scheduled changes under review"]'));
	} finally {
		legacy.cleanup();
	}
});

test('Tab from the open consequences summary reaches the footer before wrapping', async () => {
	const { dialog, cleanup } = await mountDialog({
		mode: 'schedule',
		onsubmit: async () => {}
	});

	try {
		const summary = Array.from(dialog.querySelectorAll('summary')).find((candidate) =>
			candidate.textContent?.includes('What happens when this runs?')
		);
		assert.ok(summary, 'the scheduling consequences disclosure rendered');
		const details = summary.closest('details');
		assert.ok(details, 'the summary belongs to a native disclosure');
		details.open = true;
		await flush(20);

		const cancel = button(dialog, 'Cancel');
		const schedule = button(dialog, 'Schedule changes');
		const close = dialog.querySelector<HTMLButtonElement>('button[aria-label="Close modal"]');
		assert.ok(cancel, 'the footer Cancel action rendered');
		assert.ok(schedule, 'the footer scheduling action rendered');
		assert.ok(close, 'the header close control rendered');

		summary.focus();
		assert.equal(pressTab(dialog), false, 'Tab from the summary is left to native order');
		assert.equal(document.activeElement, cancel, 'forward Tab from the summary reaches Cancel');
		assert.equal(pressTab(dialog), false, 'Tab from Cancel is left to native order');
		assert.equal(
			document.activeElement,
			schedule,
			'forward Tab from Cancel reaches Schedule changes'
		);
		assert.equal(pressTab(dialog), true, 'forward Tab from the last action is trapped');
		assert.equal(document.activeElement, close, 'forward Tab wraps to the header close');

		assert.equal(pressTab(dialog, true), true, 'Shift+Tab from the first control is trapped');
		assert.equal(document.activeElement, schedule, 'Shift+Tab wraps to Schedule changes');
		assert.equal(pressTab(dialog, true), false, 'Shift+Tab from the last action is native');
		assert.equal(document.activeElement, cancel, 'Shift+Tab from Schedule changes reaches Cancel');
		assert.equal(pressTab(dialog, true), false, 'Shift+Tab from Cancel is native');
		assert.equal(
			document.activeElement,
			summary,
			'Shift+Tab from Cancel returns to the consequences summary'
		);
	} finally {
		cleanup();
	}
});

test('escape closes the review dialog and restores focus to its trigger', async () => {
	const trigger = document.createElement('button');
	trigger.textContent = 'Review schedule';
	document.body.appendChild(trigger);
	trigger.focus();

	const target = document.createElement('div');
	document.body.appendChild(target);
	const instance = mount(ScheduleChangesDialog as never, {
		target,
		props: {
			open: true,
			mode: 'edit',
			items: reviewItems,
			itemCount: reviewItems.length,
			onsubmit: async () => {}
		}
	});

	try {
		await flush(80);
		assert.ok(document.querySelector('[role="dialog"]'));
		document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
		await flush(80);
		assert.equal(document.querySelector('[role="dialog"]'), null);
		assert.equal(document.activeElement, trigger, 'focus returns to the visible card action');
	} finally {
		unmount(instance);
		target.remove();
		trigger.remove();
	}
});
