<!--
SPDX-License-Identifier: MPL-2.0
This Source Code Form is subject to the terms of the Mozilla Public
License, v. 2.0. If a copy of the MPL was not distributed with this
file, You can obtain one at https://mozilla.org/MPL/2.0/.
-->

<script lang="ts">
	import type { Snippet } from 'svelte';
	import type { HTMLButtonAttributes, HTMLAnchorAttributes } from 'svelte/elements';
	import CarbonSpinner from './CarbonSpinner.svelte';

	type BaseProps = {
		kind?: 'primary' | 'secondary' | 'tertiary' | 'ghost' | 'danger';
		size?: 'sm' | 'md' | 'lg' | 'xl';
		iconOnly?: boolean;
		disabled?: boolean;
		loading?: boolean;
		children?: Snippet;
		class?: string;
	};

	type ButtonProps = BaseProps & HTMLButtonAttributes & { href?: undefined };
	type AnchorProps = BaseProps & HTMLAnchorAttributes & { href: string };
	type Props = ButtonProps | AnchorProps;

	let {
		kind = 'primary',
		size = 'md',
		iconOnly = false,
		disabled = false,
		loading = false,
		onclick = undefined,
		href = undefined,
		class: className = '',
		children,
		...restProps
	}: Props = $props();

	// `gap` spaces flex items in logical order. It applies equally to a leading
	// icon, the loading spinner, a trailing icon, and any direct label node, so
	// callers never add mr-*/ml-* or a local gap to reproduce icon spacing.
	// While loading, the first direct SVG is hidden so the spinner replaces a
	// leading icon instead of sitting beside it. An icon-only button becomes a
	// spinner in the same square; a label with a trailing icon keeps that icon
	// if another direct SVG precedes it. Icon-only buttons otherwise have one
	// flex item, so the gap has no effect.
	const baseClasses =
		'inline-flex items-center justify-center gap-[var(--carbon-button-icon-gap)] whitespace-nowrap font-sans text-sm font-normal tracking-[0.16px] transition-[color,background-color,border-color,transform] motion-press focus-ring cursor-pointer disabled:cursor-not-allowed disabled:opacity-50 select-none [&_svg]:shrink-0 [&[aria-busy=true]>svg:first-of-type]:hidden';

	const sizeClasses = {
		sm: 'h-[var(--carbon-control-sm)] px-3 text-xs',
		md: 'h-[var(--carbon-control-md)] px-4 text-sm',
		lg: 'h-[var(--carbon-control-lg)] px-4 text-sm',
		xl: 'h-[var(--carbon-control-xl)] px-4 text-base'
	};

	const iconSizeClasses = {
		sm: '!h-[var(--carbon-control-sm)] !w-[var(--carbon-control-sm)]',
		md: '!h-[var(--carbon-control-md)] !w-[var(--carbon-control-md)]',
		lg: '!h-[var(--carbon-control-lg)] !w-[var(--carbon-control-lg)]',
		xl: '!h-[var(--carbon-control-xl)] !w-[var(--carbon-control-xl)]'
	};

	const kindClasses = {
		primary:
			'bg-primary text-primary-foreground hover:bg-[var(--button-primary-hover)] active:bg-[var(--button-primary-active)] border border-transparent',
		secondary:
			'bg-secondary text-secondary-foreground hover:bg-[var(--button-secondary-hover)] active:bg-[var(--button-secondary-active)] border border-transparent',
		tertiary:
			'bg-transparent text-accent-text hover:bg-accent active:bg-[var(--button-secondary-active)] border border-transparent',
		ghost:
			'bg-transparent text-accent-text hover:bg-accent hover:text-foreground active:bg-[var(--button-secondary-active)] active:text-foreground border border-transparent disabled:hover:bg-transparent',
		danger:
			'bg-destructive text-white hover:bg-[var(--button-danger-hover)] active:bg-[var(--button-danger-active)] border border-transparent'
	};
</script>

{#if href}
	<!-- eslint-disable svelte/no-navigation-without-resolve -- href is caller-provided; callers pass resolve()d paths -->
	<a
		{...restProps as HTMLAnchorAttributes}
		href={disabled || loading ? undefined : href}
		role={disabled || loading ? 'link' : undefined}
		aria-disabled={disabled || loading ? 'true' : undefined}
		tabindex={disabled || loading ? -1 : undefined}
		aria-busy={loading ? 'true' : undefined}
		class="{baseClasses} {sizeClasses[size]} {kindClasses[kind]} {iconOnly
			? `!justify-center !p-0 ${iconSizeClasses[size]}`
			: ''} {disabled || loading
			? 'pointer-events-none cursor-not-allowed opacity-50'
			: ''} {className}"
		onclick={(event) => {
			if (disabled || loading) {
				event.preventDefault();
				return;
			}
			(onclick as HTMLAnchorAttributes['onclick'])?.(event);
		}}
	>
		{#if loading}
			<!--
				The arc inherits the label color (currentColor), so it stays visible
				on primary and danger fills where the Carbon blue would vanish.
				aria-hidden: the control already carries aria-busy.
			-->
			<span class="inline-flex shrink-0" aria-hidden="true">
				<CarbonSpinner size="sm" />
			</span>
		{/if}
		{@render children?.()}
	</a>
	<!-- eslint-enable svelte/no-navigation-without-resolve -->
{:else}
	<button
		type="button"
		disabled={disabled || loading}
		aria-busy={loading ? 'true' : undefined}
		class="{baseClasses} {sizeClasses[size]} {kindClasses[kind]} {iconOnly
			? `!justify-center !p-0 ${iconSizeClasses[size]}`
			: ''} {className}"
		{...restProps as HTMLButtonAttributes}
		onclick={onclick as HTMLButtonAttributes['onclick']}
	>
		{#if loading}
			<!--
				The arc inherits the label color (currentColor), so it stays visible
				on primary and danger fills where the Carbon blue would vanish.
				aria-hidden: the control already carries aria-busy.
			-->
			<span class="inline-flex shrink-0" aria-hidden="true">
				<CarbonSpinner size="sm" />
			</span>
		{/if}
		{@render children?.()}
	</button>
{/if}
