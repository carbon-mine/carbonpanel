<!--
SPDX-License-Identifier: MPL-2.0
This Source Code Form is subject to the terms of the Mozilla Public
License, v. 2.0. If a copy of the MPL was not distributed with this
file, You can obtain one at https://mozilla.org/MPL/2.0/.
-->

<script lang="ts">
	import { CarbonTag } from '$lib/components/carbon';
	import { PlayerConfidence, type PlayerObservation } from '$lib/proto/carbonpanel/v1/player_pb';
	import { provenanceView } from './presentation';

	interface Props {
		observation?: PlayerObservation | null;
		/** Optional name of the field this provenance belongs to. */
		label?: string;
		/** Dense presentation for a table cell or an inline field row. */
		compact?: boolean;
	}

	let { observation = null, label = '', compact = false }: Props = $props();

	const view = $derived(provenanceView(observation));

	/**
	 * Confidence is a state, not an alarm. Detected and inferred stay
	 * informational; stale and unknown are neutral; only a genuine conflict
	 * earns the caution palette. The label is always rendered as text.
	 */
	function confidenceTag(
		confidence: PlayerConfidence
	): 'green' | 'blue' | 'yellow' | 'gray' | 'cool-gray' {
		switch (confidence) {
			case PlayerConfidence.DETECTED:
				return 'green';
			case PlayerConfidence.INFERRED:
				return 'blue';
			case PlayerConfidence.CONFLICT:
				return 'yellow';
			case PlayerConfidence.STALE:
				return 'cool-gray';
			default:
				return 'gray';
		}
	}
</script>

{#if view}
	{#if compact}
		<div class="space-y-1 font-sans text-xs">
			{#if label}
				<p class="mono-label">{label}</p>
			{/if}
			<div class="flex flex-wrap items-center gap-x-2 gap-y-1">
				<span class="text-foreground">{view.source}</span>
				<CarbonTag
					type={confidenceTag(observation?.confidence ?? PlayerConfidence.UNSPECIFIED)}
					size="sm"
				>
					{view.confidence}
				</CarbonTag>
				{#if !view.authoritative}
					<span class="text-muted-foreground">Non-authoritative</span>
				{/if}
			</div>
			<p class="leading-relaxed text-muted-foreground">
				Observed <span class="text-foreground">{view.observedAt}</span>
				{#if view.applicability}
					· Applies to <span class="text-foreground">{view.applicability}</span>
				{/if}
			</p>
			{#if view.conflictNote}
				<p class="leading-relaxed text-muted-foreground">
					<span class="font-semibold text-foreground">Conflict:</span>
					{view.conflictNote}
				</p>
			{/if}
		</div>
	{:else}
		<div class="space-y-3 font-sans">
			{#if label}
				<p class="mono-label">{label}</p>
			{/if}
			<dl class="grid gap-x-6 gap-y-3 sm:grid-cols-2">
				<div class="min-w-0">
					<dt class="mono-label">Source</dt>
					<dd class="mt-0.5 text-sm text-foreground">{view.source}</dd>
				</div>
				<div class="min-w-0">
					<dt class="mono-label">Confidence</dt>
					<dd class="mt-1 flex flex-wrap items-center gap-2">
						<CarbonTag
							type={confidenceTag(observation?.confidence ?? PlayerConfidence.UNSPECIFIED)}
							size="sm"
						>
							{view.confidence}
						</CarbonTag>
						{#if !view.authoritative}
							<span class="text-xs text-muted-foreground">Non-authoritative</span>
						{/if}
					</dd>
				</div>
				<div class="min-w-0">
					<dt class="mono-label">Observed</dt>
					<dd class="mt-0.5 text-sm text-foreground">{view.observedAt}</dd>
				</div>
				{#if view.applicability}
					<div class="min-w-0">
						<dt class="mono-label">Applies to</dt>
						<dd class="mt-0.5 text-sm break-words text-foreground">{view.applicability}</dd>
					</div>
				{/if}
			</dl>
			{#if view.conflictNote}
				<p class="border-t border-border pt-3 text-xs leading-relaxed text-muted-foreground">
					<span class="font-semibold text-foreground">Conflict note:</span>
					{view.conflictNote}
				</p>
			{/if}
		</div>
	{/if}
{:else}
	<div class="space-y-1 font-sans text-xs">
		{#if label}
			<p class="mono-label">{label}</p>
		{/if}
		<div class="flex flex-wrap items-center gap-2">
			<CarbonTag type="gray" size="sm">No provenance reported</CarbonTag>
		</div>
		<p class="leading-relaxed text-muted-foreground">
			Source and observation time are unavailable. Treat this value as non-authoritative.
		</p>
	</div>
{/if}
