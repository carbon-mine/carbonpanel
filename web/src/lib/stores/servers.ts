// SPDX-License-Identifier: MIT AND MPL-2.0
// This file includes DiscoPanel material under the MIT License,
// Copyright (c) 2025 Nicholas W. Heyer. The MIT license text is in LICENSE
// and still applies to that inherited material.
// Maintainer changes are licensed under the Mozilla Public License, v. 2.0.
// If a copy of the MPL was not distributed with this file, You can obtain
// one at https://mozilla.org/MPL/2.0/.

import { derived } from 'svelte/store';
import type { Server } from '$lib/proto/carbonpanel/v1/common_pb';
import { ServerStatus } from '$lib/proto/carbonpanel/v1/common_pb';
import { rpcClient, silentCallOptions } from '$lib/api/rpc-client';
import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { ListServersRequestSchema } from '$lib/proto/carbonpanel/v1/server_pb';

import { createServerActions } from '$lib/features/servers/actions';
import { createServerInventory } from '$lib/features/servers/inventory.svelte';

// The server bounds its live Docker status refresh at 5s and its default HTTP
// write_timeout is 15s. The client deadline sits at 20s so the server's own
// timeout, or a slow but valid response, still surfaces before the client
// synthesizes one; only a request that never settles reaches this deadline.
export const LIST_SERVERS_TIMEOUT_MS = 20_000;

/**
 * Run one request against a bounded deadline. The synthetic DeadlineExceeded
 * wins the race before the abort releases the transport, so callers see one
 * error rather than a cancellation. Exported for the deterministic deadline
 * regression; production passes LIST_SERVERS_TIMEOUT_MS.
 */
export async function withDeadline<T>(
	run: (signal: AbortSignal) => Promise<T>,
	timeoutMs: number
): Promise<T> {
	const controller = new AbortController();
	let timer: ReturnType<typeof setTimeout> | undefined;
	try {
		return await Promise.race([
			run(controller.signal),
			new Promise<never>((_, reject) => {
				timer = setTimeout(() => {
					reject(
						new ConnectError(
							'ListServers did not settle before the deadline.',
							Code.DeadlineExceeded
						)
					);
					controller.abort();
				}, timeoutMs);
			})
		]);
	} finally {
		if (timer !== undefined) clearTimeout(timer);
	}
}

async function listServers(fullStats: boolean) {
	// Always silent: the inventory owns the failure surface, and both the
	// servers page and the dashboard render its error/Retry state. The
	// interceptor still logs out on Unauthenticated before it considers
	// silence, and PermissionDenied still lands in listAccessDenied.
	// Navigating away does not stop this shared list refresh; the inventory's
	// sequence fences discard stale writes when it settles.
	const response = await withDeadline(
		(signal) =>
			rpcClient.server.listServers(create(ListServersRequestSchema, { fullStats }), {
				...silentCallOptions,
				signal
			}),
		LIST_SERVERS_TIMEOUT_MS
	);
	return response.servers;
}

export const serverInventory = createServerInventory({
	list: listServers,
	async detail(id, silent) {
		const response = await rpcClient.server.getServer(
			{ id },
			silent ? silentCallOptions : undefined
		);
		return response.server;
	}
});

export const serverActions = createServerActions(
	{ ...rpcClient.server, exportWorld: (request) => rpcClient.file.exportWorld(request) },
	serverInventory
);

// Compatibility surface for existing consumers; all writes share generations.
export const serversStore = {
	subscribe: serverInventory.subscribe,
	fetchServers: (silent = false, supersede = false) =>
		serverInventory.refresh(false, silent, supersede),
	updateServer: serverInventory.upsert,
	addServer: serverInventory.upsert,
	removeServer: serverInventory.remove,
	reset: serverInventory.reset
};

export const runningServers = derived(serversStore, ($servers) =>
	$servers.filter((server) => server.status === ServerStatus.RUNNING)
);

export const stoppedServers = derived(serversStore, ($servers) =>
	$servers.filter((server) => server.status === ServerStatus.STOPPED)
);

export const pausedServers = derived(serversStore, ($servers) =>
	$servers.filter((server) => server.status === ServerStatus.PAUSED)
);

export const deepsleepServers = derived(serversStore, ($servers) =>
	$servers.filter((server) => server.status === ServerStatus.DEEPSLEEP)
);

function getTimestampMs(ts: { seconds: bigint } | undefined): number {
	if (!ts) return 0;
	return Number(ts.seconds) * 1000;
}

/**
 * AUTO SORT PRIORITY:
 * 1. Pin most recently created/updated server as #1
 * 2. Running servers w/ players first (by player count desc)
 * 3. Running servers wo/ players (by lastStarted desc)
 * 4. Non-running servers (by updatedAt desc)
 */
export function sortServersByActivity(servers: Server[]): Server[] {
	if (servers.length <= 1) return servers;

	// Find the most recently created or updated server to pin
	let pinnedIdx = 0;
	let pinnedTime = 0;
	for (let i = 0; i < servers.length; i++) {
		const created = getTimestampMs(servers[i].createdAt);
		const updated = getTimestampMs(servers[i].updatedAt);
		const latest = Math.max(created, updated);
		if (latest > pinnedTime) {
			pinnedTime = latest;
			pinnedIdx = i;
		}
	}

	const pinned = servers[pinnedIdx];
	const rest = servers.filter((_, i) => i !== pinnedIdx);

	rest.sort((a, b) => {
		const aRunning = a.status === ServerStatus.RUNNING ? 1 : 0;
		const bRunning = b.status === ServerStatus.RUNNING ? 1 : 0;
		// Running servers first
		if (aRunning !== bRunning) return bRunning - aRunning;

		// Both running: sort by players online desc
		if (aRunning && bRunning) {
			const playerDiff = (b.playersOnline || 0) - (a.playersOnline || 0);
			if (playerDiff !== 0) return playerDiff;
			// Tiebreak by lastStarted (most recent first)
			return getTimestampMs(b.lastStarted) - getTimestampMs(a.lastStarted);
		}

		// Both not running: sort by updatedAt desc
		return getTimestampMs(b.updatedAt) - getTimestampMs(a.updatedAt);
	});

	return [pinned, ...rest];
}

export const activitySortedServers = derived(serversStore, ($servers) =>
	sortServersByActivity([...$servers])
);
