<!--
SPDX-License-Identifier: MPL-2.0
This Source Code Form is subject to the terms of the Mozilla Public
License, v. 2.0. If a copy of the MPL was not distributed with this
file, You can obtain one at https://mozilla.org/MPL/2.0/.
-->

<script lang="ts">
	import { CarbonButton, CarbonSpinner } from '$lib/components/carbon';
	import ServerTabPanel from '$lib/components/server-ui/ServerTabPanel.svelte';
	import { Card, CardContent } from '$lib/components/ui/card';
	import { Badge } from '$lib/components/ui/badge';
	import { Download, Trash2, Loader2, Package, RefreshCw, Upload } from '@lucide/svelte';
	import { get } from 'svelte/store';
	import { toast } from 'svelte-sonner';
	import { Code, ConnectError } from '@connectrpc/connect';
	import type { Server } from '$lib/proto/carbonpanel/v1/common_pb';
	import { rpcClient, wasRpcErrorToasted } from '$lib/api/rpc-client';
	import {
		loadScheduledBatch,
		refreshScheduledBatch,
		scheduledBatch
	} from '$lib/stores/scheduled-batch';
	import { uploadFile } from '$lib/utils/chunked-upload';
	import DatapackBrowserDialog from '$lib/components/datapack-browser-dialog.svelte';

	interface Props {
		server: Server;
	}

	let { server }: Props = $props();

	let datapacks = $state<
		Array<{
			fileName: string;
			displayName: string;
			size: number;
			packFormat: string;
			formatWarning: string;
		}>
	>([]);
	let loading = $state(false);
	let error = $state('');
	let browseOpen = $state(false);
	let deleting = $state<Record<string, boolean>>({});
	let fileInput = $state<HTMLInputElement | null>(null);
	let uploading = $state(false);
	let uploadPercent = $state(0);
	let installTiming = $state<'now' | 'scheduled'>('now');
	const timingGroup = $props.id();

	/**
	 * Datapack staging shares the one scheduled-batch read with the rest of the
	 * server view. Its loading/error/legacy-cron state decides whether the
	 * staged choice can be offered; "Install now" stays independent.
	 */
	let batch = $derived($scheduledBatch);
	let batchBelongs = $derived(batch.serverId === server.id);
	let batchLoaded = $derived(batchBelongs && batch.loaded);
	let batchLoading = $derived(batchBelongs && batch.loading);
	let batchError = $derived(batchLoaded && !!batch.error);
	let batchLegacy = $derived(batchLoaded && batch.legacyCron);
	let stageEligible = $derived(batchLoaded && !batchLoading && !batchError && !batchLegacy);
	let stageAvailable = $derived(stageEligible && !uploading);
	let uploadBlocked = $derived(installTiming === 'scheduled' && !stageEligible);
	let stageBlockedReason = $derived.by(() => {
		if (batch.serverId === server.id && batch.loaded && batch.loading) {
			return 'Reading the scheduled batch…';
		}
		if (batchError) return `Could not read the scheduled batch. ${batch.error}`;
		if (batchLegacy) {
			return 'The open batch uses a legacy cron trigger. Apply or delete it before staging a datapack.';
		}
		if (!batchLoaded) return 'Reading the scheduled batch…';
		return '';
	});

	/**
	 * The datapack RPC already owns staging: stage=true writes the archive under
	 * .carbon-panel/staged and joins the server's one update batch. This tab only
	 * chooses that flag, carries the reviewed batch identity, and refreshes the
	 * shared read; it never copies the archive or replays an install.
	 */
	async function refreshStagedBatch(serverId: string) {
		await refreshScheduledBatch(serverId).catch(() => {});
	}

	/**
	 * Snapshot the reviewed batch identity for a staged RPC. The backend fence
	 * refuses an empty id when a batch appeared, or an id/revision that changed,
	 * so a repeated stage cannot silently join an unreviewed batch.
	 */
	function reviewedStage(serverId: string) {
		const reviewed = get(scheduledBatch);
		if (reviewed.serverId !== serverId || !reviewed.loaded || reviewed.loading) {
			throw new Error('Wait for the scheduled changes to finish loading.');
		}
		if (reviewed.error) {
			throw new Error('Retry the scheduled changes read before staging a datapack.');
		}
		if (reviewed.legacyCron) {
			throw new Error(
				'The open batch uses a legacy cron trigger. Apply or delete it before staging a datapack.'
			);
		}
		return {
			expectedBatchId: reviewed.batchId,
			expectedBatchRevision: BigInt(reviewed.revision)
		};
	}

	/**
	 * A same-server refresh clears eligibility while the shared read is loading.
	 * That is not a definitive loss, so keep the operator's staged choice
	 * instead of silently switching them to the live path. Reset only after a
	 * settled read proves the batch cannot take the stage (read error or legacy
	 * cron), or after the backend actually refused a staged attempt.
	 */
	$effect(() => {
		if (
			!uploading &&
			batchLoaded &&
			!batchLoading &&
			!stageEligible &&
			installTiming === 'scheduled'
		) {
			installTiming = 'now';
		}
	});

	function isStagedRefusal(error: unknown): boolean {
		return error instanceof ConnectError && error.code === Code.FailedPrecondition;
	}

	async function handleUpload(event: Event) {
		const input = event.target as HTMLInputElement;
		const file = input.files?.[0];
		input.value = ''; // allow re-selecting the same file
		if (!file) return;

		if (!file.name.toLowerCase().endsWith('.zip')) {
			toast.error('Datapacks must be .zip archives containing pack.mcmeta');
			return;
		}

		const targetServerId = server.id;
		const timing = installTiming;
		let review: ReturnType<typeof reviewedStage> | null = null;
		if (timing === 'scheduled') {
			try {
				review = reviewedStage(targetServerId);
			} catch (e) {
				toast.error(e instanceof Error ? e.message : 'Could not stage the datapack.');
				return;
			}
		}
		uploading = true;
		uploadPercent = 0;
		try {
			const { sessionId } = await uploadFile(file, {
				onProgress: (p) => (uploadPercent = Math.round(p.percentComplete))
			});
			await rpcClient.datapack.uploadDatapack({
				serverId: targetServerId,
				uploadSessionId: sessionId,
				fileName: file.name,
				stage: timing === 'scheduled',
				expectedBatchId: review?.expectedBatchId ?? '',
				expectedBatchRevision: review?.expectedBatchRevision ?? 0n
			});
			if (timing === 'scheduled') {
				await refreshStagedBatch(targetServerId);
				toast.success(
					`Staged datapack ${file.name}. Find it in the Scheduled update card above the tabs.`
				);
			} else {
				toast.success(`Uploaded datapack ${file.name}`);
			}
			await load();
		} catch (e) {
			if (!wasRpcErrorToasted(e)) {
				toast.error(e instanceof Error ? e.message : 'Upload failed');
			}
			if (timing === 'scheduled') {
				// A refusal invalidates the reviewed identity; restore the batch
				// view and fall back to the live choice before a retry. A
				// transient transport failure keeps the staged selection.
				if (isStagedRefusal(e)) installTiming = 'now';
				await refreshStagedBatch(targetServerId);
			}
		} finally {
			uploading = false;
		}
	}

	async function load() {
		loading = true;
		error = '';
		try {
			const res = await rpcClient.datapack.listDatapacks({ serverId: server.id });
			datapacks = (res.datapacks ?? []).map((d) => ({
				fileName: d.fileName,
				displayName: d.displayName,
				size: Number(d.size),
				packFormat: d.packFormat ?? '',
				formatWarning: d.formatWarning ?? ''
			}));
		} catch (e) {
			error = e instanceof Error ? e.message : 'Failed to load datapacks';
		} finally {
			loading = false;
		}
	}

	async function remove(fileName: string) {
		deleting = { ...deleting, [fileName]: true };
		try {
			await rpcClient.datapack.deleteDatapack({ serverId: server.id, fileName });
			toast.success(`Removed ${fileName}`);
			await load();
		} catch (e) {
			if (!wasRpcErrorToasted(e)) {
				toast.error(e instanceof Error ? e.message : 'Delete failed');
			}
		} finally {
			deleting = { ...deleting, [fileName]: false };
		}
	}

	$effect(() => {
		if (server.id) {
			load();
			void loadScheduledBatch(server.id);
		}
	});
</script>

<ServerTabPanel
	title="Datapacks"
	description="Datapacks in the world's datapacks/ folder. They run on vanilla servers without a mod loader."
>
	{#snippet actions()}
		<input
			bind:this={fileInput}
			type="file"
			accept=".zip,application/zip"
			class="hidden"
			onchange={handleUpload}
		/>
		<CarbonButton kind="ghost" size="sm" iconOnly onclick={load} aria-label="Refresh datapacks">
			<RefreshCw class="h-4 w-4" />
		</CarbonButton>
		<CarbonButton
			kind="secondary"
			size="sm"
			data-testid="datapack-upload"
			disabled={uploading || uploadBlocked}
			onclick={() => fileInput?.click()}
		>
			{#if uploading}<Loader2 class="h-4 w-4 animate-spin" /> Uploading… {uploadPercent}%{:else}<Upload
					class="h-4 w-4"
				/> Upload Datapack{/if}
		</CarbonButton>
		<CarbonButton kind="primary" size="sm" onclick={() => (browseOpen = true)}>
			<Download class="h-4 w-4" /> Browse Datapacks
		</CarbonButton>
	{/snippet}
	<div class="min-h-0 flex-1 overflow-auto p-4">
		<fieldset class="install-timing" data-testid="datapack-install-timing">
			<legend>When should this datapack install?</legend>
			<div class="timing-options">
				<label class:selected={installTiming === 'now'} class:disabled={uploading}>
					<input
						type="radio"
						name={timingGroup}
						value="now"
						bind:group={installTiming}
						disabled={uploading}
					/>
					<span class="timing-copy">
						<strong>Install now</strong>
						<span>Writes into the live world datapacks folder immediately.</span>
					</span>
				</label>
				<label class:selected={installTiming === 'scheduled'} class:disabled={!stageAvailable}>
					<input
						type="radio"
						name={timingGroup}
						value="scheduled"
						bind:group={installTiming}
						disabled={!stageAvailable}
					/>
					<span class="timing-copy">
						<strong>Stage in the scheduled batch</strong>
						<span>
							Adds this one datapack on the batch's existing window (next restart by default). The
							live world is not changed.
						</span>
					</span>
				</label>
			</div>
			{#if stageBlockedReason}
				<div
					class="timing-status"
					data-testid="datapack-stage-status"
					role={batchError ? 'alert' : 'status'}
				>
					<p>
						{stageBlockedReason}
						<span>Install now is still available; only staging is paused.</span>
					</p>
					{#if batchError}
						<CarbonButton
							kind="secondary"
							size="sm"
							onclick={() => void loadScheduledBatch(server.id)}
						>
							Retry
						</CarbonButton>
					{/if}
				</div>
			{:else if installTiming === 'scheduled'}
				<p class="timing-hint" data-testid="datapack-stage-hint">
					Staged datapacks wait for the batch's apply window and appear in the Scheduled update card
					above the tabs.
				</p>
			{/if}
		</fieldset>

		{#if error}
			<p class="border border-destructive/40 bg-destructive/10 p-3 text-sm text-destructive-text">
				{error}
			</p>
		{/if}

		{#if loading}
			<div class="flex items-center justify-center py-8">
				<CarbonSpinner size="md" label="Loading" description="Loading datapacks…" />
			</div>
		{:else if datapacks.length === 0}
			<Card class="border-border bg-card">
				<CardContent class="flex flex-col items-center gap-2 py-10 text-center">
					<Package class="h-8 w-8 text-muted-foreground" />
					<p class="text-sm text-muted-foreground">No datapacks installed</p>
					<CarbonButton
						onclick={() => (browseOpen = true)}
						class="rounded-none bg-primary text-white"
					>
						Browse Datapacks
					</CarbonButton>
				</CardContent>
			</Card>
		{:else}
			<div class="space-y-2">
				{#each datapacks as d (d.fileName)}
					<Card class="border-border bg-card">
						<CardContent class="flex flex-wrap items-center gap-x-3 gap-y-2 p-3">
							<div class="flex min-w-0 flex-1 items-start gap-3">
								<Package class="mt-0.5 h-5 w-5 shrink-0 text-primary" />
								<div class="min-w-0 flex-1 space-y-0.5">
									<p class="font-medium break-words text-foreground" title={d.displayName}>
										{d.displayName}
									</p>
									<p class="text-xs break-words text-muted-foreground" title={d.fileName}>
										{d.fileName}
									</p>
									{#if d.packFormat}
										<p class="text-xs break-words text-muted-foreground">
											pack format {d.packFormat}
										</p>
									{/if}
									{#if d.formatWarning}
										<p class="text-xs break-words text-destructive-text">{d.formatWarning}</p>
									{/if}
								</div>
							</div>
							<div
								class="flex w-full shrink-0 items-center justify-between gap-3 pl-8 sm:w-auto sm:justify-end sm:pl-0"
							>
								<Badge class="border-border bg-muted whitespace-nowrap text-foreground">
									{(d.size / 1024).toFixed(1)} KB
								</Badge>
								<CarbonButton
									kind="ghost"
									onclick={() => remove(d.fileName)}
									disabled={deleting[d.fileName]}
									class="shrink-0 rounded-none text-destructive-text hover:bg-destructive/20"
									aria-label={`Delete ${d.displayName}`}
								>
									{#if deleting[d.fileName]}<Loader2 class="h-4 w-4 animate-spin" />{:else}<Trash2
											class="h-4 w-4"
										/>{/if}
								</CarbonButton>
							</div>
						</CardContent>
					</Card>
				{/each}
			</div>
		{/if}
	</div>
</ServerTabPanel>

<DatapackBrowserDialog
	bind:open={browseOpen}
	gameVersion={server.mcVersion ?? ''}
	staged={installTiming === 'scheduled'}
	install={async (datapackId, gameVersion, indexer) => {
		const timing = installTiming;
		const targetServerId = server.id;
		try {
			const review = timing === 'scheduled' ? reviewedStage(targetServerId) : null;
			await rpcClient.datapack.installDatapack({
				serverId: targetServerId,
				datapackId,
				gameVersion,
				indexer,
				stage: timing === 'scheduled',
				expectedBatchId: review?.expectedBatchId ?? '',
				expectedBatchRevision: review?.expectedBatchRevision ?? 0n
			});
		} finally {
			if (timing === 'scheduled') await refreshStagedBatch(targetServerId);
		}
	}}
	onInstalled={load}
/>

<style>
	.install-timing {
		display: grid;
		gap: 8px;
		min-width: 0;
		margin: 0 0 14px;
		padding: 0;
		border: 0;
	}
	.install-timing legend {
		margin-bottom: 8px;
		padding: 0;
		color: var(--foreground);
		font-size: 0.8125rem;
		font-weight: 600;
	}
	.timing-options {
		display: grid;
		gap: 6px;
	}
	.timing-options label {
		position: relative;
		display: grid;
		grid-template-columns: auto minmax(0, 1fr);
		align-items: start;
		gap: 10px;
		padding: 10px 12px;
		border: 1px solid var(--border);
		background: var(--background);
		color: var(--muted-foreground);
		cursor: pointer;
	}
	.timing-options label.selected {
		border-color: var(--accent-text);
		background: var(--card);
		box-shadow: inset 3px 0 var(--accent-text);
		color: var(--foreground);
	}
	.timing-options label.disabled {
		cursor: not-allowed;
		opacity: 0.6;
	}
	.timing-options input {
		position: absolute;
		width: 1px;
		height: 1px;
		opacity: 0;
	}
	.timing-options label:has(input:focus-visible) {
		outline: 2px solid var(--ring);
		outline-offset: 2px;
	}
	.timing-copy {
		display: grid;
		gap: 2px;
		min-width: 0;
	}
	.timing-copy strong {
		font-size: 0.875rem;
		font-weight: 500;
	}
	.timing-copy span {
		font-size: 0.75rem;
		line-height: 1.5;
		overflow-wrap: anywhere;
	}
	.timing-hint {
		margin: 0;
		padding: 8px 12px;
		border-left: 2px solid var(--accent-text);
		background: var(--card);
		color: var(--muted-foreground);
		font-size: 0.75rem;
		line-height: 1.5;
	}
	.timing-status {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 8px 12px;
		border-left: 2px solid var(--border);
		background: var(--card);
		color: var(--muted-foreground);
		font-size: 0.75rem;
		line-height: 1.5;
	}
	.timing-status p {
		margin: 0;
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.timing-status span {
		display: block;
		color: var(--muted-foreground);
	}
</style>
