<!--
SPDX-License-Identifier: MPL-2.0
This Source Code Form is subject to the terms of the Mozilla Public
License, v. 2.0. If a copy of the MPL was not distributed with this
file, You can obtain one at https://mozilla.org/MPL/2.0/.
-->

<script lang="ts">
	import { tick } from 'svelte';
	import { CarbonButton, CarbonModal, CarbonTag } from '$lib/components/carbon';
	import { inlineRpcMessage } from '$lib/api/rpc-error';
	import {
		DEFAULT_IDLE_MINUTES,
		localDateTimeValue,
		unixFromLocalInput,
		utcDateTimeLabel,
		type ScheduleChoice,
		type ScheduleWindowDraft
	} from '$lib/features/servers/schedule-window';
	import { CalendarClock, Info, Loader2, Moon, RotateCcw, Trash2 } from '@lucide/svelte';

	interface ReviewItem {
		id: string;
		label: string;
		summary: string;
	}

	interface Props {
		open?: boolean;
		mode?: 'schedule' | 'edit';
		/** Number of existing items; copy names the reviewed batch for edits. */
		itemCount?: number;
		/** Edit-only reviewed rows. The dialog never edits values or adds rows. */
		items?: ReviewItem[];
		/** A legacy cron batch keeps its window; only review and removal apply. */
		legacy?: boolean;
		/**
		 * A new batch that contains a stop-only runtime field (Minecraft version,
		 * mod loader, loader pin, Docker image) starts at Next restart. The other
		 * windows stay available for configuration-only batches.
		 */
		nextRestartOnly?: boolean;
		/** Identity of the reviewed batch; a replacement re-seeds the window. */
		batchId?: string;
		/** Initial choice when editing an open batch. */
		initial?: ScheduleWindowDraft;
		/** Stable element to regain focus after success or cancel. */
		restoreFocusTo?: HTMLElement | null;
		onsubmit: (window: ScheduleWindowDraft) => Promise<void>;
		onremove?: (itemId: string) => Promise<void>;
		onremovebatch?: () => Promise<void>;
		onclose?: () => void;
	}

	let {
		open = $bindable(false),
		mode = 'schedule',
		itemCount = 0,
		items = [],
		legacy = false,
		nextRestartOnly = false,
		batchId = '',
		initial,
		restoreFocusTo = null,
		onsubmit,
		onremove,
		onremovebatch,
		onclose
	}: Props = $props();

	const prefix = $props.id();
	let choice = $state<ScheduleChoice>('next_restart');
	let applyAtLocal = $state('');
	let idleMinutes = $state(DEFAULT_IDLE_MINUTES);
	let submitting = $state(false);
	let removing = $state<string | null>(null);
	let pendingRemoveId = $state<string | null>(null);
	let confirmBatchDelete = $state(false);
	let errorMessage = $state('');
	let wasOpen = false;
	let lastBatchId = '';
	let reviewHeading = $state<HTMLElement | null>(null);
	let reviewSection = $state<HTMLElement | null>(null);
	let confirmRegion = $state<HTMLElement | null>(null);
	let emptyNotice = $state<HTMLElement | null>(null);
	let errorAlert = $state<HTMLElement | null>(null);
	/** Which review control opened the inline confirmation, for focus restore. */
	let pendingFocusKind = $state<'item' | 'batch' | null>(null);

	let isEdit = $derived(mode === 'edit');
	let count = $derived(itemCount > 0 ? itemCount : items.length);
	let reviewEmpty = $derived(isEdit && count === 0);
	let busy = $derived(submitting || removing !== null);

	function reset() {
		seedWindow();
		errorMessage = '';
		submitting = false;
		removing = null;
		pendingRemoveId = null;
		confirmBatchDelete = false;
		pendingFocusKind = null;
	}

	function seedWindow() {
		const next = initial;
		choice = nextRestartOnly ? 'next_restart' : (next?.choice ?? 'next_restart');
		applyAtLocal = next?.choice === 'at_time' ? localDateTimeValue(next.applyAtUnix) : '';
		idleMinutes =
			next?.choice === 'idle' && next.idleMinutes > 0 ? next.idleMinutes : DEFAULT_IDLE_MINUTES;
	}

	$effect(() => {
		if (open && !wasOpen) {
			reset();
			lastBatchId = batchId;
		} else if (open && batchId !== lastBatchId) {
			// A stale removal can reveal a replacement batch while this dialog is
			// open. The rows already come from the new read; re-seed the window too
			// so the editor never presents the discarded batch's window as current.
			lastBatchId = batchId;
			seedWindow();
			errorMessage = '';
			pendingRemoveId = null;
			confirmBatchDelete = false;
			pendingFocusKind = null;
		} else if (!open) {
			lastBatchId = batchId;
		}
		wasOpen = open;
	});

	// A runtime batch can only start on Next restart. If the section's pending
	// schedule grows a runtime field while this editor is open, snap the chosen
	// window back instead of submitting an incompatible one.
	$effect(() => {
		if (nextRestartOnly && choice !== 'next_restart') choice = 'next_restart';
	});

	let applyAtUnix = $derived(unixFromLocalInput(applyAtLocal));
	let draft = $derived<ScheduleWindowDraft>({
		choice: nextRestartOnly ? 'next_restart' : choice,
		applyAtUnix: !nextRestartOnly && choice === 'at_time' ? applyAtUnix : 0,
		idleMinutes:
			!nextRestartOnly && choice === 'idle' ? Math.max(1, Math.floor(idleMinutes || 1)) : 0
	});

	function close() {
		if (busy) return;
		open = false;
		onclose?.();
	}

	async function focusError() {
		await tick();
		errorAlert?.focus();
	}

	async function focusAfterRemoval() {
		await tick();
		if (count === 0) emptyNotice?.focus();
		else reviewHeading?.focus();
	}

	async function focusConfirmationDanger() {
		await tick();
		// The danger action is the first control in either inline confirmation.
		confirmRegion?.querySelector<HTMLButtonElement>('button')?.focus();
	}

	async function askRemove(itemId: string) {
		if (busy) return;
		errorMessage = '';
		confirmBatchDelete = false;
		pendingRemoveId = itemId;
		pendingFocusKind = 'item';
		await focusConfirmationDanger();
	}

	async function askDeleteBatch() {
		if (busy) return;
		errorMessage = '';
		pendingRemoveId = null;
		confirmBatchDelete = true;
		pendingFocusKind = 'batch';
		await focusConfirmationDanger();
	}

	/**
	 * Cancelling replaces the confirmation with the original control. Re-query
	 * that control after the branch change and return focus to it rather than
	 * letting focus fall to the modal's first control. A replacement batch can
	 * remove the original control, so fall back to the review heading.
	 */
	async function cancelConfirmation() {
		const kind = pendingFocusKind;
		const itemId = pendingRemoveId;
		pendingRemoveId = null;
		confirmBatchDelete = false;
		pendingFocusKind = null;
		await tick();
		if (kind === 'batch') {
			const deleteControl = reviewSection?.querySelector<HTMLButtonElement>('[data-delete-batch]');
			if (deleteControl) deleteControl.focus();
			else await focusAfterRemoval();
			return;
		}
		if (kind !== 'item' || !itemId) return;
		const control = Array.from(
			reviewSection?.querySelectorAll<HTMLButtonElement>('[data-remove-id]') ?? []
		).find((candidate) => candidate.dataset.removeId === itemId);
		if (control) control.focus();
		else await focusAfterRemoval();
	}

	async function performRemove(itemId: string, wholeBatch = false) {
		if (busy) return;
		const callback = wholeBatch ? onremovebatch : onremove;
		if (!callback) return;
		removing = wholeBatch ? '__batch__' : itemId;
		errorMessage = '';
		try {
			await callback(itemId);
			pendingRemoveId = null;
			confirmBatchDelete = false;
			pendingFocusKind = null;
			await focusAfterRemoval();
		} catch (error) {
			errorMessage = inlineRpcMessage(
				error,
				wholeBatch
					? 'The scheduled batch could not be deleted.'
					: 'The change could not be removed.'
			);
			// A stale refusal can reveal a replacement batch. Close the old
			// confirmation so the operator must review that replacement before
			// asking to remove it.
			pendingRemoveId = null;
			confirmBatchDelete = false;
			pendingFocusKind = null;
			await focusError();
		} finally {
			removing = null;
		}
	}

	async function submit() {
		if (busy) return;
		errorMessage = '';
		if (choice === 'at_time') {
			if (!applyAtLocal || applyAtUnix === 0) {
				errorMessage = 'Choose the local date and time for this schedule.';
				await focusError();
				return;
			}
			if (applyAtUnix <= Math.floor(Date.now() / 1000)) {
				errorMessage = 'Choose a time in the future. A past time would publish immediately.';
				await focusError();
				return;
			}
		}
		if (choice === 'idle' && (!Number.isFinite(idleMinutes) || idleMinutes < 1)) {
			errorMessage = 'Idle minutes must be at least 1.';
			await focusError();
			return;
		}
		submitting = true;
		try {
			await onsubmit(draft);
			open = false;
		} catch (error) {
			errorMessage = inlineRpcMessage(error, 'The schedule could not be saved.');
			await focusError();
		} finally {
			submitting = false;
		}
	}

	let title = $derived(
		isEdit ? 'Review schedule' : nextRestartOnly ? 'Schedule for next restart' : 'Schedule changes'
	);
	let description = $derived.by(() => {
		if (reviewEmpty) return 'No staged changes remain. The live server was not changed.';
		const changes = count === 1 ? 'staged change' : `${count} staged changes`;
		if (isEdit && legacy)
			return `Review the ${changes} or delete them. This batch uses a legacy cron trigger, so its window cannot be changed here.`;
		if (isEdit && nextRestartOnly)
			return `Review the ${changes} or remove any you no longer want. This batch contains server changes that apply only with the next restart, so its window stays there.`;
		if (isEdit)
			return `Review the ${changes}, remove any you no longer want, or change when they apply.`;
		if (nextRestartOnly)
			return 'These server changes wait for the next restart. Nothing is written to the live server yet.';
		return 'Choose when the unsaved configuration changes apply. Nothing is written to the live server yet.';
	});
</script>

<CarbonModal
	bind:open
	{title}
	{description}
	size="lg"
	{restoreFocusTo}
	onclose={close}
	beforeClose={() => !busy}
>
	<div class="schedule-dialog">
		{#if isEdit}
			<section
				bind:this={reviewSection}
				class="schedule-review"
				aria-labelledby={`${prefix}-review`}
			>
				<div class="review-head">
					<h4 id={`${prefix}-review`} bind:this={reviewHeading} tabindex="-1" class="review-title">
						Changes in this schedule
					</h4>
					<CarbonTag type="blue" size="sm">
						{count}
						{count === 1 ? 'change' : 'changes'}
					</CarbonTag>
				</div>

				{#if reviewEmpty}
					<p
						class="review-empty"
						bind:this={emptyNotice}
						tabindex="-1"
						data-testid="schedule-review-empty"
					>
						No scheduled changes remain. The live server was not changed.
					</p>
				{:else}
					<ul class="review-list" aria-label="Scheduled changes under review">
						{#each items as item (item.id)}
							<li class="review-row">
								<div class="review-copy">
									<span class="review-label">{item.label}</span>
									<p class="review-summary">{item.summary}</p>
								</div>

								{#if removing === item.id}
									<span class="review-working" role="status">
										<Loader2 class="h-3.5 w-3.5 animate-spin" aria-hidden="true" />
										Removing…
									</span>
								{:else if pendingRemoveId === item.id}
									<div
										bind:this={confirmRegion}
										class="review-confirm"
										role="group"
										aria-label={`Remove ${item.label}?`}
									>
										<p>
											Remove this change? It is removed from the batch and will never apply. The
											live server is not touched.
										</p>
										<div class="review-confirm-actions">
											<CarbonButton
												kind="danger"
												size="sm"
												onclick={() => void performRemove(item.id)}
												disabled={busy}
											>
												Remove change
											</CarbonButton>
											<CarbonButton
												kind="secondary"
												size="sm"
												onclick={() => void cancelConfirmation()}
												disabled={busy}
											>
												Cancel
											</CarbonButton>
										</div>
									</div>
								{:else}
									<CarbonButton
										kind="ghost"
										size="sm"
										iconOnly
										class="review-remove"
										onclick={() => void askRemove(item.id)}
										disabled={busy}
										data-remove-id={item.id}
										aria-label={`Remove scheduled change: ${item.summary}`}
										title="Remove scheduled change"
									>
										<Trash2 class="h-3.5 w-3.5" aria-hidden="true" />
									</CarbonButton>
								{/if}
							</li>
						{/each}
					</ul>

					{#if confirmBatchDelete}
						<div
							bind:this={confirmRegion}
							class="review-batch-confirm"
							role="group"
							aria-label="Delete the scheduled batch?"
						>
							<p>
								Delete every staged change in this batch? They will never apply. The live server,
								files, and configuration are not touched.
							</p>
							<div class="review-confirm-actions">
								<CarbonButton
									kind="danger"
									size="sm"
									onclick={() => void performRemove('', true)}
									disabled={busy}
								>
									Delete batch
								</CarbonButton>
								<CarbonButton
									kind="secondary"
									size="sm"
									onclick={() => void cancelConfirmation()}
									disabled={busy}
								>
									Cancel
								</CarbonButton>
							</div>
						</div>
					{:else}
						<CarbonButton
							kind="ghost"
							size="sm"
							class="review-delete-batch"
							onclick={() => void askDeleteBatch()}
							disabled={busy}
							data-delete-batch="true"
						>
							<Trash2 class="h-3.5 w-3.5" aria-hidden="true" />
							Delete scheduled batch
						</CarbonButton>
					{/if}
				{/if}
			</section>
		{/if}

		{#if errorMessage}
			<p
				class="schedule-error"
				role="alert"
				tabindex="-1"
				bind:this={errorAlert}
				data-testid="schedule-dialog-error"
			>
				{errorMessage}
			</p>
		{/if}

		{#if legacy && !reviewEmpty}
			<div class="schedule-legacy" role="note">
				This batch was recorded with an independent legacy cron trigger. Review or delete it before
				changing the window or adding unsaved changes.
			</div>
		{:else if !reviewEmpty}
			<form
				onsubmit={(event) => {
					event.preventDefault();
					void submit();
				}}
			>
				<fieldset>
					<legend>When should these changes apply?</legend>
					<div class="schedule-choices" role="radiogroup" aria-label="Apply window">
						<label class:selected={choice === 'next_restart'}>
							<input
								type="radio"
								name={`${prefix}-window`}
								value="next_restart"
								bind:group={choice}
							/>
							<span class="choice-icon" aria-hidden="true"><RotateCcw size={16} /></span>
							<span class="choice-copy">
								<strong>Next restart</strong>
								<span>The batch waits for the next start or restart.</span>
							</span>
						</label>
						{#if !nextRestartOnly}
							<label class:selected={choice === 'idle'}>
								<input type="radio" name={`${prefix}-window`} value="idle" bind:group={choice} />
								<span class="choice-icon" aria-hidden="true"><Moon size={16} /></span>
								<span class="choice-copy">
									<strong>When empty</strong>
									<span>Wait until nobody has been online for a while.</span>
								</span>
							</label>
							<label class:selected={choice === 'at_time'}>
								<input type="radio" name={`${prefix}-window`} value="at_time" bind:group={choice} />
								<span class="choice-icon" aria-hidden="true"><CalendarClock size={16} /></span>
								<span class="choice-copy">
									<strong>Pick a time</strong>
									<span>Publish once at a local date and time.</span>
								</span>
							</label>
						{/if}
					</div>
					{#if nextRestartOnly}
						<p class="field-help" role="note" data-testid="runtime-window-note">
							Scheduled server changes are applied by the restart that commits this batch. Timed and
							idle windows stay available for configuration-only batches.
						</p>
					{/if}
				</fieldset>

				{#if choice === 'at_time'}
					<label class="schedule-field" for={`${prefix}-apply-at`}>
						<span>Local date and time</span>
						<input
							id={`${prefix}-apply-at`}
							type="datetime-local"
							placeholder="Choose a time"
							bind:value={applyAtLocal}
							required
						/>
						<span class="field-help">
							Saved as UTC{applyAtUnix ? ` · ${utcDateTimeLabel(applyAtUnix)}` : ''}. The panel's
							timezone is used for this picker.
						</span>
					</label>
				{:else if choice === 'idle'}
					<label class="schedule-field" for={`${prefix}-idle`}>
						<span>Minutes with nobody online</span>
						<input
							id={`${prefix}-idle`}
							type="number"
							min="1"
							step="1"
							bind:value={idleMinutes}
							required
						/>
						<span class="field-help">A player joining resets the wait.</span>
					</label>
				{/if}

				<details class="schedule-consequences">
					<summary><Info size={14} aria-hidden="true" /> What happens when this runs?</summary>
					<p>
						Staging leaves the live configuration, files, and server state unchanged. At the window,
						a running server saves and restarts once. A stopped or deep-sleeping server stays
						stopped. If publishing fails, the previous configuration and files are restored and the
						batch stays staged for review.
					</p>
					{#if choice === 'idle'}
						<p>The idle clock starts after the last player leaves and is cleared by a join.</p>
					{:else if choice === 'at_time'}
						<p>
							If the panel is down at the chosen time, the batch publishes at the next scheduler
							tick after startup.
						</p>
					{:else}
						<p>
							The next start or restart commits this batch, including a scheduled or panel-boot
							start. It stays staged until then.
						</p>
					{/if}
				</details>
			</form>
		{/if}
	</div>

	{#snippet footer()}
		<div class="dialog-footer">
			{#if reviewEmpty || legacy}
				<CarbonButton kind="secondary" size="lg" class="flex-1" onclick={close} disabled={busy}>
					{reviewEmpty ? 'Close' : 'Close without changing the window'}
				</CarbonButton>
			{:else}
				<CarbonButton kind="secondary" size="lg" class="flex-1" onclick={close} disabled={busy}>
					Cancel
				</CarbonButton>
				<CarbonButton
					kind="primary"
					size="lg"
					class="flex-1"
					onclick={() => void submit()}
					disabled={busy}
				>
					{#if submitting}
						<Loader2 class="mr-1.5 h-4 w-4 animate-spin" aria-hidden="true" />
					{/if}
					{isEdit
						? 'Save schedule'
						: nextRestartOnly
							? 'Schedule for next restart'
							: 'Schedule changes'}
				</CarbonButton>
			{/if}
		</div>
	{/snippet}
</CarbonModal>

<style>
	.schedule-dialog {
		display: grid;
		gap: 18px;
		min-width: 0;
	}
	.schedule-review {
		display: grid;
		gap: 10px;
		min-width: 0;
		padding-bottom: 16px;
		border-bottom: 1px solid var(--border);
	}
	.review-head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
	}
	.review-title {
		margin: 0;
		font-size: 0.8125rem;
		font-weight: 600;
		color: var(--foreground);
	}
	.review-list {
		display: grid;
		gap: 6px;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.review-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 10px;
		min-width: 0;
		padding: 10px 12px;
		border: 1px solid var(--border);
		background: var(--background);
	}
	.review-copy {
		flex: 1 1 12rem;
		min-width: 0;
	}
	.review-label {
		font: 9px/1.5 var(--carbon-font-mono);
		letter-spacing: 0.02em;
		text-transform: uppercase;
		color: var(--muted-foreground);
	}
	.review-summary {
		margin: 2px 0 0;
		font-size: 0.8125rem;
		line-height: 1.5;
		color: var(--foreground);
		overflow-wrap: anywhere;
	}
	:global(.review-remove) {
		margin-left: auto;
		color: var(--destructive-text);
	}
	.review-working {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		margin-left: auto;
		font-size: 0.75rem;
		color: var(--muted-foreground);
	}
	.review-confirm,
	.review-batch-confirm {
		flex: 1 1 100%;
		padding: 10px 12px;
		border-left: 2px solid var(--destructive);
		background: var(--destructive-muted, var(--card));
		color: var(--destructive-text);
		font-size: 0.75rem;
		line-height: 1.55;
	}
	.review-confirm p,
	.review-batch-confirm p {
		margin: 0;
		overflow-wrap: anywhere;
	}
	.review-confirm-actions {
		display: flex;
		flex-wrap: wrap;
		gap: 8px;
		margin-top: 8px;
	}
	:global(.review-delete-batch) {
		justify-self: start;
		color: var(--destructive-text);
	}
	.review-empty {
		margin: 0;
		padding: 12px;
		border: 1px solid var(--border);
		background: var(--card);
		color: var(--muted-foreground);
		font-size: 0.8125rem;
		line-height: 1.55;
	}
	.review-title:focus,
	.review-empty:focus,
	.schedule-error:focus {
		outline: 2px solid var(--ring);
		outline-offset: 2px;
	}
	.schedule-legacy {
		padding: 12px;
		border-left: 2px solid var(--accent-text);
		background: var(--card);
		font-size: 0.8125rem;
		line-height: 1.55;
		color: var(--muted-foreground);
	}
	form {
		display: grid;
		gap: 18px;
	}
	fieldset {
		margin: 0;
		padding: 0;
		border: 0;
		min-width: 0;
	}
	legend {
		padding: 0;
		margin-bottom: 10px;
		font-size: 0.8125rem;
		font-weight: 600;
		color: var(--foreground);
	}
	.schedule-choices {
		display: grid;
		gap: 6px;
	}
	.schedule-choices label {
		position: relative;
		display: grid;
		grid-template-columns: auto minmax(0, 1fr);
		align-items: start;
		gap: 10px;
		padding: 12px;
		cursor: pointer;
		border: 1px solid var(--border);
		background: var(--background);
		color: var(--muted-foreground);
	}
	.schedule-choices label.selected {
		border-color: var(--accent-text);
		box-shadow: inset 3px 0 var(--accent-text);
		background: var(--card);
		color: var(--foreground);
	}
	.schedule-choices input {
		position: absolute;
		width: 1px;
		height: 1px;
		opacity: 0;
	}
	.schedule-choices label:has(input:focus-visible) {
		outline: 2px solid var(--ring);
		outline-offset: 2px;
	}
	.choice-icon {
		display: grid;
		place-items: center;
		width: 28px;
		height: 28px;
		background: var(--field-surface);
		color: var(--accent-text);
	}
	.choice-copy {
		display: grid;
		gap: 2px;
		min-width: 0;
	}
	.choice-copy strong {
		font-size: 0.875rem;
		font-weight: 500;
	}
	.choice-copy span {
		font-size: 0.75rem;
		line-height: 1.5;
		overflow-wrap: anywhere;
	}
	.schedule-field {
		display: grid;
		gap: 6px;
		font-size: 0.8125rem;
		color: var(--foreground);
	}
	.schedule-field input {
		width: 100%;
		min-width: 0;
		height: var(--carbon-control-md);
		padding: 0 10px;
		border-radius: 0;
		background: var(--field-surface);
		color: var(--foreground);
		color-scheme: inherit;
	}
	.schedule-field input[type='number'] {
		max-width: 10rem;
	}
	.field-help {
		font-size: 0.75rem;
		line-height: 1.5;
		color: var(--muted-foreground);
	}
	.schedule-consequences {
		font-size: 0.75rem;
		line-height: 1.6;
		color: var(--muted-foreground);
	}
	.schedule-consequences summary {
		display: flex;
		align-items: center;
		gap: 6px;
		cursor: pointer;
		color: var(--foreground);
	}
	.schedule-consequences p {
		margin: 8px 0 0;
	}
	.schedule-error {
		margin: 0;
		padding: 10px 12px;
		border-left: 2px solid var(--destructive);
		background: var(--destructive-muted, var(--card));
		color: var(--destructive-text);
		font-size: 0.8125rem;
		overflow-wrap: anywhere;
	}
	.dialog-footer {
		display: flex;
		flex-wrap: wrap;
		gap: 8px;
		padding: 12px;
	}
	@media (max-width: 30rem) {
		.schedule-choices label {
			padding: 10px;
		}
		.dialog-footer :global(button) {
			flex: 1 1 100%;
		}
	}
</style>
