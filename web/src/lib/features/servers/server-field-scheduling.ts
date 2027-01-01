// SPDX-License-Identifier: MPL-2.0

/**
 * OSS-511: the typed Server-patch schedule seam.
 *
 * The Stable 2.2 design stages stop-only Overview edits through a typed Server
 * patch that is separate from the ServerConfig payload keys. OSS-510 owns that
 * generated contract: `StageServerRuntimeUpdate` on `ServerService`, mapped to
 * `servers/update`. This adapter translates the reviewed changed-field intent
 * into that request. It never guesses a shape and never falls back to an
 * immediate `UpdateServer` that could recreate the container behind the
 * operator's back.
 *
 * Field presence is explicit. A field absent from the intent is absent from the
 * patch; an empty `loaderVersion` is a deliberate pin clear. The request only
 * carries the reviewed batch id/revision so a stale or replacement batch is
 * refused instead of silently retargeted. Retries reload and review again.
 *
 * Tests install a typed fixture adapter with `setServerFieldSchedulingAdapter`.
 * The default adapter talks to the generated RPC.
 */

import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { derived, get, writable } from 'svelte/store';
import { rpcClient, silentCallOptions } from '$lib/api/rpc-client';
import { ConfigApplyWindow } from '$lib/proto/carbonpanel/v1/config_pb';
import type { ServerRuntimePatch } from '$lib/proto/carbonpanel/v1/server_pb';
import {
	ServerRuntimePatchSchema,
	StageServerRuntimeUpdateRequestSchema
} from '$lib/proto/carbonpanel/v1/server_pb';
import { validateServerMemoryMb } from './server-edit-intent';
import type { ServerScheduleIntent, ScheduledServerFieldChange } from './server-edit-intent';
import type { ScheduleWindowDraft } from './schedule-window';

export interface ServerFieldStageOptions {
	readonly window: ScheduleWindowDraft;
	/** The open batch the operator reviewed; empty when no batch exists. */
	readonly expectedBatchId: string;
	readonly expectedRevision: number;
	/** Dialog/bar-owned failure copy opts out of an extra interceptor toast. */
	readonly silent?: boolean;
}

export interface ServerFieldStageResult {
	readonly batchId: string;
	readonly revision: number;
}

export interface ServerFieldSchedulingAdapter {
	readonly available: boolean;
	stage(
		intent: ServerScheduleIntent,
		options: ServerFieldStageOptions
	): Promise<ServerFieldStageResult | void>;
}

/** A refusal the UI can show verbatim; it is not an RPC failure. */
export class ServerFieldSchedulingUnavailableError extends Error {
	constructor(message = 'Scheduling server runtime changes is not available in this build yet.') {
		super(message);
		this.name = 'ServerFieldSchedulingUnavailableError';
	}
}

/**
 * A retained-draft refusal. The message is already operator-facing; the
 * original transport error stays reachable as `cause` for diagnostics.
 */
export class ServerFieldStageError extends Error {
	constructor(message: string, options?: { cause?: unknown }) {
		super(message, options);
		this.name = 'ServerFieldStageError';
	}
}

function cleanRaw(message: string): string {
	return message.replace(/^\s*(?:\[[a-z0-9_]+\]\s*)+/i, '').trim();
}

function runtimeWindow(window: ScheduleWindowDraft): {
	window: ConfigApplyWindow;
	applyAtUnix: bigint;
	idleMinutes: number;
} {
	if (window.choice === 'next_restart') {
		return { window: ConfigApplyWindow.NEXT_RESTART, applyAtUnix: 0n, idleMinutes: 0 };
	}
	// Timed and idle runtime publication is not supported in this version.
	// Refuse locally instead of submitting an incompatible window that the
	// backend would reject, and never move the review to a different window.
	throw new ServerFieldStageError(
		'Runtime changes can only wait for the next restart. Your draft was kept and nothing was staged.'
	);
}

const retained = (detail: string) =>
	`${detail.replace(/\s+$/, '')} Your draft was kept and nothing was staged.`;

/**
 * Map a transport failure onto retained-draft copy. The backend refuses stale
 * identity, an incompatible existing window or an unsupported window; none of
 * those may discard the operator's draft or retarget the batch.
 */
export function runtimeStageErrorMessage(error: unknown): string {
	return withSingleTerminalPeriod(runtimeStageErrorMessageBody(error));
}

function withSingleTerminalPeriod(message: string): string {
	const normalized = message.trimEnd().replace(/([.!?])\1+(?=\s|$)/gu, '$1');
	return `${normalized.replace(/[.!?]+$/u, '')}.`;
}

function runtimeStageErrorMessageBody(error: unknown): string {
	if (error instanceof ServerFieldStageError) return error.message;
	if (error instanceof ConnectError) {
		const raw = cleanRaw(error.rawMessage || error.message || '');
		const lower = raw.toLowerCase();
		const windowRelated =
			lower.includes('window') ||
			lower.includes('restart') ||
			lower.includes('timed') ||
			lower.includes('idle') ||
			lower.includes('cron') ||
			lower.includes('legacy') ||
			lower.includes('config row') ||
			lower.includes('not supported');
		switch (error.code) {
			case Code.InvalidArgument:
				if (windowRelated) {
					return 'Runtime changes can only wait for the next restart. Your draft was kept and nothing was staged.';
				}
				return retained(
					raw ? `The runtime change was rejected: ${raw}.` : 'The runtime change was rejected.'
				);
			case Code.ResourceExhausted:
				return retained(
					raw
						? `This memory change cannot be scheduled: ${raw}.`
						: 'The owning node does not have enough memory for this change.'
				);
			case Code.FailedPrecondition:
				if (windowRelated) {
					return 'This scheduled batch cannot take runtime changes on its current window. Review the schedule and choose Next restart. Your draft was kept.';
				}
				return 'The scheduled batch changed since you reviewed it. Reload the schedule and review it again. Your draft was kept and nothing was staged.';
			case Code.NotFound:
				return 'The server no longer exists, so nothing was staged.';
			case Code.PermissionDenied:
				return 'You do not have permission to schedule server runtime changes. Your draft was kept and nothing was staged.';
			case Code.Unavailable:
				return retained(
					raw
						? `Carbon Panel could not verify this change is safe: ${raw}.`
						: 'Carbon Panel could not reach the server.'
				);
			default:
				return retained(raw ? cleanRaw(raw) : 'The runtime change could not be staged.');
		}
	}
	return retained(
		error instanceof Error ? cleanRaw(error.message) : 'The runtime change could not be staged.'
	);
}

function patchFromIntent(intent: ServerScheduleIntent): ServerRuntimePatch {
	const patch = create(ServerRuntimePatchSchema, {});
	for (const change of intent.changes) {
		applyChange(patch, change);
	}
	return patch;
}

function applyChange(patch: ServerRuntimePatch, change: ScheduledServerFieldChange): void {
	switch (change.field) {
		case 'name':
			patch.name = change.value;
			break;
		case 'mcVersion':
			patch.mcVersion = change.value;
			break;
		case 'modLoader':
			patch.modLoader = change.value;
			break;
		case 'loaderVersion':
			// Presence matters: '' deliberately clears the pin.
			patch.loaderVersion = change.value;
			break;
		case 'dockerImage':
			patch.dockerImage = change.value;
			break;
		case 'memory': {
			// Share the editor's parser here as well: a malformed or out-of-range
			// draft must never be coerced or wrapped into a different allocation.
			const memory = validateServerMemoryMb(change.value);
			if (memory.value === null) throw new ServerFieldStageError(retained(memory.error));
			patch.memory = memory.value;
			break;
		}
	}
}

const defaultAdapter: ServerFieldSchedulingAdapter = {
	available: true,
	async stage(intent, options): Promise<ServerFieldStageResult | void> {
		if (intent.changes.length === 0) {
			throw new ServerFieldStageError('No server settings changes can be scheduled.');
		}
		if (intent.nextRestartOnly && options.window.choice !== 'next_restart') {
			// The catalog marks these changes next-restart-only. Refuse before
			// touching the RPC; never downgrade the review to another window and
			// never fall back to an immediate apply.
			throw new ServerFieldStageError(
				'These server changes apply only on the next restart. Choose Next restart to schedule them. Your draft was kept and nothing was staged.'
			);
		}
		const window = runtimeWindow(options.window);
		const request = create(StageServerRuntimeUpdateRequestSchema, {
			serverId: intent.serverId,
			patch: patchFromIntent(intent),
			window: window.window,
			applyAtUnix: window.applyAtUnix,
			idleMinutes: window.idleMinutes,
			expectedBatchId: options.expectedBatchId ?? '',
			expectedBatchRevision: BigInt(options.expectedRevision ?? 0)
		});
		let response;
		try {
			response = await rpcClient.server.stageServerRuntimeUpdate(
				request,
				options.silent ? silentCallOptions : undefined
			);
		} catch (error) {
			throw new ServerFieldStageError(runtimeStageErrorMessage(error), { cause: error });
		}
		const batch = response.batch;
		if (!batch) {
			// A mixed-version server can acknowledge the stage without returning
			// the batch. Do not invent a closed batch or a replacement identity:
			// the caller keeps the reviewed identity it already sent.
			return;
		}
		return {
			batchId: batch.batchId ?? '',
			revision: Number(batch.revision ?? 0n)
		};
	}
};

/**
 * The adapter is a store, not a plain module variable, so a component that
 * mounts before a test or host installs another adapter re-renders its
 * availability instead of staying permanently disabled.
 */
const adapterStore = writable<ServerFieldSchedulingAdapter>(defaultAdapter);

/** Read-only reactive view for components that render availability. */
export const serverFieldSchedulingState = {
	subscribe: adapterStore.subscribe
};

/** Reactive `available` flag for a cheap template/derived read. */
export const serverFieldSchedulingAvailable = derived(adapterStore, (current) => current.available);

/** The active adapter, read imperatively at request time. */
export function serverFieldScheduling(): ServerFieldSchedulingAdapter {
	return get(adapterStore);
}

/** Test seam: install a fixture adapter. */
export function setServerFieldSchedulingAdapter(next: ServerFieldSchedulingAdapter): void {
	adapterStore.set(next);
}

export function resetServerFieldSchedulingAdapter(): void {
	adapterStore.set(defaultAdapter);
}
