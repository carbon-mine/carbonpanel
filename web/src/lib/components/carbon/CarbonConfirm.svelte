<!--
SPDX-License-Identifier: MPL-2.0
This Source Code Form is subject to the terms of the Mozilla Public
License, v. 2.0. If a copy of the MPL was not distributed with this
file, You can obtain one at https://mozilla.org/MPL/2.0/.
-->

<script lang="ts">
	import type { Snippet } from 'svelte';
	import CarbonModal from './CarbonModal.svelte';
	import CarbonButton from './CarbonButton.svelte';
	import { AlertTriangle } from '@lucide/svelte';

	interface Props {
		open?: boolean;
		title?: string;
		message?: string;
		details?: Snippet;
		confirmLabel?: string;
		cancelLabel?: string;
		danger?: boolean;
		confirming?: boolean;
		/** Stable element to regain focus after confirm or cancel. */
		restoreFocusTo?: HTMLElement | null;
		onconfirm?: () => void | Promise<void>;
		onclose?: () => void;
	}

	let {
		open = $bindable(false),
		title = 'Are you sure?',
		message = '',
		details,
		confirmLabel = 'Confirm',
		cancelLabel = 'Cancel',
		danger = false,
		confirming = false,
		restoreFocusTo = null,
		onconfirm,
		onclose
	}: Props = $props();

	async function handleConfirm() {
		await onconfirm?.();
		open = false;
	}
</script>

<CarbonModal
	bind:open
	{title}
	description={message}
	hasFooter={false}
	size="sm"
	{restoreFocusTo}
	{onclose}
>
	{#if details}
		<div
			class="rounded-none border border-border bg-background p-3 font-mono text-xs text-muted-foreground"
		>
			{@render details()}
		</div>
	{/if}
	<div class="flex items-center gap-2">
		{#if danger}
			<AlertTriangle class="h-4 w-4 shrink-0 text-destructive-text" strokeWidth={1.5} />
		{/if}
		<div class="flex flex-1 justify-end gap-2">
			<CarbonButton
				kind="secondary"
				size="md"
				class="justify-center rounded-none"
				onclick={() => (open = false)}
				disabled={confirming}
			>
				{cancelLabel}
			</CarbonButton>
			<CarbonButton
				kind={danger ? 'danger' : 'primary'}
				size="md"
				class="justify-center rounded-none"
				onclick={handleConfirm}
				disabled={confirming}
				loading={confirming}
			>
				{confirming ? 'Working…' : confirmLabel}
			</CarbonButton>
		</div>
	</div>
</CarbonModal>
