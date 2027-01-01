// SPDX-License-Identifier: MPL-2.0

import test from 'node:test';
import assert from 'node:assert/strict';
import { create } from '@bufbuild/protobuf';
import { ServerStatus } from '$lib/proto/carbonpanel/v1/common_pb';
import { AdditionalPortSchema, DockerOverridesSchema } from '$lib/proto/carbonpanel/v1/common_pb';
import { UpdateServerRequestSchema } from '$lib/proto/carbonpanel/v1/server_pb';
import { snapshotServerForm } from '$lib/components/server-settings-snapshot';
import {
	SCHEDULABLE_RUNTIME_FIELDS,
	SERVER_EDIT_FIELD_RULES,
	SERVER_INT32_MAX,
	applyImmediateSaveToBaseline,
	buildImmediatePatch,
	buildImmediateRequest,
	buildServerScheduleIntent,
	isCachedStopped,
	modLoaderTakesVersion,
	planServerEdit,
	serverEditEligibility,
	serverEditFieldError,
	serverEditRemainingMessage,
	serverScheduleIntentError,
	validateServerMemoryMb,
	type ServerEditField
} from './server-edit-intent';

function baseForm() {
	return create(UpdateServerRequestSchema, {
		id: 'srv-1',
		name: 'alpha',
		description: 'a server',
		port: 25565,
		maxPlayers: 20,
		memory: 4096,
		modLoader: 'fabric',
		mcVersion: '1.21.1',
		loaderVersion: '0.16.5',
		dockerImage: 'image:one',
		autoStart: true,
		detached: false,
		tpsCommand: '',
		autoHibernate: false,
		idleTimeoutMinutes: 0,
		autoDeepSleep: false,
		deepSleepTimeoutMinutes: 0
	});
}

const stopped = { cachedStopped: true };
const active = { cachedStopped: false };

test('only the cached STOPPED status selects the stopped plan', () => {
	assert.equal(isCachedStopped(ServerStatus.STOPPED, ServerStatus.STOPPED), true);
	for (const status of [
		ServerStatus.UNSPECIFIED,
		ServerStatus.RUNNING,
		ServerStatus.PAUSED,
		ServerStatus.DEEPSLEEP,
		ServerStatus.STOPPING,
		ServerStatus.RESTARTING,
		ServerStatus.ERROR
	] as const) {
		assert.equal(
			isCachedStopped(status, ServerStatus.STOPPED),
			false,
			`status ${ServerStatus[status]} is not a cached stop`
		);
	}
});

test('a stale cached STOPPED still selects the stopped plan; the backend re-checks admission', () => {
	const baseline = baseForm();
	const form = snapshotServerForm(baseline);
	form.memory = 8192;

	// The UI cannot prove a stop from the cached enum. It keeps the historical
	// whole-form path, and OSS-510's authoritative admission refuses the write
	// if the owning node reports anything but stopped.
	const plan = planServerEdit(form, baseline, { cachedStopped: true });

	assert.equal(plan.cachedStopped, true);
	assert.deepEqual(plan.immediate, ['memory']);
	assert.deepEqual(plan.blocked, []);
	assert.equal(plan.canSchedule, false);
	assert.equal(plan.nextRestartOnly, false, 'a cached stop has no typed schedule window');
});

test('loaders that take a build pin are the only ones that keep Loader Version', () => {
	for (const loader of ['neoforge', 'forge', 'fabric', 'quilt']) {
		assert.equal(modLoaderTakesVersion(loader), true, loader);
	}
	for (const loader of ['vanilla', 'paper', 'spigot', 'bukkit', 'purpur', '']) {
		assert.equal(modLoaderTakesVersion(loader), false, loader);
	}
});

test('the explicit runtime inputs are schedulable; ports and overrides are not', () => {
	for (const field of SCHEDULABLE_RUNTIME_FIELDS) {
		assert.equal(SERVER_EDIT_FIELD_RULES[field].effect, 'runtime', field);
		assert.equal(SERVER_EDIT_FIELD_RULES[field].schedulable, true, field);
		assert.equal(SERVER_EDIT_FIELD_RULES[field].nextRestartOnly, true, field);
	}
	assert.equal(SERVER_EDIT_FIELD_RULES.memory.schedulable, true, 'memory joins the typed patch');
	for (const field of ['port', 'maxPlayers', 'additionalPorts', 'dockerOverrides']) {
		assert.equal(SERVER_EDIT_FIELD_RULES[field as ServerEditField].effect, 'stopped-only', field);
		assert.equal(SERVER_EDIT_FIELD_RULES[field as ServerEditField].schedulable, false, field);
	}
	assert.equal(
		SERVER_EDIT_FIELD_RULES.name.schedulable,
		true,
		'the reported rename can be scheduled'
	);
	assert.equal(
		SERVER_EDIT_FIELD_RULES.name.nextRestartOnly,
		true,
		'a scheduled name waits for the typed patch window'
	);
	assert.equal(SERVER_EDIT_FIELD_RULES.description.schedulable, false);
	assert.equal(SERVER_EDIT_FIELD_RULES.description.nextRestartOnly, false);
	for (const field of ['port', 'maxPlayers', 'additionalPorts', 'dockerOverrides'] as const) {
		assert.equal(SERVER_EDIT_FIELD_RULES[field].nextRestartOnly, false, field);
	}
	for (const field of [
		'autoStart',
		'detached',
		'tpsCommand',
		'autoHibernate',
		'idleTimeoutMinutes',
		'autoDeepSleep',
		'deepSleepTimeoutMinutes'
	] as const) {
		assert.equal(SERVER_EDIT_FIELD_RULES[field].effect, 'metadata', field);
		assert.equal(SERVER_EDIT_FIELD_RULES[field].nextRestartOnly, false, field);
	}
});

test('the settings catalog carries nextRestartOnly through the plan, intent and eligibility', () => {
	const baseline = baseForm();
	const form = snapshotServerForm(baseline);
	form.name = 'renamed';
	form.memory = 2048;

	const plan = planServerEdit(form, baseline, active);
	const eligibility = serverEditEligibility(plan);
	const intent = buildServerScheduleIntent(form, baseline, plan);

	assert.equal(plan.nextRestartOnly, true);
	assert.equal(eligibility.nextRestartOnly, true, 'the bar reads the registered decision');
	assert.equal(intent.nextRestartOnly, true);
	assert.deepEqual(
		intent.changes.map((change) => [change.field, change.nextRestartOnly]),
		[
			['name', true],
			['memory', true]
		],
		'each generated change keeps the catalog marker'
	);

	const stoppedPlan = planServerEdit(form, baseline, stopped);
	const stoppedEligibility = serverEditEligibility(stoppedPlan);
	const stoppedIntent = buildServerScheduleIntent(form, baseline, stoppedPlan);
	assert.equal(stoppedPlan.nextRestartOnly, false, 'a stopped server applies directly');
	assert.equal(stoppedEligibility.nextRestartOnly, false);
	assert.equal(stoppedIntent.changes.length, 0);
	assert.equal(stoppedIntent.nextRestartOnly, false);
});

test('stopped keeps the whole historical form save', () => {
	const baseline = baseForm();
	const form = snapshotServerForm(baseline);
	form.name = 'renamed';
	form.memory = 8192;
	form.mcVersion = '1.20.6';

	const plan = planServerEdit(form, baseline, stopped);

	assert.equal(plan.cachedStopped, true);
	assert.deepEqual(plan.immediate, ['name', 'memory', 'mcVersion']);
	assert.deepEqual(plan.schedulable, []);
	assert.deepEqual(plan.blocked, []);
	assert.deepEqual(plan.leftovers, []);
	assert.equal(plan.canSaveImmediately, true);
	assert.equal(plan.canSchedule, false);
	assert.equal(plan.nextRestartOnly, false);
});

test('active runtime-only edits have no immediate or blocked path, only a schedule', () => {
	const baseline = baseForm();
	const form = snapshotServerForm(baseline);
	form.mcVersion = '1.20.6';
	form.loaderVersion = '0.16.4';

	const plan = planServerEdit(form, baseline, active);

	assert.deepEqual(plan.immediate, []);
	assert.deepEqual(plan.schedulable, ['mcVersion', 'loaderVersion']);
	assert.deepEqual(plan.blocked, []);
	assert.equal(plan.canSaveImmediately, false, 'no Apply now path for a stop-only edit');
	assert.equal(plan.canSchedule, true);
	assert.equal(plan.nextRestartOnly, true);
	assert.equal(plan.includesRuntime, true);
});

test('active mixed drafts save only safe metadata and keep the other draft', () => {
	const baseline = baseForm();
	const form = snapshotServerForm(baseline);
	form.name = 'renamed';
	form.description = 'edited';
	form.memory = 8192;
	form.mcVersion = '1.20.6';

	const plan = planServerEdit(form, baseline, active);

	assert.deepEqual(plan.immediate, ['name', 'description']);
	assert.deepEqual(plan.schedulable, ['name', 'memory', 'mcVersion']);
	assert.deepEqual(plan.blocked, []);
	assert.deepEqual(plan.leftovers, ['memory', 'mcVersion']);
	assert.equal(plan.canSaveImmediately, true);
	assert.equal(plan.includesRuntime, true);
	assert.equal(plan.nextRestartOnly, true);
});

test('active name-only edits save immediately or join the typed Next restart schedule', () => {
	const baseline = baseForm();
	const form = snapshotServerForm(baseline);
	form.name = 'renamed';

	const plan = planServerEdit(form, baseline, active);

	assert.deepEqual(plan.immediate, ['name']);
	assert.deepEqual(plan.schedulable, ['name']);
	assert.deepEqual(plan.blocked, []);
	assert.equal(plan.canSaveImmediately, true);
	assert.equal(plan.canSchedule, true);
	assert.equal(plan.includesRuntime, false, 'a name-only schedule never asks for a recreation');
	assert.equal(
		plan.nextRestartOnly,
		true,
		'name travels through the typed patch, whose only window is Next restart'
	);
});

test('the immediate patch sends no unchanged positive max-players or runtime keys', () => {
	const baseline = baseForm();
	const form = snapshotServerForm(baseline);
	form.name = 'renamed';
	form.autoHibernate = true;
	form.idleTimeoutMinutes = 15;
	form.mcVersion = '1.20.6';
	form.memory = 8192;

	const plan = planServerEdit(form, baseline, active);
	const patch = buildImmediatePatch(form, plan);

	assert.equal(patch.id, 'srv-1');
	assert.equal(patch.name, 'renamed');
	assert.equal(patch.maxPlayers, 0, 'an unchanged positive max-players must not recreate');
	assert.equal(patch.memory, 0);
	assert.equal(patch.port, undefined);
	assert.equal(patch.mcVersion, '');
	assert.equal(patch.loaderVersion, undefined);
	assert.equal(patch.modLoader, '');
	assert.equal(patch.dockerImage, '');
	assert.equal(patch.additionalPorts.length, 0);
	assert.equal(patch.autoHibernate, true);
	assert.equal(patch.idleTimeoutMinutes, 15);
});

test('the typed schedule intent carries presence and original values', () => {
	const baseline = baseForm();
	const form = snapshotServerForm(baseline);
	form.name = 'renamed';
	form.mcVersion = '1.20.6';
	form.loaderVersion = ''; // deliberate pin clear, not "not supplied"

	const plan = planServerEdit(form, baseline, active);
	const intent = buildServerScheduleIntent(form, baseline, plan);

	assert.equal(intent.serverId, 'srv-1');
	assert.equal(intent.includesName, true);
	assert.equal(intent.includesRuntime, true);
	assert.deepEqual(
		intent.changes.map((change) => change.field),
		['name', 'mcVersion', 'loaderVersion']
	);
	const pin = intent.changes.find((change) => change.field === 'loaderVersion');
	assert.deepEqual(pin, {
		field: 'loaderVersion',
		label: 'Loader Version',
		nextRestartOnly: true,
		value: '',
		original: '0.16.5'
	});
});

test('a fabric pin switched to vanilla carries an explicit empty loader version', () => {
	const baseline = baseForm();
	const form = snapshotServerForm(baseline);
	form.modLoader = 'vanilla';
	// The component clears the hidden pin when the destination loader takes no
	// version; without this the intent would omit the clear and OSS-510 refuses.
	form.loaderVersion = '';

	const plan = planServerEdit(form, baseline, active);
	const intent = buildServerScheduleIntent(form, baseline, plan);

	assert.deepEqual(
		intent.changes.map((change) => change.field),
		['modLoader', 'loaderVersion']
	);
	assert.equal(
		intent.changes.find((change) => change.field === 'loaderVersion')?.value,
		'',
		'the clear is an explicit empty value, not an absent field'
	);
	assert.equal(
		serverScheduleIntentError(intent),
		'',
		'a deliberate pin clear is not an invalid name'
	);
});

test('a whitespace-only name is refused before scheduling', () => {
	const baseline = baseForm();
	const form = snapshotServerForm(baseline);
	form.name = '   ';

	const plan = planServerEdit(form, baseline, active);
	const intent = buildServerScheduleIntent(form, baseline, plan);

	assert.equal(serverScheduleIntentError(intent), 'Enter a server name before scheduling.');
});

test('memory validation accepts only positive whole int32 megabytes', () => {
	for (const raw of [1, 2048, 2147483647, '1', ' 2045 ', '2147483647']) {
		assert.deepEqual(
			validateServerMemoryMb(raw),
			{ value: typeof raw === 'number' ? raw : Number(raw.trim()), error: '' },
			`${String(raw)} is admissible`
		);
	}

	for (const raw of [
		'',
		'   ',
		'0',
		'-1',
		'+1',
		'1.5',
		'1e3',
		'2147483648',
		'9007199254740993',
		'abc',
		null,
		undefined,
		NaN,
		1.5,
		-1,
		2147483648
	]) {
		const result = validateServerMemoryMb(raw);
		assert.equal(result.value, null, `${String(raw)} is refused`);
		assert.equal(
			result.error,
			'Enter a whole-number Memory (MB) value from 1 to 2147483647 before scheduling.'
		);
	}
});

test('memory schedules the exact MB value and refuses any non-int32 draft', () => {
	const baseline = baseForm();
	const form = snapshotServerForm(baseline);
	form.memory = 2045;

	const plan = planServerEdit(form, baseline, active);
	const intent = buildServerScheduleIntent(form, baseline, plan);

	assert.deepEqual(intent.changes, [
		{
			field: 'memory',
			label: 'Memory',
			nextRestartOnly: true,
			value: '2045',
			original: '4096'
		}
	]);
	assert.equal(serverScheduleIntentError(intent), '');

	for (const invalidValue of [0, -1, 1.5, 2147483648, Number.NaN]) {
		form.memory = invalidValue;
		const invalidPlan = planServerEdit(form, baseline, active);
		const invalid = buildServerScheduleIntent(form, baseline, invalidPlan);
		assert.equal(
			serverScheduleIntentError(invalid),
			'Enter a whole-number Memory (MB) value from 1 to 2147483647 before scheduling.',
			`${String(invalidValue)} is refused`
		);
		assert.equal(
			serverEditEligibility(invalidPlan, form).reason,
			'Enter a whole-number Memory (MB) value from 1 to 2147483647 before scheduling.',
			'the bar names the memory validation instead of suggesting an impossible schedule'
		);
	}
});

test('an immediate save re-baselines only the sent fields', () => {
	const baseline = baseForm();
	const form = snapshotServerForm(baseline);
	form.name = 'renamed';
	form.memory = 8192;
	const plan = planServerEdit(form, baseline, active);
	const sent = snapshotServerForm(form);

	const next = applyImmediateSaveToBaseline(baseline, sent, plan.immediate);

	assert.equal(next.name, 'renamed');
	assert.equal(next.memory, 4096, 'the unsent runtime draft stays dirty');
	assert.equal(next.mcVersion, '1.21.1');
});

test('active description plus memory saves the description and keeps memory schedulable', () => {
	const baseline = baseForm();
	const form = snapshotServerForm(baseline);
	form.description = 'edited description';
	form.memory = 8192;

	const plan = planServerEdit(form, baseline, active);
	const eligibility = serverEditEligibility(plan);
	const request = buildImmediateRequest(form, baseline, plan);

	assert.deepEqual(plan.immediate, ['description']);
	assert.deepEqual(plan.invalid, []);
	assert.deepEqual(plan.leftovers, ['memory']);
	assert.deepEqual(plan.blocked, []);
	assert.equal(eligibility.canSave, true);
	assert.equal(eligibility.partial, true, 'the same section still has an unsent memory draft');
	assert.equal(eligibility.reason, 'Schedule the remaining changes for the next restart.');
	assert.equal(request.description, 'edited description');
	assert.equal(request.memory, 0, 'the runtime draft is never in the immediate request');
});

test('a blank name is excluded while a valid description in the same section still saves', () => {
	const baseline = baseForm();
	const form = snapshotServerForm(baseline);
	form.name = '   ';
	form.description = 'edited description';

	const plan = planServerEdit(form, baseline, active);
	const eligibility = serverEditEligibility(plan);
	const sent = buildImmediateRequest(form, baseline, plan);

	assert.deepEqual(plan.immediate, ['description']);
	assert.deepEqual(plan.invalid, ['name']);
	assert.equal(plan.leftovers.includes('name'), true);
	assert.equal(eligibility.canSave, true);
	assert.equal(eligibility.partial, true);
	assert.equal(eligibility.reason, 'Enter a server name before saving.');
	assert.equal(sent.name, '', 'the blank name is not sent');
	assert.equal(sent.description, 'edited description');
});

test('a section with only a blank name has no immediate write and an exact reason', () => {
	const baseline = baseForm();
	const form = snapshotServerForm(baseline);
	form.name = '   ';

	const plan = planServerEdit(form, baseline, active);
	const eligibility = serverEditEligibility(plan);

	assert.deepEqual(plan.immediate, []);
	assert.deepEqual(plan.invalid, ['name']);
	assert.equal(plan.canSaveImmediately, false);
	assert.deepEqual(eligibility, {
		canSave: false,
		partial: true,
		reason: 'Enter a server name before saving.',
		nextRestartOnly: true
	});
});

test('inline field validation is not repeated while other excluded reasons remain', () => {
	const baseline = baseForm();
	const form = snapshotServerForm(baseline);
	form.name = '   ';
	form.memory = 2045;

	const plan = planServerEdit(form, baseline, active);
	const withInline = serverEditEligibility(plan, form, { inlineFields: ['name'] });

	assert.deepEqual(plan.invalid, ['name']);
	assert.deepEqual(plan.leftovers, ['name', 'memory']);
	assert.equal(withInline.partial, true);
	assert.doesNotMatch(
		withInline.reason,
		/Enter a server name/i,
		'the inline control already announced the name error'
	);
	assert.equal(
		withInline.reason,
		'Schedule the remaining changes for the next restart.',
		'the still-excluded memory draft keeps its own actionable reason'
	);

	const nameOnly = snapshotServerForm(baseline);
	nameOnly.name = '   ';
	const nameOnlyPlan = planServerEdit(nameOnly, baseline, active);
	assert.equal(
		serverEditEligibility(nameOnlyPlan, nameOnly, { inlineFields: ['name'] }).reason,
		'',
		'an inline-only validation has no duplicate footer prose'
	);
});

test('a deliberate description clear is explicit and immediate', () => {
	const baseline = baseForm();
	const form = snapshotServerForm(baseline);
	form.description = '';

	const plan = planServerEdit(form, baseline, active);
	const eligibility = serverEditEligibility(plan);
	const request = buildImmediateRequest(form, baseline, plan);

	assert.deepEqual(plan.immediate, ['description']);
	assert.deepEqual(plan.invalid, []);
	assert.equal(eligibility.canSave, true);
	assert.equal(eligibility.reason, '');
	assert.equal(request.description, '');
	assert.equal(
		request.clearDescription,
		true,
		'the empty description is a real clear, not an omitted field'
	);
});

test('stopped runtime fields stay immediate while an invalid name in the same draft is excluded', () => {
	const baseline = baseForm();
	const form = snapshotServerForm(baseline);
	form.name = '   ';
	form.memory = 8192;

	const plan = planServerEdit(form, baseline, stopped);
	const request = buildImmediateRequest(form, baseline, plan);

	assert.deepEqual(plan.immediate, ['memory']);
	assert.deepEqual(plan.invalid, ['name']);
	assert.equal(plan.canSaveImmediately, true);
	assert.equal(plan.leftovers.includes('name'), true);
	assert.equal(request.memory, 8192, 'a confirmed-stopped runtime edit keeps its immediate path');
	assert.equal(request.name, '', 'the invalid name is not sent');
});

test('numeric sentinels stay excluded while an explicit last-port clear writes', () => {
	const baseline = baseForm();
	baseline.additionalPorts = [
		create(AdditionalPortSchema, {
			name: 'map',
			containerPort: 8100,
			hostPort: 28100,
			protocol: 'tcp',
			exposePublic: true
		})
	];
	const form = snapshotServerForm(baseline);
	form.port = undefined;
	form.memory = 0;
	form.additionalPorts = [];

	assert.equal(
		serverEditFieldError('port', form),
		'Enter a Port between 1 and 65535 before saving.'
	);
	assert.equal(
		serverEditFieldError('memory', form),
		'Enter a whole-number Memory (MB) value from 1 to 2147483647 before scheduling.'
	);
	assert.equal(
		serverEditFieldError('additionalPorts', form),
		'',
		'the last port may be removed with the explicit clear flag'
	);

	const plan = planServerEdit(form, baseline, stopped);
	const request = buildImmediateRequest(form, baseline, plan);
	assert.deepEqual(plan.immediate, ['additionalPorts']);
	assert.deepEqual(plan.invalid, ['port', 'memory']);
	assert.equal(serverEditEligibility(plan).canSave, true);
	assert.match(serverEditRemainingMessage(plan), /Port between 1 and 65535/);
	assert.match(serverEditRemainingMessage(plan), /whole-number Memory/);
	assert.doesNotMatch(serverEditRemainingMessage(plan), /Additional Ports/);
	assert.deepEqual(request.additionalPorts, []);
	assert.equal(
		request.clearAdditionalPorts,
		true,
		'removing the last port is an explicit clear, not an omitted list'
	);
});

test('numeric fields accept the signed int32 upper bound and refuse the next value', () => {
	const form = snapshotServerForm(baseForm());
	form.maxPlayers = SERVER_INT32_MAX;
	form.idleTimeoutMinutes = SERVER_INT32_MAX;
	form.deepSleepTimeoutMinutes = SERVER_INT32_MAX;

	assert.equal(serverEditFieldError('maxPlayers', form), '');
	assert.equal(serverEditFieldError('idleTimeoutMinutes', form), '');
	assert.equal(serverEditFieldError('deepSleepTimeoutMinutes', form), '');

	for (const value of [SERVER_INT32_MAX + 1, Number.MAX_SAFE_INTEGER, -1, 1.5]) {
		form.maxPlayers = value;
		form.idleTimeoutMinutes = value;
		form.deepSleepTimeoutMinutes = value;
		assert.match(
			serverEditFieldError('maxPlayers', form),
			/from 1 to 2147483647/,
			`${value} is not a positive int32 Max Players`
		);
		assert.match(
			serverEditFieldError('idleTimeoutMinutes', form),
			/between 0 and 2147483647/,
			`${value} is not a non-negative int32 freeze timeout`
		);
		assert.match(
			serverEditFieldError('deepSleepTimeoutMinutes', form),
			/between 0 and 2147483647/,
			`${value} is not a non-negative int32 deep-sleep timeout`
		);
	}
});

test('zero timeout drafts stay valid and are written explicitly as zero', () => {
	const baseline = baseForm();
	baseline.idleTimeoutMinutes = 10;
	baseline.deepSleepTimeoutMinutes = 30;
	const form = snapshotServerForm(baseline);
	form.idleTimeoutMinutes = 0;
	form.deepSleepTimeoutMinutes = 0;

	const stoppedPlan = planServerEdit(form, baseline, stopped);
	assert.deepEqual(stoppedPlan.immediate, ['idleTimeoutMinutes', 'deepSleepTimeoutMinutes']);
	assert.deepEqual(stoppedPlan.invalid, []);
	const stoppedRequest = buildImmediateRequest(form, baseline, stoppedPlan);
	assert.equal(stoppedRequest.idleTimeoutMinutes, 0);
	assert.equal(stoppedRequest.deepSleepTimeoutMinutes, 0);

	const activePlan = planServerEdit(form, baseline, active);
	assert.deepEqual(activePlan.immediate, ['idleTimeoutMinutes', 'deepSleepTimeoutMinutes']);
	const activePatch = buildImmediatePatch(form, activePlan);
	assert.equal(activePatch.idleTimeoutMinutes, 0, 'zero is a real value, not an omitted field');
	assert.equal(activePatch.deepSleepTimeoutMinutes, 0);
});

test('an out-of-int32 numeric draft is excluded while valid peers still write', () => {
	const baseline = baseForm();
	baseline.idleTimeoutMinutes = 10;
	baseline.deepSleepTimeoutMinutes = 30;
	const form = snapshotServerForm(baseline);
	form.name = 'renamed';
	// The control keeps the raw out-of-int32 text but stores this wire-safe
	// sentinel, so a whole-form snapshot can never throw before the plan strips
	// the field.
	form.maxPlayers = -1;
	form.idleTimeoutMinutes = 0;
	form.deepSleepTimeoutMinutes = 0;

	const plan = planServerEdit(form, baseline, stopped);
	const request = buildImmediateRequest(form, baseline, plan);

	assert.deepEqual(plan.immediate, ['name', 'idleTimeoutMinutes', 'deepSleepTimeoutMinutes']);
	assert.deepEqual(plan.invalid, ['maxPlayers']);
	assert.equal(request.name, 'renamed');
	assert.equal(request.maxPlayers, 0, 'the unencodable max-players draft never enters the request');
	assert.equal(request.idleTimeoutMinutes, 0, 'a valid zero timeout still writes');
	assert.equal(request.deepSleepTimeoutMinutes, 0);
	assert.match(serverEditRemainingMessage(plan), /Max Players value from 1 to 2147483647/);
});

test('a runtime-only active plan explains the next-restart path without a blanket stop', () => {
	const baseline = baseForm();
	const form = snapshotServerForm(baseline);
	form.memory = 2045;

	const plan = planServerEdit(form, baseline, active);
	const eligibility = serverEditEligibility(plan);

	assert.deepEqual(plan.immediate, []);
	assert.equal(eligibility.canSave, false);
	assert.equal(eligibility.partial, true);
	assert.equal(eligibility.reason, 'Schedule the remaining changes for the next restart.');
	assert.doesNotMatch(eligibility.reason, /stop/i);
});

test('cleared Docker overrides and the last port are both explicit writes', () => {
	const baseline = baseForm();
	baseline.dockerOverrides = create(DockerOverridesSchema, {
		environment: { VIEW_DISTANCE: '12' }
	});
	baseline.additionalPorts = [
		create(AdditionalPortSchema, {
			name: 'map',
			containerPort: 8100,
			hostPort: 28100,
			protocol: 'tcp',
			exposePublic: true
		})
	];
	const form = snapshotServerForm(baseline);
	form.dockerOverrides = undefined;
	form.additionalPorts = [];

	const plan = planServerEdit(form, baseline, stopped);
	const request = buildImmediateRequest(form, baseline, plan);

	assert.equal(serverEditFieldError('dockerOverrides', form), '');
	assert.equal(plan.immediate.includes('dockerOverrides'), true);
	assert.equal(plan.immediate.includes('additionalPorts'), true);
	assert.equal(plan.invalid.includes('additionalPorts'), false);
	assert.ok(request.dockerOverrides, 'the clear is sent as an empty message');
	assert.deepEqual(request.dockerOverrides.environment, {});
	assert.deepEqual(request.additionalPorts, []);
	assert.equal(request.clearAdditionalPorts, true);
});
