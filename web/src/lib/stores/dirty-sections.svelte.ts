// SPDX-License-Identifier: MPL-2.0

/**
 * OSS-464: registry of server-view sections that can hold unsaved edits.
 *
 * Each editable section (Server Settings, Server Configuration) registers an
 * entry on mount and unregisters on unmount, so the floating action bar and
 * the lifecycle gate always describe live sections only — a dead section can
 * never gate an action again. Registration is idempotent by id: registering a
 * live id replaces the earlier entry instead of duplicating it.
 *
 * Classic stores (not runes) keep this module importable from the plain Bun
 * test runner, matching display-preferences.svelte.ts. Live dirtiness stays
 * reactive through each section's own Svelte 5 state: reactive consumers (the
 * floating action bar) read `entry.isDirty()` inside a `$derived`, which
 * tracks the section's signals through the registered closure. Imperative
 * consumers (the lifecycle gate) read the current values at decision time.
 */

import { derived, get, writable } from 'svelte/store';
import type { ScheduledStageReceipt } from '$lib/features/servers/schedule-stage-identity';
import type { ScheduleWindowDraft } from '$lib/features/servers/schedule-window';

/**
 * One section's immediate-save decision. `canSave` means at least one changed
 * field can travel in a valid immediate request now. `partial` means the
 * section still has changed fields the immediate request deliberately leaves
 * out (a schedule-only runtime field, a stop-only field, or an invalid value).
 * `reason` is the precise operator-facing constraint for the excluded fields;
 * the bar never re-classifies fields itself.
 */
export interface DirtySectionSaveEligibility {
	readonly canSave: boolean;
	readonly partial: boolean;
	readonly reason: string;
	/**
	 * Optional: true when this section's pending schedule carries a
	 * next-restart-only change. The bar uses the section's registered decision
	 * rather than owning a second field classification.
	 */
	readonly nextRestartOnly?: boolean;
}

/**
 * Optional operator-facing timing split from a section's own field plan.
 * Labels are already human-readable; the bar only renders them and never
 * re-classifies a field. Sections without a schedule path omit `restart`.
 *
 * `blocked` names drafts that need a stopped server and have no schedule path
 * (`Needs server stopped: …`). `invalid` names drafts whose current value must
 * be corrected before either action can carry them (`Fix before saving: …`).
 * Both are plain visible text like the two timing groups; they are optional so
 * sections without those draft classes keep registering only the split.
 */
export interface DirtySectionSaveTiming {
	readonly immediate: readonly string[];
	readonly restart: readonly string[];
	readonly blocked?: readonly string[];
	readonly invalid?: readonly string[];
}

export interface DirtySectionEntry {
	/** Stable id — doubles as the server-view tab id so bar chips can deep-link. */
	readonly id: string;
	/** Human label used by the bar chips and the refusal toasts. */
	readonly label: string;
	/** True when the section currently holds unsaved edits. */
	readonly isDirty: () => boolean;
	/** Persist the section's edits. Resolves on success, rejects on failure. */
	readonly save: () => Promise<void>;
	/** Revert to the loaded snapshot (client-side only, no RPC). */
	readonly undo: () => void;
	/** True while the section's save request is in flight. */
	readonly saving: () => boolean;
	/**
	 * Optional: false when the section has no changed field it may write now
	 * (for example, Overview with only stop-only runtime edits). Kept for
	 * sections/tests that predate `saveEligibility`; the bar prefers the
	 * richer eligibility when it is registered.
	 */
	readonly saveReady?: () => boolean;
	/**
	 * Optional: one immediate-save decision for the bar. It reports both
	 * whether anything is writable and why other changed fields are excluded,
	 * so the bar can label a partial save and explain a disabled one without
	 * owning a second field classification.
	 */
	readonly saveEligibility?: () => DirtySectionSaveEligibility;
	/**
	 * Optional: visible timing split for changed fields that save immediately
	 * versus fields that wait for the next restart. Derived from the section's
	 * own field plan; sections without a schedule path never register it.
	 */
	readonly saveTiming?: () => DirtySectionSaveTiming | null;
	/**
	 * Optional: stage this section's current edits on an apply window without
	 * applying them. Only sections whose writes the batch can carry register it.
	 * expectedBatchId and expectedRevision are the open batch the caller
	 * reviewed; a stale one is refused instead of retargeting the batch. silent
	 * keeps a dialog-owned failure inline. A successful stage returns the batch
	 * identity it committed so the caller can stage the next section on the same
	 * batch without an unscoped read.
	 */
	readonly schedule?: (
		window: ScheduleWindowDraft,
		expectedRevision?: number,
		expectedBatchId?: string,
		options?: { silent?: boolean }
	) => Promise<ScheduledStageReceipt | void>;
	/** False when the section has no eligible edits to add to a batch. */
	readonly scheduleReady?: () => boolean;
	/**
	 * Optional: 'next_restart' when this section's pending schedule travels
	 * through the typed Server patch (name or a stop-only runtime field). A new
	 * batch is then locked to Next restart, and an open batch on another window
	 * refuses the append.
	 */
	readonly scheduleWindowPolicy?: () => 'any' | 'next_restart';
	/**
	 * Optional: true when the section still holds a draft that its immediate
	 * save deliberately did not send. The bar must not count that section as
	 * fully saved in its aggregate message.
	 */
	readonly hasPendingSchedule?: () => boolean;
	/**
	 * Optional: the complete unsaved-change flag. It is true for every field
	 * still different from the re-baselined snapshot after a save, including a
	 * non-schedulable stop-only field, an invalid value, or a valid edit typed
	 * while the request was in flight. The bar prefers it over
	 * `hasPendingSchedule`.
	 */
	readonly hasPendingDraft?: () => boolean;
}

interface RegistryState {
	entries: readonly DirtySectionEntry[];
	/** Bumped when a gated action is refused; the bar shakes on each bump. */
	shakeTick: number;
	/**
	 * A section footer can ask the shared bar to open its schedule action
	 * (or append to the open batch) without owning a second dialog instance.
	 */
	scheduleRequest: { tick: number; sectionId: string };
}

const registry = writable<RegistryState>({
	entries: [],
	shakeTick: 0,
	scheduleRequest: { tick: 0, sectionId: '' }
});

/**
 * Per-section work owned by another surface (the bar's stage/append/save run).
 * This lives outside the entry registry so changing it cannot re-run consumers
 * that only react to the registered sections.
 */
const inFlight = writable<Readonly<Record<string, boolean>>>({});

export const dirtySections = {
	/** Idempotent by id: registering a live id replaces the earlier entry. */
	register(entry: DirtySectionEntry): void {
		registry.update((state) => {
			const index = state.entries.findIndex((existing) => existing.id === entry.id);
			if (index === -1) return { ...state, entries: [...state.entries, entry] };
			const entries = [...state.entries];
			entries[index] = entry;
			return { ...state, entries };
		});
	},
	/** Unmount cleanup: the entry stops existing for the bar and the gate. */
	unregister(id: string): void {
		registry.update((state) => ({
			...state,
			entries: state.entries.filter((existing) => existing.id !== id)
		}));
	},
	/** Ask the floating bar to shake (refusal feedback for a gated action). */
	requestShake(): void {
		registry.update((state) => ({ ...state, shakeTick: state.shakeTick + 1 }));
	},
	/**
	 * Ask the floating bar to run its one schedule action for a section:
	 * open the window dialog for a new batch or append to the reviewed batch.
	 */
	requestSchedule(sectionId = ''): void {
		registry.update((state) => ({
			...state,
			scheduleRequest: { tick: state.scheduleRequest.tick + 1, sectionId }
		}));
	},
	/**
	 * Mark a section busy in a surface that is not its own save closure (the
	 * shared bar's stage, append or save-all run). The footer disables its
	 * actions while this is true for its id.
	 */
	setInFlight(id: string, value: boolean): void {
		inFlight.update((current) => (current[id] === value ? current : { ...current, [id]: value }));
	}
};

/** Every registered section, in registration order. Subscribe from the bar. */
export const dirtySectionEntries = derived(registry, ($registry) => $registry.entries);

/** Current shake counter; each bump re-fires the bar's shake animation. */
export const dirtySectionShakeTick = derived(registry, ($registry) => $registry.shakeTick);

/** Latest footer schedule request; the bar handles each tick once. */
export const dirtySectionScheduleRequest = derived(
	registry,
	($registry) => $registry.scheduleRequest
);

/** Per-section in-flight flags owned by another surface. */
export const dirtySectionInFlight = {
	subscribe: inFlight.subscribe
};

/** Labels of the sections that currently hold unsaved edits, read at decision time. */
export function dirtySectionLabels(): string[] {
	return get(registry)
		.entries.filter((entry) => entry.isDirty())
		.map((entry) => entry.label);
}

/** True when any registered section currently holds unsaved edits. */
export function hasDirtySections(): boolean {
	return get(registry).entries.some((entry) => entry.isDirty());
}
