<!-- SPDX-License-Identifier: MPL-2.0 -->
<script lang="ts">
	import {
		serverStatusLabel as getStatusDisplayName,
		serverStatusTone as getStatusTagType
	} from '$lib/features/servers/presentation';
	import { ServerStatus } from '$lib/proto/carbonpanel/v1/common_pb';
	import { exitFailureCopy } from '$lib/utils/resource-enforcement';
	import { motion } from '$lib/display-preferences.svelte';
	import { prefersReducedMotion } from 'svelte/motion';

	let {
		status,
		statusReason,
		proxied
	}: { status: ServerStatus; statusReason: string; proxied: boolean } = $props();

	let ink = $derived(`var(--tag-${getStatusTagType(status)}-text)`);

	let statusDetail = $derived.by(() => {
		switch (status) {
			case ServerStatus.CREATING:
				return 'Checking the image and provisioning the container.';
			case ServerStatus.STARTING:
				return 'Modpack downloads may take several minutes.';
			case ServerStatus.DEEPSLEEP:
				return proxied
					? 'Container stopped. Join through the proxy to wake.'
					: 'Container stopped. Join on the server port to wake.';
			case ServerStatus.PAUSED:
				return 'Resume the current container.';
			case ServerStatus.UNHEALTHY:
				return 'Server running but failing health checks';
			case ServerStatus.STOPPING:
				return 'Gracefully shutting down';
			case ServerStatus.ERROR:
				return exitFailureCopy(statusReason);
			default:
				return '';
		}
	});

	/*
	 * The sigil is a small conveyor: a belt with two rollers and cartons.
	 * Stable states are still; Running moves cartons across the belt in a
	 * bounded loop. Shape, text and color all identify the state, so no
	 * meaning survives only in motion.
	 */
	const sigilStates: Record<number, string> = {
		[ServerStatus.CREATING]: 'creating',
		[ServerStatus.STARTING]: 'starting',
		[ServerStatus.RUNNING]: 'running',
		[ServerStatus.STOPPING]: 'stopping',
		[ServerStatus.STOPPED]: 'stopped',
		[ServerStatus.RESTARTING]: 'restarting',
		[ServerStatus.ERROR]: 'error',
		[ServerStatus.UNHEALTHY]: 'unhealthy',
		[ServerStatus.PAUSED]: 'paused',
		[ServerStatus.DEEPSLEEP]: 'deep-sleep'
	};
	let sigilState = $derived(sigilStates[status] ?? 'unknown');
	let busy = $derived(
		[
			ServerStatus.CREATING,
			ServerStatus.STARTING,
			ServerStatus.RESTARTING,
			ServerStatus.STOPPING
		].includes(status)
	);

	let previousStatus: ServerStatus | undefined;
	let shiftedTo = $state<ServerStatus>();
	$effect(() => {
		if ($motion === 'reduced' || prefersReducedMotion.current) shiftedTo = undefined;
		else if (previousStatus !== undefined && status !== previousStatus) shiftedTo = status;
		previousStatus = status;
	});

	let shiftDirection = $derived.by(() => {
		switch (shiftedTo) {
			case ServerStatus.ERROR:
			case ServerStatus.UNHEALTHY:
				return 'alert';
			case ServerStatus.STOPPING:
			case ServerStatus.STOPPED:
			case ServerStatus.PAUSED:
			case ServerStatus.DEEPSLEEP:
				return 'settle';
			default:
				return 'engage';
		}
	});

	function clearShift() {
		shiftedTo = undefined;
	}
</script>

<div
	data-testid="showcase-runtime-tile"
	class="flex min-h-48 flex-col justify-between gap-3 border border-border bg-card p-4 sm:p-5"
	style:--runtime-ink={ink}
>
	<h2 class="text-sm font-semibold">Runtime status</h2>
	<div class="runtime-instrument" aria-hidden="true">
		<div class="runtime-field"></div>
		{#key shiftedTo}
			{#if shiftedTo !== undefined}
				<div class="runtime-contour" data-shift={shiftDirection}>
					<span class="contour contour--outer"></span>
					<span class="contour contour--inner" onanimationend={clearShift}></span>
				</div>
			{/if}
		{/key}
		<div class="runtime-sigil" data-state={sigilState}>
			<svg viewBox="0 15 96 66" aria-hidden="true">
				<g
					class="conveyor"
					class:conveyor--dim={sigilState === 'deep-sleep' || sigilState === 'stopped'}
				>
					<line class="belt" x1="18" y1="58" x2="78" y2="58" />
					<line class="belt" x1="18" y1="68" x2="78" y2="68" />
					<circle class="roller" cx="20" cy="63" r="5.5" />
					<circle class="roller" cx="76" cy="63" r="5.5" />
					<circle class="roller-hub" cx="20" cy="63" r="1.6" />
					<circle class="roller-hub" cx="76" cy="63" r="1.6" />
					<g class="roller-spokes" class:roller-spokes--spin={sigilState === 'running' || busy}>
						<g class="roller-spoke-group" style="transform-origin: 20px 63px">
							<line class="roller-spoke" x1="20" y1="58.5" x2="20" y2="67.5" />
							<line class="roller-spoke" x1="15.5" y1="63" x2="24.5" y2="63" />
						</g>
						<g
							class="roller-spoke-group roller-spoke-group--right"
							style="transform-origin: 76px 63px"
						>
							<line class="roller-spoke" x1="76" y1="58.5" x2="76" y2="67.5" />
							<line class="roller-spoke" x1="71.5" y1="63" x2="80.5" y2="63" />
						</g>
					</g>
					<line class="belt-tick" x1="30" y1="58" x2="30" y2="68" />
					<line class="belt-tick" x1="42" y1="58" x2="42" y2="68" />
					<line class="belt-tick" x1="54" y1="58" x2="54" y2="68" />
					<line class="belt-tick" x1="66" y1="58" x2="66" y2="68" />
				</g>

				{#if sigilState === 'running'}
					<g class="cartons cartons--running">
						<g class="carton carton--a">
							<rect class="carton-box" x="24" y="42" width="14" height="14" rx="1" />
							<path class="carton-fold" d="M24 46h14M31 42v4" />
						</g>
						<g class="carton carton--b">
							<rect class="carton-box" x="24" y="42" width="14" height="14" rx="1" />
							<path class="carton-fold" d="M24 46h14M31 42v4" />
						</g>
						<g class="carton carton--c">
							<rect class="carton-box" x="24" y="42" width="14" height="14" rx="1" />
							<path class="carton-fold" d="M24 46h14M31 42v4" />
						</g>
					</g>
				{:else if sigilState === 'creating' || sigilState === 'starting'}
					<g class="carton carton--loading">
						<rect class="carton-box" x="41" y="42" width="14" height="14" rx="1" />
						<path class="carton-fold" d="M41 46h14M48 42v4" />
					</g>
					<path class="status-mark status-mark--up" d="M48 30v8M44 34l4-4 4 4" />
				{:else if sigilState === 'restarting'}
					<g class="carton carton--loading carton--loading-reverse">
						<rect class="carton-box" x="41" y="42" width="14" height="14" rx="1" />
						<path class="carton-fold" d="M41 46h14M48 42v4" />
					</g>
					<path class="status-mark" d="M40 32a9 9 0 0 1 16 0M56 32a9 9 0 0 1-16 0" />
					<path class="status-mark" d="M53 29l3 3 3-3M43 35l-3-3-3 3" />
				{:else if sigilState === 'stopping'}
					<g class="carton carton--exiting">
						<rect class="carton-box" x="41" y="42" width="14" height="14" rx="1" />
						<path class="carton-fold" d="M41 46h14M48 42v4" />
					</g>
					<path class="status-mark status-mark--down" d="M66 30v8M62 34l4 4 4-4" />
				{:else if sigilState === 'stopped'}
					<!-- empty belt -->
				{:else if sigilState === 'paused'}
					<g class="carton">
						<rect class="carton-box" x="41" y="42" width="14" height="14" rx="1" />
						<path class="carton-fold" d="M41 46h14M48 42v4" />
					</g>
					<rect class="status-fill" x="41" y="28" width="4" height="10" rx="0.5" />
					<rect class="status-fill" x="51" y="28" width="4" height="10" rx="0.5" />
				{:else if sigilState === 'deep-sleep'}
					<g class="carton carton--dim">
						<rect class="carton-box" x="41" y="42" width="14" height="14" rx="1" />
						<path class="carton-fold" d="M41 46h14M48 42v4" />
					</g>
					<path class="status-mark status-mark--moon" d="M56 28a7 7 0 1 0 3 9 5.5 5.5 0 0 1-3-9Z" />
				{:else if sigilState === 'unhealthy'}
					<g class="carton carton--warn">
						<rect class="carton-box" x="41" y="42" width="14" height="14" rx="1" />
						<path class="carton-fold" d="M41 46h14M48 42v4" />
					</g>
					<path class="status-mark status-mark--warn" d="M48 26l7 12H41Z" />
					<path class="status-mark status-mark--warn" d="M48 30v3M48 35v.8" />
				{:else if sigilState === 'error'}
					<g class="carton carton--error">
						<rect class="carton-box" x="41" y="42" width="14" height="14" rx="1" />
						<path class="carton-fold" d="M41 46h14M48 42v4" />
					</g>
					<path class="status-mark status-mark--error" d="M43 28l10 10M53 28 43 38" />
				{:else}
					<g class="carton carton--dim">
						<rect class="carton-box" x="41" y="42" width="14" height="14" rx="1" />
						<path class="carton-fold" d="M41 46h14M48 42v4" />
					</g>
				{/if}
			</svg>
		</div>
	</div>
	<div class="space-y-1 border-t border-border pt-2.5" aria-live="polite" aria-atomic="true">
		<p class="text-xl leading-tight font-medium first-letter:uppercase">
			{getStatusDisplayName(status).toLowerCase()}
		</p>
		{#if statusDetail}
			<p class="text-xs leading-relaxed text-muted-foreground">{statusDetail}</p>
		{/if}
	</div>
</div>

<style>
	.runtime-instrument {
		position: relative;
		display: grid;
		min-height: 6.5rem;
		flex: 1;
		place-items: center;
		isolation: isolate;
		overflow: hidden;
		border-block: 1px solid var(--border);
		background: color-mix(in srgb, var(--card) 72%, var(--background));
		color: var(--runtime-ink);
	}

	/* A quiet technical field: edge ticks and a single horizon rule, never a
	 * bright wash behind the mark. */
	.runtime-field {
		position: absolute;
		inset: 0;
		background: linear-gradient(90deg, transparent, var(--border) 18% 82%, transparent) center /
			100% 1px no-repeat;
		opacity: 0.8;
	}
	.runtime-field::before,
	.runtime-field::after {
		position: absolute;
		inset-inline: 9%;
		height: 5px;
		background: repeating-linear-gradient(
			90deg,
			color-mix(in srgb, currentColor 24%, transparent) 0 1px,
			transparent 1px 9px
		);
		content: '';
	}
	.runtime-field::before {
		inset-block-start: 5px;
	}
	.runtime-field::after {
		inset-block-end: 5px;
	}

	.runtime-sigil {
		position: relative;
		z-index: 1;
		display: grid;
		width: min(9rem, 60%);
		aspect-ratio: 96 / 66;
		place-items: center;
	}
	.runtime-sigil svg {
		width: 100%;
		height: 100%;
		overflow: visible;
	}

	/* Conveyor glyph */
	.belt {
		stroke: currentColor;
		stroke-width: 1.6;
		stroke-linecap: square;
		opacity: 0.75;
	}
	.belt-tick {
		stroke: currentColor;
		stroke-width: 1;
		opacity: 0.18;
	}
	.roller {
		fill: none;
		stroke: currentColor;
		stroke-width: 1.6;
		opacity: 0.85;
	}
	.roller-hub {
		fill: currentColor;
		opacity: 0.55;
	}
	.roller-spoke {
		stroke: currentColor;
		stroke-width: 1.1;
		stroke-linecap: square;
		opacity: 0.45;
	}
	.roller-spoke-group {
		transform-box: fill-box;
	}
	.conveyor--dim .belt,
	.conveyor--dim .roller,
	.conveyor--dim .roller-spoke {
		opacity: 0.4;
	}

	/* Running: rollers turn and cartons travel across, fading in/out. */
	.roller-spokes--spin .roller-spoke-group {
		animation: roller-turn 2.4s linear infinite;
		transform-origin: 20px 63px;
	}
	.roller-spokes--spin .roller-spoke-group--right {
		transform-origin: 76px 63px;
	}

	.cartons--running .carton {
		animation: carton-travel 3.2s linear infinite;
	}
	.cartons--running .carton--b {
		animation-delay: -1.066s;
	}
	.cartons--running .carton--c {
		animation-delay: -2.133s;
	}

	@keyframes carton-travel {
		0% {
			transform: translateX(-20px);
			opacity: 0;
		}
		12% {
			opacity: 1;
		}
		82% {
			opacity: 1;
		}
		100% {
			transform: translateX(38px);
			opacity: 0;
		}
	}

	@keyframes roller-turn {
		to {
			transform: rotate(360deg);
		}
	}

	/* Busy states: gentle carton pulse to show activity without implying progress. */
	.carton--loading {
		animation: carton-pulse 2.4s ease-in-out infinite;
		transform-origin: 48px 49px;
	}
	.carton--loading-reverse {
		animation-direction: alternate-reverse;
	}
	.carton--exiting {
		animation: carton-exit 2.8s ease-in-out infinite;
		transform-origin: 48px 49px;
	}
	@keyframes carton-pulse {
		0%,
		100% {
			transform: translateY(0);
			opacity: 0.75;
		}
		50% {
			transform: translateY(-2px);
			opacity: 1;
		}
	}
	@keyframes carton-exit {
		0% {
			transform: translateX(0);
			opacity: 0.9;
		}
		70% {
			transform: translateX(10px);
			opacity: 0.25;
		}
		100% {
			transform: translateX(10px);
			opacity: 0;
		}
	}

	.carton-box {
		fill: color-mix(in srgb, currentColor 12%, transparent);
		stroke: currentColor;
		stroke-width: 1.6;
		stroke-linejoin: round;
	}
	.carton-fold {
		fill: none;
		stroke: currentColor;
		stroke-width: 1.1;
		stroke-linecap: square;
		opacity: 0.7;
	}
	.carton--dim {
		opacity: 0.45;
	}
	.carton--warn .carton-box,
	.carton--error .carton-box {
		opacity: 0.85;
	}

	.status-mark {
		fill: none;
		stroke: currentColor;
		stroke-width: 1.8;
		stroke-linecap: square;
		stroke-linejoin: miter;
	}
	.status-mark--up,
	.status-mark--down {
		opacity: 0.9;
	}
	.status-mark--moon {
		fill: currentColor;
		stroke: none;
		opacity: 0.75;
	}
	.status-mark--warn {
		opacity: 0.95;
	}
	.status-mark--error {
		stroke-width: 2;
		opacity: 0.95;
	}
	.status-fill {
		fill: currentColor;
		opacity: 0.9;
	}

	/* A one-shot contour around the mark. Engage opens and rotates the square;
	 * settle contracts it; alert fractures it into two halves. All three are
	 * stroke-only, so no state arrives as a background glow. */
	.runtime-contour {
		position: absolute;
		inset: 0;
		z-index: 0;
		display: grid;
		pointer-events: none;
		place-items: center;
	}
	.contour {
		position: absolute;
		width: 5.25rem;
		aspect-ratio: 96 / 66;
		border: 1.5px solid currentColor;
		opacity: 0;
	}
	.contour--inner {
		width: 3.5rem;
	}
	.runtime-contour[data-shift='engage'] .contour {
		animation: runtime-engage calc(var(--motion-surface) + var(--motion-instant))
			var(--ease-out-quart) both;
	}
	.runtime-contour[data-shift='engage'] .contour--inner {
		animation-delay: calc(var(--motion-stagger-step) * 2);
	}
	.runtime-contour[data-shift='settle'] .contour {
		animation: runtime-settle calc(var(--motion-surface) + var(--motion-instant))
			var(--ease-out-quart) both;
	}
	.runtime-contour[data-shift='settle'] .contour--inner {
		animation-delay: calc(var(--motion-stagger-step) * 2);
	}
	.runtime-contour[data-shift='alert'] .contour {
		width: 5rem;
		animation: runtime-alert calc(var(--motion-surface) + var(--motion-base)) var(--ease-out-quart)
			both;
	}
	.runtime-contour[data-shift='alert'] .contour--outer {
		clip-path: inset(0 50% 0 0);
		animation-name: runtime-alert-left;
	}
	.runtime-contour[data-shift='alert'] .contour--inner {
		clip-path: inset(0 0 0 50%);
		animation-name: runtime-alert-right;
	}
	@keyframes runtime-engage {
		0% {
			transform: scale(0.72) rotate(-45deg);
			opacity: 0;
		}
		30% {
			opacity: 0.55;
		}
		100% {
			transform: scale(1.3) rotate(0);
			opacity: 0;
		}
	}
	@keyframes runtime-settle {
		0% {
			transform: scale(1.28) rotate(45deg);
			opacity: 0.5;
		}
		100% {
			transform: scale(0.78) rotate(0);
			opacity: 0;
		}
	}
	@keyframes runtime-alert-left {
		0% {
			transform: translateX(0);
			opacity: 0;
		}
		25% {
			opacity: 0.6;
		}
		100% {
			transform: translateX(-0.55rem);
			opacity: 0;
		}
	}
	@keyframes runtime-alert-right {
		0% {
			transform: translateX(0);
			opacity: 0;
		}
		25% {
			opacity: 0.6;
		}
		100% {
			transform: translateX(0.55rem);
			opacity: 0;
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.cartons--running .carton,
		.carton--loading,
		.carton--exiting,
		.roller-spokes--spin .roller-spoke-group,
		.runtime-contour .contour {
			animation: none;
		}
	}
	:global([data-carbon-motion='reduced']) .cartons--running .carton,
	:global([data-carbon-motion='reduced']) .carton--loading,
	:global([data-carbon-motion='reduced']) .carton--exiting,
	:global([data-carbon-motion='reduced']) .roller-spokes--spin .roller-spoke-group,
	:global([data-carbon-motion='reduced']) .runtime-contour .contour {
		animation: none;
	}
</style>
