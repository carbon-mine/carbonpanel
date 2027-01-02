<!--
SPDX-License-Identifier: MPL-2.0
-->

<script lang="ts">
	import { resolve } from '$app/paths';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { SvelteURL } from 'svelte/reactivity';
	import { authStore, checkPermission } from '$lib/stores/auth';
	import { serverInventory } from '$lib/stores/servers';
	import { ModLoader, ServerStatus, type Server } from '$lib/proto/carbonpanel/v1/common_pb';
	import { rpcClient, silentCallOptions } from '$lib/api/rpc-client';
	import {
		readServerRows,
		runningWorld,
		runningWorldMapKey,
		runningWorldMapRef,
		type RunningWorld
	} from '$lib/features/world-library/running-worlds';
	import { worldLibraryInventory } from '$lib/stores/world-library';
	import { formatRpcError } from '$lib/api/rpc-error';
	import { formatTimestamp, shortId } from '$lib/features/world-library/presentation';
	import {
		CarbonButton,
		CarbonDataTable,
		CarbonEmptyState,
		CarbonErrorState,
		CarbonModal,
		CarbonPageHeader,
		CarbonSearch,
		CarbonSelect,
		CarbonTag
	} from '$lib/components/carbon';
	import WorldViewWorkspace from '$lib/components/worldview/WorldViewWorkspace.svelte';
	import {
		BookOpen,
		ChevronDown,
		ChevronUp,
		ChevronsUpDown,
		Map as MapIcon,
		Plus,
		RefreshCw,
		Search,
		Upload,
		X
	} from '@lucide/svelte';

	type EditionFilter = '' | 'java' | 'bedrock';
	type SortMode = 'updated' | 'name' | 'revisions';

	let searchQuery = $state('');
	let editionFilter = $state<EditionFilter>('');
	let sortMode = $state<SortMode>('updated');
	let sortAscending = $state(false);

	const inventoryState = worldLibraryInventory.state;
	const serverState = serverInventory.state;
	let auth = $derived($authStore);
	let principal = $derived(auth.user?.id);
	let canBrowse = $derived(checkPermission(auth.permissions, 'worlds', 'read', '*'));
	let canCreate = $derived(checkPermission(auth.permissions, 'worlds', 'create', '*'));
	let canListServers = $derived(checkPermission(auth.permissions, 'servers', 'read', '*'));
	let scopedIds = $derived(
		JSON.stringify(
			[
				...new Set(
					auth.permissions
						.map((p) => p.objectId)
						.filter(
							(id) =>
								id &&
								id !== '*' &&
								checkPermission(auth.permissions, 'servers', 'read', id) &&
								checkPermission(auth.permissions, 'worlds', 'read', id)
						)
				)
			].sort()
		)
	);
	let scopedServers = $state.raw<Server[]>([]);
	let scopedServerError = $state(false);
	let scopedLoading = $state(false);
	let refreshReferences = $state(0);
	let refreshing = $state(false);
	$effect(() => {
		if (canListServers || auth.isLoading) return;
		void principal;
		void refreshReferences;
		const ids: string[] = JSON.parse(scopedIds);
		const abort = new AbortController();
		let timer: ReturnType<typeof setTimeout>;
		scopedServers = [];
		async function refresh() {
			scopedLoading = true;
			const found: Server[] = [];
			let failed = false;
			await readServerRows(
				ids,
				abort.signal,
				(id, signal) => rpcClient.server.getServer({ id }, { ...silentCallOptions, signal }),
				(id, result) => {
					if (result?.server?.id === id) found.push(result.server);
					else failed = true;
				}
			);
			if (abort.signal.aborted) return;
			scopedServers = found;
			scopedServerError = failed;
			scopedLoading = false;
			if (ids.length) timer = setTimeout(refresh, 30_000);
		}
		void refresh();
		return () => {
			abort.abort();
			clearTimeout(timer);
		};
	});
	let serverError = $derived(canListServers ? $serverState.error : scopedServerError);
	let fleetDenied = $derived(canListServers && $serverState.listAccessDenied);
	let serversLoading = $derived(canListServers ? !$serverState.hydrated : scopedLoading);
	let runningServers = $derived(
		(fleetDenied ? [] : canListServers ? $serverState.servers : scopedServers).filter(
			(server) =>
				server.status === ServerStatus.RUNNING &&
				checkPermission(auth.permissions, 'servers', 'read', server.id) &&
				checkPermission(auth.permissions, 'worlds', 'read', server.id)
		)
	);
	let visibleRunningServers = $derived(
		[...runningServers].sort((a, b) => a.name.localeCompare(b.name))
	);
	// A stats poll returns fresh objects even when fleet membership is unchanged.
	let serverKey = $derived(JSON.stringify(runningServers.map((server) => server.id).sort()));
	let references = $state.raw<Record<string, RunningWorld>>({});
	$effect(() => {
		const ids: string[] = JSON.parse(serverKey);
		void principal;
		void refreshReferences;
		const abort = new AbortController();
		references = {};
		refreshing = ids.length > 0;
		let timer: ReturnType<typeof setTimeout>;
		async function refresh() {
			await readServerRows(
				ids,
				abort.signal,
				(serverId, signal) =>
					rpcClient.world.listBindings({ serverId }, { ...silentCallOptions, signal }),
				(id, result) => {
					references = {
						...references,
						[id]: result
							? runningWorld(id, result)
							: { state: 'unavailable', level: '', revision: '' }
					};
				}
			);
			if (abort.signal.aborted) return;
			refreshing = false;
			if (ids.length) timer = setTimeout(refresh, 30_000);
		}
		void refresh();
		return () => {
			abort.abort();
			clearTimeout(timer);
			refreshing = false;
		};
	});
	let runningBusy = $derived(serversLoading || refreshing);
	let canSeeRunningWorlds = $derived(
		checkPermission(auth.permissions, 'worlds', 'read') && (canListServers || scopedIds !== '[]')
	);
	const pageUrl = $derived(page.shallow?.url ?? page.url);
	let mapKey = $derived(pageUrl.searchParams.get('map'));
	let mapRequested = $derived(mapKey !== null);
	let mapRef = $derived(runningWorldMapRef(mapKey ?? undefined));
	let mapServerName = $derived(
		mapRef?.serverId
			? runningServers.find((server) => server.id === mapRef?.serverId)?.name ||
					shortId(mapRef.serverId)
			: 'Unknown server'
	);
	let mapTitle = 'World View';
	let mapDescription = $derived(
		mapRef
			? `${mapServerName} · ${mapRef.levelName}. Map viewing is read-only; server commands remain available only with their own permissions.`
			: 'The map link does not identify a running server world.'
	);
	let mapTrigger = $state<HTMLButtonElement | null>(null);

	let entries = $derived($worldLibraryInventory);
	let hydrated = $derived($inventoryState.hydrated);
	let loading = $derived($inventoryState.loading);
	let loadError = $derived(
		$inventoryState.error && entries.length === 0
			? formatRpcError($inventoryState.error, 'Could not load the world library. Try again.')
			: null
	);

	let filtered = $derived.by(() => {
		const query = searchQuery.trim().toLowerCase();
		const rows = entries.filter((entry) => {
			if (editionFilter && entry.edition.toLowerCase() !== editionFilter) return false;
			if (!query) return true;
			return (
				entry.name.toLowerCase().includes(query) ||
				entry.family.toLowerCase().includes(query) ||
				entry.edition.toLowerCase().includes(query) ||
				entry.id.toLowerCase().includes(query) ||
				entry.currentRevisionId.toLowerCase().includes(query)
			);
		});
		const direction = sortAscending ? 1 : -1;
		const sorted = [...rows];
		switch (sortMode) {
			case 'name':
				sorted.sort((a, b) => direction * a.name.localeCompare(b.name));
				break;
			case 'revisions':
				sorted.sort((a, b) => direction * (a.revisionCount - b.revisionCount));
				break;
			default:
				sorted.sort(
					(a, b) =>
						direction * (Number(a.updatedAt?.seconds ?? 0n) - Number(b.updatedAt?.seconds ?? 0n))
				);
		}
		return sorted;
	});

	let filtersActive = $derived(
		Boolean(searchQuery.trim()) || editionFilter !== '' || sortMode !== 'updated' || sortAscending
	);

	$effect(() => {
		void principal;
		if (auth.isLoading || !canBrowse) return;
		worldLibraryInventory.reset();
		void worldLibraryInventory.refresh().catch(() => undefined);
		return () => worldLibraryInventory.reset();
	});

	function resetFilters() {
		searchQuery = '';
		editionFilter = '';
		sortMode = 'updated';
		sortAscending = false;
	}

	function chooseSort(next: SortMode) {
		if (sortMode === next) {
			sortAscending = !sortAscending;
			return;
		}
		sortMode = next;
		sortAscending = next === 'name';
	}

	function refreshRunningWorlds() {
		refreshReferences++;
		if (canListServers) void serverInventory.refresh(false, true).catch(() => undefined);
	}

	function openWorldMap(server: Server, level: string, trigger: HTMLButtonElement) {
		const key = runningWorldMapKey(server.id, level);
		if (!key) return;
		mapTrigger = trigger;
		const url = new SvelteURL(pageUrl.href);
		url.searchParams.set('map', key);
		// The map lives in the current route's query string, which resolve()
		// cannot express without dropping the other filters and camera state.
		// eslint-disable-next-line svelte/no-navigation-without-resolve
		void goto(url, { reset: false }).catch(() => undefined);
	}

	function closeWorldMap() {
		const url = new SvelteURL(pageUrl.href);
		// Drop the whole camera request, not just the map id, so a later map
		// cannot inherit a dimension, point or layer the closed one left behind.
		for (const key of ['map', 'dimension', 'x', 'z', 'layer']) url.searchParams.delete(key);
		// Closing only removes the map query keys from the current route.
		// eslint-disable-next-line svelte/no-navigation-without-resolve
		void goto(url, { replaceState: true, reset: false }).catch(() => undefined);
	}

	function editionOf(server: Server) {
		const image = server.dockerImage
			.trim()
			.toLowerCase()
			.replace(/^docker\.io\//, '');
		if (image.startsWith('itzg/minecraft-bedrock-server')) return 'bedrock';
		return server.modLoader !== ModLoader.UNSPECIFIED || server.javaVersion > 0 ? 'java' : '';
	}
</script>

{#snippet sortHeader(key: SortMode, label: string, extra = '')}
	<th
		scope="col"
		class="px-3 py-3 {extra}"
		aria-sort={sortMode === key ? (sortAscending ? 'ascending' : 'descending') : 'none'}
	>
		<button
			type="button"
			class="focus-ring group -mx-1 inline-flex min-h-8 items-center gap-1 px-1 text-left text-xs font-semibold tracking-wide text-foreground uppercase hover:text-accent-text"
			onclick={() => chooseSort(key)}
		>
			<span>{label}</span>
			{#if sortMode === key}
				{#if sortAscending}
					<ChevronUp class="h-3.5 w-3.5" aria-hidden="true" />
				{:else}
					<ChevronDown class="h-3.5 w-3.5" aria-hidden="true" />
				{/if}
			{:else}
				<ChevronsUpDown
					class="h-3.5 w-3.5 opacity-0 transition-opacity group-hover:opacity-60 group-focus-visible:opacity-60"
					aria-hidden="true"
				/>
			{/if}
		</button>
	</th>
{/snippet}

<div class="space-y-6 font-sans text-foreground" data-testid="showcase-library-content">
	<CarbonPageHeader
		title="World Library"
		description="Reuse saved world revisions, and open maps for worlds running on your servers."
	>
		{#snippet tag()}
			<CarbonTag type="blue" size="sm">LIBRARY</CarbonTag>
		{/snippet}
		{#snippet actions()}
			{#if canCreate}
				<CarbonButton
					kind="secondary"
					size="md"
					href={resolve('/library/new')}
					class="justify-center gap-2"
				>
					<Plus class="h-4 w-4" />
					<span>Create from config</span>
				</CarbonButton>
				<CarbonButton
					kind="primary"
					size="md"
					href={resolve('/library/import')}
					class="justify-center gap-2"
				>
					<Upload class="h-4 w-4" />
					<span>Import world</span>
				</CarbonButton>
			{/if}
		{/snippet}
	</CarbonPageHeader>

	<div
		class="grid min-w-0 gap-6 {canSeeRunningWorlds
			? 'xl:grid-cols-[minmax(0,1fr)_minmax(20rem,23rem)]'
			: ''}"
	>
		<section class="min-w-0" aria-labelledby="saved-revisions-heading">
			<h2 id="saved-revisions-heading" class="sr-only">Saved revisions</h2>

			{#if canBrowse}
				{#if !hydrated && loading}
					<div
						class="border border-border bg-card"
						role="status"
						aria-label="Loading world library"
					>
						{#each [0, 1, 2, 3] as _, index (index)}
							<div
								class="flex items-center gap-3 border-b border-border px-4 py-3.5 last:border-b-0"
							>
								<div class="motion-skeleton h-5 w-16"></div>
								<div class="min-w-0 flex-1">
									<div class="motion-skeleton h-4 w-40"></div>
									<div class="motion-skeleton mt-1.5 h-3 w-24"></div>
								</div>
								<div class="motion-skeleton hidden h-4 w-20 sm:block"></div>
							</div>
						{/each}
					</div>
				{:else if loadError}
					<CarbonErrorState
						title="Could not load the world library"
						message={loadError}
						onretry={async () => {
							await worldLibraryInventory.refresh().catch(() => undefined);
						}}
					/>
				{:else if entries.length === 0}
					<CarbonEmptyState
						title="No saved library revisions yet"
						description={canCreate
							? 'Import a world or create a revision from a configuration.'
							: 'An operator with world creation access can add a revision.'}
					>
						{#snippet icon()}
							<BookOpen class="h-6 w-6" />
						{/snippet}
					</CarbonEmptyState>
				{:else}
					<CarbonDataTable
						label="Saved world revisions"
						title="Saved revisions"
						description="Immutable revisions available for binding. Open a revision for provenance, bindings, and compatibility."
						tableClass="table-fixed library-revisions-table"
					>
						{#snippet toolbar()}
							<div class="flex min-w-0 flex-wrap items-center gap-2">
								<span
									class="text-xs text-muted-foreground tabular-nums"
									role="status"
									aria-live="polite"
								>
									{filtered.length} of {entries.length}
								</span>
								<CarbonSearch
									id="library-search"
									size="md"
									class="min-w-[10rem] flex-1 sm:max-w-64"
									aria-label="Search saved revisions"
									placeholder="Search revisions"
									bind:value={searchQuery}
									onkeydown={(event) => event.key === 'Escape' && (searchQuery = '')}
								/>
								<CarbonSelect
									class="w-full sm:w-36"
									aria-label="Filter revisions by edition"
									bind:value={editionFilter}
								>
									<option value="">All editions</option>
									<option value="java">Java</option>
									<option value="bedrock">Bedrock</option>
								</CarbonSelect>
								{#if filtersActive}
									<CarbonButton
										kind="ghost"
										size="md"
										class="justify-center gap-1.5"
										aria-label="Clear revision filters"
										onclick={resetFilters}
									>
										<X class="h-3.5 w-3.5" aria-hidden="true" />
										<span>Clear</span>
									</CarbonButton>
								{/if}
							</div>
						{/snippet}
						{#snippet header()}
							<tr>
								{@render sortHeader('name', 'World', 'w-[30%]')}
								<th
									scope="col"
									class="hidden w-[18%] px-3 py-3 text-xs font-semibold tracking-wide uppercase md:table-cell"
								>
									Edition / family
								</th>
								{@render sortHeader(
									'revisions',
									'Revisions',
									'hidden w-[18%] min-[360px]:table-cell'
								)}
								<th
									scope="col"
									class="hidden w-[16%] px-3 py-3 text-xs font-semibold tracking-wide uppercase lg:table-cell"
								>
									Current revision
								</th>
								{@render sortHeader('updated', 'Updated', 'hidden w-[18%] lg:table-cell')}
							</tr>
						{/snippet}
						{#each filtered as entry (entry.id)}
							<tr class="align-top transition-colors hover:bg-accent">
								<td class="min-w-0 px-3 py-3.5">
									<a
										href={resolve('/library/[id]', { id: entry.id })}
										title={entry.name}
										class="focus-ring block truncate font-medium text-foreground hover:text-accent-text hover:underline"
									>
										{entry.name || shortId(entry.id)}
									</a>
									<span class="mt-0.5 block font-mono text-xs break-all text-muted-foreground">
										{entry.id}
									</span>
									<span
										class="mt-1 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-foreground lg:hidden"
									>
										<span class="inline-flex items-center gap-1.5 md:hidden">
											<CarbonTag type={entry.edition === 'bedrock' ? 'teal' : 'blue'} size="sm">
												{entry.edition ? entry.edition.toUpperCase() : 'UNSPECIFIED'}
											</CarbonTag>
											<span>{entry.family || '—'}</span>
										</span>
										<span>{formatTimestamp(entry.updatedAt)}</span>
										<span class="min-[360px]:hidden">
											{entry.revisionCount}
											{entry.revisionCount === 1 ? 'revision' : 'revisions'}
										</span>
									</span>
								</td>
								<td class="hidden px-3 py-3.5 md:table-cell">
									<div class="flex flex-wrap items-center gap-2">
										<CarbonTag type={entry.edition === 'bedrock' ? 'teal' : 'blue'} size="sm">
											{entry.edition ? entry.edition.toUpperCase() : 'UNSPECIFIED'}
										</CarbonTag>
										<span class="text-xs text-muted-foreground">{entry.family || '—'}</span>
									</div>
								</td>
								<td
									class="hidden px-3 py-3.5 font-mono text-xs text-foreground tabular-nums min-[360px]:table-cell"
								>
									{entry.revisionCount}
								</td>
								<td
									class="hidden px-3 py-3.5 font-mono text-xs break-all text-muted-foreground lg:table-cell"
									title={entry.currentRevisionId}
								>
									{shortId(entry.currentRevisionId)}
								</td>
								<td
									class="hidden px-3 py-3.5 font-mono text-xs break-words text-muted-foreground lg:table-cell"
								>
									{formatTimestamp(entry.updatedAt)}
								</td>
							</tr>
						{:else}
							<tr>
								<td colspan="5" class="p-5">
									<div class="mx-auto max-w-sm space-y-3 text-center" role="status">
										<div
											class="mx-auto flex h-10 w-10 items-center justify-center border border-border bg-background text-muted-foreground"
										>
											<Search class="h-5 w-5" aria-hidden="true" />
										</div>
										<div class="space-y-1">
											<h3 class="text-sm font-semibold text-foreground">No matching revisions</h3>
											<p class="text-xs text-muted-foreground">
												Adjust the search or edition filter.
											</p>
										</div>
										<CarbonButton
											kind="secondary"
											size="sm"
											class="justify-center"
											onclick={resetFilters}
										>
											Clear filters
										</CarbonButton>
									</div>
								</td>
							</tr>
						{/each}
					</CarbonDataTable>

					{#if $inventoryState.error && entries.length > 0}
						<div
							class="mt-3 flex flex-wrap items-center justify-between gap-3 border-l-4 border-destructive bg-card px-3 py-2 text-xs"
						>
							<span class="text-destructive-text" role="alert">
								Refresh failed; showing the last known library state.
								{formatRpcError($inventoryState.error, 'Unknown error')}
							</span>
							<CarbonButton
								kind="tertiary"
								size="sm"
								onclick={() => worldLibraryInventory.refresh(true).catch(() => undefined)}
								class="justify-center gap-2"
							>
								<RefreshCw class="h-3.5 w-3.5" aria-hidden="true" />
								Retry
							</CarbonButton>
						</div>
					{/if}
				{/if}
			{:else if !auth.isLoading}
				<div class="border border-border bg-card p-5 text-sm text-muted-foreground">
					Viewing saved library revisions requires library-wide world read access.
				</div>
			{/if}
		</section>

		{#if canSeeRunningWorlds}
			<aside
				aria-labelledby="running-worlds-heading"
				class="min-w-0 self-start border border-border bg-card"
				aria-busy={runningBusy}
			>
				<header class="flex items-start justify-between gap-3 border-b border-border p-4">
					<div class="min-w-0">
						<span class="mono-label">LIVE WORLDS</span>
						<h2 id="running-worlds-heading" class="mt-1 text-sm font-semibold">
							Running server worlds
						</h2>
						<p class="mt-1 text-xs text-muted-foreground">
							These worlds stay on their servers. A library binding only identifies the revision
							used to create the working copy.
						</p>
					</div>
					<CarbonButton
						kind="ghost"
						size="md"
						iconOnly
						class="shrink-0"
						aria-label="Refresh running server worlds"
						title="Refresh running server worlds"
						data-testid="running-worlds-refresh"
						onclick={refreshRunningWorlds}
					>
						<RefreshCw class="h-4 w-4 {runningBusy ? 'animate-spin' : ''}" aria-hidden="true" />
					</CarbonButton>
				</header>

				{#if fleetDenied}
					<p role="alert" class="px-4 py-3 text-sm text-muted-foreground">
						Running server inventory access was denied. Library revisions remain available.
					</p>
				{:else if serverError}
					<div
						role="alert"
						class="flex flex-wrap items-center justify-between gap-2 border-l-4 border-destructive px-4 py-3 text-xs"
					>
						<span class="text-destructive-text">Could not refresh running server worlds.</span>
						<CarbonButton kind="tertiary" size="sm" onclick={refreshRunningWorlds}>
							Retry
						</CarbonButton>
					</div>
				{/if}

				{#if !fleetDenied}
					{#if serversLoading && !visibleRunningServers.length}
						<div class="space-y-3 p-4" role="status" aria-label="Loading running server worlds">
							{#each [0, 1] as _, index (index)}
								<div class="space-y-2">
									<div class="motion-skeleton h-4 w-32"></div>
									<div class="motion-skeleton h-3 w-20"></div>
								</div>
							{/each}
						</div>
					{:else if !visibleRunningServers.length}
						{#if !serverError}
							<div class="space-y-2 p-4 text-sm text-muted-foreground" role="status">
								<p>No running servers with world access.</p>
								{#if canListServers}
									<a
										href={resolve('/servers')}
										class="focus-ring text-xs text-accent-text hover:underline"
									>
										Open servers
									</a>
								{/if}
							</div>
						{/if}
					{:else}
						<ul class="divide-y divide-border">
							{#each visibleRunningServers as server (server.id)}
								{@const ref = references[server.id]}
								{@const observed = Object.hasOwn(references, server.id)}
								{@const edition = editionOf(server)}
								{@const canViewMap = checkPermission(
									auth.permissions,
									'world_view',
									'read',
									server.id
								)}
								<li class="space-y-2 px-4 py-3">
									<div class="min-w-0">
										<p class="text-sm font-semibold break-words">
											{ref?.level || 'Current world'}
										</p>
										<a
											class="focus-ring text-xs text-accent-text hover:underline"
											href={resolve('/servers/[id]', { id: server.id })}
										>
											{server.name || shortId(server.id)}
										</a>
										<span class="ml-1 text-xs text-muted-foreground">
											· {edition === 'java'
												? 'Java'
												: edition === 'bedrock'
													? 'Bedrock'
													: 'Edition unknown'}
										</span>
									</div>
									<div class="flex flex-wrap items-center justify-between gap-2">
										<div class="flex min-w-0 flex-wrap items-center gap-2">
											<CarbonTag
												size="sm"
												type={!observed
													? 'gray'
													: ref?.state === 'bound'
														? 'blue'
														: ref?.state === 'unknown'
															? 'yellow'
															: ref?.state === 'unavailable'
																? 'red'
																: 'gray'}
											>
												{!observed
													? 'Reading'
													: ref?.state === 'bound'
														? 'Library binding'
														: ref?.state === 'local'
															? 'Server-local'
															: ref?.state === 'unknown'
																? 'Level unknown'
																: 'Unavailable'}
											</CarbonTag>
											{#if ref?.revision}
												<code class="text-xs text-muted-foreground">{shortId(ref.revision)}</code>
											{/if}
										</div>
										{#if !canViewMap}
											<span class="text-xs text-muted-foreground">Map access required</span>
										{:else if !observed}
											<span
												class="text-xs text-muted-foreground"
												role="status"
												data-testid="running-world-map-pending"
											>
												Loading map...
											</span>
										{:else if ref?.level}
											<CarbonButton
												kind="tertiary"
												size="sm"
												class="shrink-0 gap-1.5"
												aria-label="View map for {server.name || shortId(server.id)}, {ref.level}"
												data-testid="view-running-world-map"
												onclick={(event: MouseEvent) =>
													openWorldMap(server, ref.level, event.currentTarget as HTMLButtonElement)}
											>
												<MapIcon class="h-3.5 w-3.5" aria-hidden="true" />
												<span>View map</span>
											</CarbonButton>
										{:else}
											<span class="text-xs text-muted-foreground">Map unavailable</span>
										{/if}
									</div>
								</li>
							{/each}
						</ul>
					{/if}
				{/if}
			</aside>
		{/if}
	</div>
</div>

<CarbonModal
	open={mapRequested}
	size="full"
	title={mapTitle}
	description={mapDescription}
	hasFooter={false}
	restoreFocusTo={mapTrigger}
	onclose={closeWorldMap}
>
	{#if mapRequested}
		{#if !mapRef}
			<CarbonErrorState
				title="Invalid World View link"
				message="This link does not carry a recognisable running world. Return to the library and choose View map again."
			/>
		{:else}
			{#key mapKey}
				<WorldViewWorkspace
					serverId={mapRef.serverId}
					worldKey={mapKey ?? undefined}
					presentation="dialog"
				/>
			{/key}
		{/if}
	{/if}
</CarbonModal>
