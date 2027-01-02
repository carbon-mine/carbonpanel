// SPDX-License-Identifier: MPL-2.0

/**
 * OSS-511: one changed-field intent decision for the Overview settings editor.
 *
 * The Overview form mixes three kinds of writes:
 *
 * - metadata that `UpdateServer` persists without touching the container
 *   (name, description, lifecycle and idle policy), so it is safe to save
 *   immediately while the server is not reported stopped;
 * - stop-only runtime fields that are baked into the container (Minecraft
 *   version, mod loader, loader pin, Docker image, memory), which must be
 *   scheduled while active instead of being applied now;
 * - stop-only fields with no supported scheduling contract (ports, max
 *   players, Docker overrides), which stay as drafts until the operator stops
 *   the server.
 *
 * The classification follows `docs/research/schedulable-operations-matrix.md`
 * and the Stable 2.2 schedule-only design. It deliberately contains no RPC:
 * the section footer and the shared floating bar both read the same plan, and
 * the typed schedule intent is handed to the OSS-510 adapter
 * (`server-field-scheduling.ts`) once that contract is published.
 */

import { create } from '@bufbuild/protobuf';
import type { UpdateServerRequest } from '$lib/proto/carbonpanel/v1/server_pb';
import { UpdateServerRequestSchema } from '$lib/proto/carbonpanel/v1/server_pb';
import {
	dockerOverridesFingerprint,
	serverUpdateRequestForSave,
	snapshotServerForm
} from '$lib/components/server-settings-snapshot';

export const SERVER_EDIT_FIELDS = [
	'name',
	'description',
	'port',
	'maxPlayers',
	'memory',
	'modLoader',
	'mcVersion',
	'loaderVersion',
	'dockerImage',
	'detached',
	'autoStart',
	'tpsCommand',
	'autoHibernate',
	'idleTimeoutMinutes',
	'autoDeepSleep',
	'deepSleepTimeoutMinutes',
	'additionalPorts',
	'dockerOverrides'
] as const;

export type ServerEditField = (typeof SERVER_EDIT_FIELDS)[number];

/** Effect of a changed field on the running container. */
export type ServerEditEffect = 'metadata' | 'runtime' | 'stopped-only';

export interface ServerEditFieldRule {
	/** Human label used by refusal copy and the bar's section chip. */
	readonly label: string;
	/**
	 * metadata: persisted without a container transition.
	 * runtime: baked into the container; schedulable while active.
	 * stopped-only: requires a stopped server and has no schedule path.
	 */
	readonly effect: ServerEditEffect;
	/** True when the field can join a typed Server patch batch. */
	readonly schedulable: boolean;
	/**
	 * True when a scheduled change to this field takes effect only on the next
	 * restart. The generated settings catalog must carry this marker so the
	 * section, the shared bar and the schedule intent cannot drift into an
	 * immediate apply. Every schedulable field uses the typed Server patch,
	 * whose contract admits only Next restart.
	 */
	readonly nextRestartOnly: boolean;
}

export const SERVER_EDIT_FIELD_RULES: Readonly<Record<ServerEditField, ServerEditFieldRule>> = {
	name: { label: 'Server Name', effect: 'metadata', schedulable: true, nextRestartOnly: true },
	description: {
		label: 'Description',
		effect: 'metadata',
		schedulable: false,
		nextRestartOnly: false
	},
	port: { label: 'Port', effect: 'stopped-only', schedulable: false, nextRestartOnly: false },
	maxPlayers: {
		label: 'Max Players',
		effect: 'stopped-only',
		schedulable: false,
		nextRestartOnly: false
	},
	memory: { label: 'Memory', effect: 'runtime', schedulable: true, nextRestartOnly: true },
	modLoader: { label: 'Mod Loader', effect: 'runtime', schedulable: true, nextRestartOnly: true },
	mcVersion: {
		label: 'Minecraft Version',
		effect: 'runtime',
		schedulable: true,
		nextRestartOnly: true
	},
	loaderVersion: {
		label: 'Loader Version',
		effect: 'runtime',
		schedulable: true,
		nextRestartOnly: true
	},
	dockerImage: {
		label: 'Docker Image',
		effect: 'runtime',
		schedulable: true,
		nextRestartOnly: true
	},
	detached: {
		label: 'Detached Mode',
		effect: 'metadata',
		schedulable: false,
		nextRestartOnly: false
	},
	autoStart: {
		label: 'Auto Start',
		effect: 'metadata',
		schedulable: false,
		nextRestartOnly: false
	},
	tpsCommand: {
		label: 'TPS Command',
		effect: 'metadata',
		schedulable: false,
		nextRestartOnly: false
	},
	autoHibernate: {
		label: 'Freeze on Idle',
		effect: 'metadata',
		schedulable: false,
		nextRestartOnly: false
	},
	idleTimeoutMinutes: {
		label: 'Idle minutes before freeze',
		effect: 'metadata',
		schedulable: false,
		nextRestartOnly: false
	},
	autoDeepSleep: {
		label: 'Deep Sleep on Idle',
		effect: 'metadata',
		schedulable: false,
		nextRestartOnly: false
	},
	deepSleepTimeoutMinutes: {
		label: 'Idle minutes before deep sleep',
		effect: 'metadata',
		schedulable: false,
		nextRestartOnly: false
	},
	additionalPorts: {
		label: 'Additional Ports',
		effect: 'stopped-only',
		schedulable: false,
		nextRestartOnly: false
	},
	dockerOverrides: {
		label: 'Docker Overrides',
		effect: 'stopped-only',
		schedulable: false,
		nextRestartOnly: false
	}
};

/** The explicit stop-only runtime inputs from the Stable 2.2 design. */
export const SCHEDULABLE_RUNTIME_FIELDS = [
	'mcVersion',
	'modLoader',
	'loaderVersion',
	'dockerImage',
	'memory'
] as const satisfies readonly ServerEditField[];

export type SchedulableRuntimeField = (typeof SCHEDULABLE_RUNTIME_FIELDS)[number];

/** The optional metadata field that may also join a typed schedule. */
export const SCHEDULABLE_METADATA_FIELDS = ['name'] as const satisfies readonly ServerEditField[];

/**
 * Loaders whose runtime accepts a pinned build. Switching to any other loader
 * hides the pin control, so the form must carry an explicit empty
 * `loaderVersion` to clear the stored pin instead of silently omitting it.
 */
export const VERSIONED_MOD_LOADERS = ['neoforge', 'forge', 'fabric', 'quilt'] as const;

export function modLoaderTakesVersion(loader: string): boolean {
	return (VERSIONED_MOD_LOADERS as readonly string[]).includes(loader);
}

export type SchedulableMetadataField = (typeof SCHEDULABLE_METADATA_FIELDS)[number];

export type SchedulableServerField = SchedulableRuntimeField | SchedulableMetadataField;

export interface ServerEditPlanOptions {
	/**
	 * The cached status says the server is stopped. The panel cannot prove a
	 * stop from this enum alone: the backend re-checks the owning node before
	 * an immediate stop-only write. Every other cached or transitional status
	 * takes the active, fail-closed plan.
	 */
	readonly cachedStopped: boolean;
}

export interface ServerEditPlan {
	readonly cachedStopped: boolean;
	/** Every field whose value differs from the loaded baseline. */
	readonly changed: readonly ServerEditField[];
	/** Fields an immediate request may send under the current status. */
	readonly immediate: readonly ServerEditField[];
	/** Changed fields that may join a typed Server schedule while active. */
	readonly schedulable: readonly ServerEditField[];
	/** Changed fields that need a stopped server and have no schedule path. */
	readonly blocked: readonly ServerEditField[];
	/**
	 * Changed fields excluded from `immediate` because their current value
	 * cannot be encoded as a real write (empty name or a numeric sentinel).
	 * Description and last-port clears use their explicit clear flags instead.
	 */
	readonly invalid: readonly ServerEditField[];
	/** Operator-facing reasons for `invalid` and `blocked`, in field order. */
	readonly problems: readonly ServerEditFieldProblem[];
	/** Immediate save leaves these drafts in place for a later action. */
	readonly leftovers: readonly ServerEditField[];
	/** True when the section or bar can save at least one safe field now. */
	readonly canSaveImmediately: boolean;
	/** True when an active server has a schedulable changed field. */
	readonly canSchedule: boolean;
	/**
	 * True when any schedulable field travels through the typed Server patch.
	 * That contract admits only Next restart, so name joins the runtime fields
	 * even though it never recreates the container.
	 */
	readonly nextRestartOnly: boolean;
	/** True when the schedule intent contains a stop-only runtime field. */
	readonly includesRuntime: boolean;
}

/** A changed field the immediate request must leave out, with operator copy. */
export interface ServerEditFieldProblem {
	readonly field: ServerEditField;
	readonly message: string;
}

/** The register-facing immediate-save decision for one section. */
export interface ServerEditEligibility {
	readonly canSave: boolean;
	readonly partial: boolean;
	readonly reason: string;
	/**
	 * True when this section's pending schedule contains a field that applies
	 * only on the next restart. The shared bar reads this registered decision
	 * instead of re-classifying fields itself, and an open batch on another
	 * window must refuse the append.
	 */
	readonly nextRestartOnly: boolean;
}

function sameSerialized(left: unknown, right: unknown): boolean {
	const serialize = (value: unknown): string | undefined => {
		if (!value) return undefined;
		try {
			return JSON.stringify(value, (_, nested) =>
				typeof nested === 'bigint' ? nested.toString() : nested
			);
		} catch {
			return undefined;
		}
	};
	return serialize(left) === serialize(right);
}

/** True when a single field differs from the loaded baseline. */
export function serverEditFieldChanged(
	field: ServerEditField,
	form: UpdateServerRequest,
	baseline: UpdateServerRequest
): boolean {
	switch (field) {
		case 'additionalPorts':
			return !sameSerialized(form.additionalPorts, baseline.additionalPorts);
		case 'dockerOverrides':
			return (
				dockerOverridesFingerprint(form.dockerOverrides) !==
				dockerOverridesFingerprint(baseline.dockerOverrides)
			);
		default:
			return form[field] !== baseline[field];
	}
}

/**
 * True when the cached status enum says stopped. This is a UI hint only; the
 * backend remains authoritative for admitting a stop-only write.
 */
export function isCachedStopped(status: number, stoppedStatus: number): boolean {
	return status === stoppedStatus;
}

function nonEmpty(value: string | undefined): boolean {
	return (value ?? '').trim() !== '';
}

/**
 * The upper bound of a protobuf signed int32 scalar. Every wire field below
 * that is declared with `int32` (ports, max players, timeouts and memory) must
 * stay inside this range; a larger JavaScript number is not encodable and must
 * stay an editable draft instead of entering a request.
 */
export const SERVER_INT32_MAX = 2147483647;

function isIntegerInRange(value: number | undefined, min: number, max: number): boolean {
	return typeof value === 'number' && Number.isInteger(value) && value >= min && value <= max;
}

/** True when a number is exactly encodable by a protobuf signed int32 field. */
export function isInt32(value: number | undefined): value is number {
	return isIntegerInRange(value, -2147483648, SERVER_INT32_MAX);
}

function isPort(value: number | undefined): boolean {
	return isIntegerInRange(value, 1, 65535);
}

function isPositiveInteger(value: number | undefined): boolean {
	return isIntegerInRange(value, 1, SERVER_INT32_MAX);
}

function isNonNegativeInteger(value: number | undefined): boolean {
	return isIntegerInRange(value, 0, SERVER_INT32_MAX);
}

/**
 * Why a changed field cannot travel in a valid immediate request. The
 * `UpdateServer` wire format uses several sentinels ("absent string",
 * `max_players = 0`, `memory = 0`, an empty description or additional-port
 * list) that mean "leave the stored value alone", so a draft that lands on one
 * of them would be a silent no-op. Description and last-port clears are sent
 * with their explicit clear flags, not as sentinels. Returns an empty string
 * when the value is writable.
 */
export function serverEditFieldError(field: ServerEditField, form: UpdateServerRequest): string {
	switch (field) {
		case 'name':
			return nonEmpty(form.name) ? '' : 'Enter a server name before saving.';
		case 'port':
			return isPort(form.port) ? '' : 'Enter a Port between 1 and 65535 before saving.';
		case 'maxPlayers':
			return isPositiveInteger(form.maxPlayers)
				? ''
				: 'Enter a Max Players value from 1 to 2147483647 before saving.';
		case 'memory':
			// One parser for the raw control, the typed stage and this eligibility:
			// an empty, fractional or out-of-int32 draft keeps its raw text and is
			// never coerced into a different allocation.
			return validateServerMemoryMb(form.memory).error;
		case 'modLoader':
			return nonEmpty(form.modLoader) ? '' : 'Choose a Mod Loader before saving.';
		case 'mcVersion':
			return nonEmpty(form.mcVersion) ? '' : 'Choose a Minecraft Version before saving.';
		case 'dockerImage':
			return nonEmpty(form.dockerImage) ? '' : 'Enter a Docker Image before saving.';
		case 'idleTimeoutMinutes':
			return isNonNegativeInteger(form.idleTimeoutMinutes)
				? ''
				: 'Idle minutes before freeze must be between 0 and 2147483647.';
		case 'deepSleepTimeoutMinutes':
			return isNonNegativeInteger(form.deepSleepTimeoutMinutes)
				? ''
				: 'Idle minutes before deep sleep must be between 0 and 2147483647.';
		default:
			return '';
	}
}

function problemFor(field: ServerEditField, form: UpdateServerRequest): ServerEditFieldProblem[] {
	const message = serverEditFieldError(field, form);
	return message ? [{ field, message }] : [];
}

/**
 * Decide what can be saved now, what must be scheduled and what stays a draft.
 *
 * While the cached status is stopped the whole historical form save remains
 * available, so every changed field is an immediate candidate; otherwise only
 * metadata is. A candidate whose value cannot be encoded as a real write (for
 * example an empty name, a blank description clear, or a numeric sentinel) is
 * excluded from `immediate` and reported in `problems`, so one invalid field
 * never blocks saving a valid one in the same section. The backend still
 * re-checks stop admission for the stopped branch.
 */
export function planServerEdit(
	form: UpdateServerRequest,
	baseline: UpdateServerRequest,
	options: ServerEditPlanOptions
): ServerEditPlan {
	const changed = SERVER_EDIT_FIELDS.filter((field) =>
		serverEditFieldChanged(field, form, baseline)
	);

	if (options.cachedStopped) {
		const immediate: ServerEditField[] = [];
		const invalid: ServerEditField[] = [];
		const problems: ServerEditFieldProblem[] = [];
		for (const field of changed) {
			const fieldProblems = problemFor(field, form);
			if (fieldProblems.length > 0) {
				invalid.push(field);
				problems.push(...fieldProblems);
			} else {
				immediate.push(field);
			}
		}
		return {
			cachedStopped: true,
			changed,
			immediate,
			schedulable: [],
			blocked: [],
			invalid,
			problems,
			leftovers: changed.filter((field) => !immediate.includes(field)),
			canSaveImmediately: immediate.length > 0,
			canSchedule: false,
			nextRestartOnly: false,
			includesRuntime: false
		};
	}

	const immediate: ServerEditField[] = [];
	const schedulable: ServerEditField[] = [];
	const blocked: ServerEditField[] = [];
	const invalid: ServerEditField[] = [];
	const problems: ServerEditFieldProblem[] = [];

	for (const field of changed) {
		const rule = SERVER_EDIT_FIELD_RULES[field];
		if (rule.effect === 'metadata') {
			const fieldProblems = problemFor(field, form);
			if (fieldProblems.length > 0) {
				invalid.push(field);
				problems.push(...fieldProblems);
			} else {
				immediate.push(field);
			}
			if (rule.schedulable) schedulable.push(field);
		} else if (rule.effect === 'runtime' && rule.schedulable) {
			schedulable.push(field);
		} else {
			blocked.push(field);
			problems.push({ field, message: blockedFieldsMessage([field]) });
		}
	}

	const includesRuntime = schedulable.some(
		(field) => SERVER_EDIT_FIELD_RULES[field].effect === 'runtime'
	);

	return {
		cachedStopped: false,
		changed,
		immediate,
		schedulable,
		blocked,
		invalid,
		problems,
		leftovers: changed.filter((field) => !immediate.includes(field)),
		canSaveImmediately: immediate.length > 0,
		canSchedule: schedulable.length > 0,
		// Read the marker from the field catalog rather than assuming it from
		// schedulability: a future schedulable field with a different window
		// must not inherit the Next-restart lock by accident.
		nextRestartOnly: schedulable.some((field) => SERVER_EDIT_FIELD_RULES[field].nextRestartOnly),
		includesRuntime
	};
}

/** Fields whose validation is already shown inline by the owning control. */
export interface ServerEditMessageOptions {
	readonly inlineFields?: readonly ServerEditField[];
}

/**
 * Precise copy for everything an immediate save leaves behind. Invalid fields
 * keep their own message; a schedulable field that is valid but not immediate
 * is pointed at the schedule action. When the current form is supplied, a
 * schedulable value that cannot be staged (for example non-positive memory) is
 * named instead of suggesting the schedule action.
 *
 * `inlineFields` names validation the control already announces itself. Those
 * problems are omitted so the same sentence is not repeated in the section
 * footer or the bar, while every other excluded field keeps its reason.
 */
export function serverEditRemainingMessage(
	plan: ServerEditPlan,
	form?: UpdateServerRequest,
	options: ServerEditMessageOptions = {}
): string {
	const inline = new Set(options.inlineFields ?? []);
	const messages = plan.problems
		.filter((problem) => !inline.has(problem.field))
		.map((problem) => problem.message);
	const schedulableInvalid = form
		? plan.schedulable.some(
				(field) =>
					!plan.invalid.includes(field) &&
					(field === 'name'
						? !nonEmpty(form.name)
						: field === 'memory'
							? validateServerMemoryMb(form.memory).value === null
							: false)
			)
		: false;
	if (form) {
		if (
			plan.schedulable.includes('name') &&
			!plan.invalid.includes('name') &&
			!nonEmpty(form.name)
		) {
			messages.push('Enter a server name before scheduling.');
		}
		if (plan.schedulable.includes('memory') && !plan.invalid.includes('memory')) {
			const memoryError = validateServerMemoryMb(form.memory).error;
			if (memoryError) messages.push(memoryError);
		}
	}
	const invalidSchedulable = plan.invalid.some(
		(field) => !inline.has(field) && plan.schedulable.includes(field)
	);
	const schedulableLeft = plan.schedulable.some(
		(field) => !plan.immediate.includes(field) && !plan.invalid.includes(field)
	);
	if (schedulableLeft && !invalidSchedulable && !schedulableInvalid) {
		messages.push('Schedule the remaining changes for the next restart.');
	}
	return [...new Set(messages)].join(' ');
}

/** One register-facing decision for the section footer and the shared bar. */
export function serverEditEligibility(
	plan: ServerEditPlan,
	form?: UpdateServerRequest,
	options: ServerEditMessageOptions = {}
): ServerEditEligibility {
	return {
		canSave: plan.canSaveImmediately,
		partial: plan.leftovers.length > 0,
		reason: serverEditRemainingMessage(plan, form, options),
		nextRestartOnly: plan.nextRestartOnly
	};
}

export function fieldLabels(fields: readonly ServerEditField[]): string[] {
	return fields.map((field) => SERVER_EDIT_FIELD_RULES[field].label);
}

/** Operator-facing sentence naming the drafts that still need a stop. */
export function blockedFieldsMessage(fields: readonly ServerEditField[]): string {
	const labels = fieldLabels(fields);
	if (labels.length === 0) return '';
	const list = labels.join(', ');
	return `Stop the server to apply ${list}. ${labels.length === 1 ? 'It is' : 'They are'} kept in this draft.`;
}

/**
 * A partial `UpdateServerRequest` carrying only changed metadata.
 *
 * The active path must not repeat an unchanged positive `maxPlayers`, port or
 * memory: those fields still trigger a container recreation on the immediate
 * endpoint, and `max_players` is unconditional there. Unchanged runtime fields
 * are omitted too. `id` is always present.
 */
export function buildImmediatePatch(
	form: UpdateServerRequest,
	plan: ServerEditPlan
): UpdateServerRequest {
	const includes = (field: ServerEditField) => plan.immediate.includes(field);
	return create(UpdateServerRequestSchema, {
		id: form.id,
		name: includes('name') ? form.name : '',
		description: includes('description') ? form.description : '',
		// An empty description is a deliberate clear only with its presence flag.
		clearDescription: includes('description') && form.description === '',
		port: includes('port') ? form.port : undefined,
		// max_players is not optional on the wire; zero means "leave it as is".
		maxPlayers: 0,
		memory: 0,
		modLoader: '',
		mcVersion: '',
		dockerImage: '',
		autoStart: includes('autoStart') ? form.autoStart : undefined,
		detached: includes('detached') ? form.detached : undefined,
		tpsCommand: includes('tpsCommand') ? form.tpsCommand : undefined,
		modpackId: '',
		modpackVersionId: '',
		additionalPorts: [],
		dockerOverrides: undefined,
		autoHibernate: includes('autoHibernate') ? form.autoHibernate : undefined,
		idleTimeoutMinutes: includes('idleTimeoutMinutes') ? form.idleTimeoutMinutes : undefined,
		autoDeepSleep: includes('autoDeepSleep') ? form.autoDeepSleep : undefined,
		deepSleepTimeoutMinutes: includes('deepSleepTimeoutMinutes')
			? form.deepSleepTimeoutMinutes
			: undefined,
		loaderVersion: undefined
	});
}

/**
 * The immediate request for either branch. The active branch sends only the
 * safe metadata subset. The stopped branch keeps the historical whole-form
 * diff, then strips every field the plan excluded so an invalid no-op value is
 * never sent alongside a valid one.
 */
export function buildImmediateRequest(
	form: UpdateServerRequest,
	baseline: UpdateServerRequest,
	plan: ServerEditPlan
): UpdateServerRequest {
	if (!plan.cachedStopped) return buildImmediatePatch(form, plan);

	const request = serverUpdateRequestForSave(form, baseline);
	const includes = (field: ServerEditField) => plan.immediate.includes(field);
	if (!includes('name')) request.name = '';
	if (!includes('description')) {
		request.description = '';
		request.clearDescription = false;
	}
	if (!includes('port')) request.port = undefined;
	if (!includes('maxPlayers')) request.maxPlayers = 0;
	if (!includes('memory')) request.memory = 0;
	if (!includes('modLoader')) request.modLoader = '';
	if (!includes('mcVersion')) request.mcVersion = '';
	if (!includes('loaderVersion')) request.loaderVersion = undefined;
	if (!includes('dockerImage')) request.dockerImage = '';
	if (!includes('autoStart')) request.autoStart = undefined;
	if (!includes('detached')) request.detached = undefined;
	if (!includes('tpsCommand')) request.tpsCommand = undefined;
	if (!includes('autoHibernate')) request.autoHibernate = undefined;
	if (!includes('idleTimeoutMinutes')) request.idleTimeoutMinutes = undefined;
	if (!includes('autoDeepSleep')) request.autoDeepSleep = undefined;
	if (!includes('deepSleepTimeoutMinutes')) request.deepSleepTimeoutMinutes = undefined;
	if (!includes('additionalPorts')) {
		request.additionalPorts = [];
		request.clearAdditionalPorts = false;
	}
	if (!includes('dockerOverrides')) request.dockerOverrides = undefined;
	return request;
}

export interface ScheduledServerFieldChange {
	readonly field: SchedulableServerField;
	readonly label: string;
	/**
	 * Copied from the settings catalog for this field. A change marked here
	 * must never be sent through an immediate save.
	 */
	readonly nextRestartOnly: boolean;
	/** The value to publish. An empty string is a deliberate clear. */
	readonly value: string;
	/** The loaded value the operator reviewed; sent for compare-and-set. */
	readonly original: string;
}

/**
 * The typed Server patch intent for the OSS-510 contract. Field presence is
 * explicit: a change that is absent from `changes` is not part of the patch.
 * A loader pin clear is represented by `value: ''` with its original pin, so
 * it can never be confused with "field not supplied".
 */
export interface ServerScheduleIntent {
	readonly serverId: string;
	readonly changes: readonly ScheduledServerFieldChange[];
	readonly includesName: boolean;
	readonly includesRuntime: boolean;
	/** True when any reviewed change applies only on the next restart. */
	readonly nextRestartOnly: boolean;
}

export function buildServerScheduleIntent(
	form: UpdateServerRequest,
	baseline: UpdateServerRequest,
	plan: ServerEditPlan
): ServerScheduleIntent {
	const changes: ScheduledServerFieldChange[] = [];
	for (const field of plan.schedulable) {
		if (
			field !== 'name' &&
			!SCHEDULABLE_RUNTIME_FIELDS.includes(field as SchedulableRuntimeField)
		) {
			continue;
		}
		const rule = SERVER_EDIT_FIELD_RULES[field];
		changes.push({
			field: field as SchedulableServerField,
			label: rule.label,
			nextRestartOnly: rule.nextRestartOnly,
			value: String(form[field] ?? ''),
			original: String(baseline[field] ?? '')
		});
	}
	return {
		serverId: form.id,
		changes,
		includesName: changes.some((change) => change.field === 'name'),
		includesRuntime: changes.some(
			(change) => SERVER_EDIT_FIELD_RULES[change.field].effect === 'runtime'
		),
		nextRestartOnly: changes.some((change) => change.nextRestartOnly)
	};
}

/**
 * The typed Server patch stores memory in MiB as a proto int32. These bounds
 * are the complete admissible range, not a recommendation.
 */
export const SERVER_MEMORY_MIN_MB = 1;
export const SERVER_MEMORY_MAX_MB = SERVER_INT32_MAX;
export const SERVER_MEMORY_INPUT_ERROR =
	'Enter a whole-number Memory (MB) value from 1 to 2147483647 before scheduling.';

export interface ServerMemoryValidation {
	/** The parsed allocation, or null when the raw draft is inadmissible. */
	readonly value: number | null;
	/** Operator-facing reason; empty only when the value is usable. */
	readonly error: string;
}

/**
 * The single parser for the raw Memory (MB) control and the typed patch.
 *
 * The wire field is an int32, so an empty, fractional, negative, exponent,
 * non-numeric or out-of-range draft must never be coerced or truncated into a
 * different allocation. Accept only a positive base-10 whole number from 1 to
 * 2147483647; a number is accepted when it is already a safe integer in range.
 * Callers keep the operator's raw text and show `error` instead of rewriting it.
 */
export function validateServerMemoryMb(raw: unknown): ServerMemoryValidation {
	let value: number;
	if (typeof raw === 'number') {
		value = raw;
	} else if (typeof raw === 'string' && /^\d+$/.test(raw.trim())) {
		value = Number(raw.trim());
	} else {
		return { value: null, error: SERVER_MEMORY_INPUT_ERROR };
	}
	if (
		!Number.isSafeInteger(value) ||
		value < SERVER_MEMORY_MIN_MB ||
		value > SERVER_MEMORY_MAX_MB
	) {
		return { value: null, error: SERVER_MEMORY_INPUT_ERROR };
	}
	return { value, error: '' };
}

/**
 * A typed schedule cannot publish an empty display name or a memory draft that
 * is not a positive whole int32; refuse them in the editor before the typed
 * service does. An absent name or memory field is fine.
 */
export function serverScheduleIntentError(intent: ServerScheduleIntent): string {
	const name = intent.changes.find((change) => change.field === 'name');
	if (name && name.value.trim() === '') return 'Enter a server name before scheduling.';
	const memory = intent.changes.find((change) => change.field === 'memory');
	if (memory) {
		const error = validateServerMemoryMb(memory.value).error;
		if (error) return error;
	}
	return '';
}

/**
 * Re-baseline exactly the fields an immediate save sent, so edits made while
 * the request was in flight stay dirty and unsent drafts are not cleaned.
 */
export function applyImmediateSaveToBaseline(
	baseline: UpdateServerRequest,
	sent: UpdateServerRequest,
	fields: readonly ServerEditField[]
): UpdateServerRequest {
	const next = snapshotServerForm(baseline);
	for (const field of fields) {
		switch (field) {
			case 'name':
				next.name = sent.name;
				break;
			case 'description':
				next.description = sent.description;
				break;
			case 'port':
				next.port = sent.port;
				break;
			case 'maxPlayers':
				next.maxPlayers = sent.maxPlayers;
				break;
			case 'memory':
				next.memory = sent.memory;
				break;
			case 'modLoader':
				next.modLoader = sent.modLoader;
				break;
			case 'mcVersion':
				next.mcVersion = sent.mcVersion;
				break;
			case 'loaderVersion':
				next.loaderVersion = sent.loaderVersion;
				break;
			case 'dockerImage':
				next.dockerImage = sent.dockerImage;
				break;
			case 'detached':
				next.detached = sent.detached;
				break;
			case 'autoStart':
				next.autoStart = sent.autoStart;
				break;
			case 'tpsCommand':
				next.tpsCommand = sent.tpsCommand;
				break;
			case 'autoHibernate':
				next.autoHibernate = sent.autoHibernate;
				break;
			case 'idleTimeoutMinutes':
				next.idleTimeoutMinutes = sent.idleTimeoutMinutes;
				break;
			case 'autoDeepSleep':
				next.autoDeepSleep = sent.autoDeepSleep;
				break;
			case 'deepSleepTimeoutMinutes':
				next.deepSleepTimeoutMinutes = sent.deepSleepTimeoutMinutes;
				break;
			case 'additionalPorts':
				next.additionalPorts = sent.additionalPorts;
				break;
			case 'dockerOverrides':
				next.dockerOverrides = sent.dockerOverrides;
				break;
		}
	}
	return next;
}

/**
 * Re-baseline exactly the scheduled fields after a successful stage. The
 * section stays reactive to edits typed while staging was in flight.
 */
export function applyScheduleToBaseline(
	baseline: UpdateServerRequest,
	sent: UpdateServerRequest,
	intent: ServerScheduleIntent
): UpdateServerRequest {
	return applyImmediateSaveToBaseline(
		baseline,
		sent,
		intent.changes.map((change) => change.field as ServerEditField)
	);
}
