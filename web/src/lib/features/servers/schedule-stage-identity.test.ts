// SPDX-License-Identifier: MPL-2.0
import test from 'node:test';
import assert from 'node:assert/strict';
import { acknowledgeStageIdentity, ScheduleIdentityError } from './schedule-stage-identity';

test('a first stage continues on the batch the mutation created', () => {
	const identity = acknowledgeStageIdentity({
		current: { batchId: '', revision: 0 },
		receipt: { batchId: 'batch-1', revision: 1 },
		moreRemaining: true
	});
	assert.deepEqual(identity, { batchId: 'batch-1', revision: 1 });
});

test('an open batch accepts a successor revision for the same batch', () => {
	const identity = acknowledgeStageIdentity({
		current: { batchId: 'batch-1', revision: 3 },
		receipt: { batchId: 'batch-1', revision: 4 },
		moreRemaining: true
	});
	assert.deepEqual(identity, { batchId: 'batch-1', revision: 4 });
});

test('a different non-empty batch is foreign and refused', () => {
	assert.throws(
		() =>
			acknowledgeStageIdentity({
				current: { batchId: 'batch-1', revision: 3 },
				receipt: { batchId: 'batch-2', revision: 3 },
				moreRemaining: true
			}),
		(error: unknown) =>
			error instanceof ScheduleIdentityError && /different scheduled batch/.test(error.message)
	);
});

test('an older revision is not adopted', () => {
	assert.throws(
		() =>
			acknowledgeStageIdentity({
				current: { batchId: 'batch-1', revision: 3 },
				receipt: { batchId: 'batch-1', revision: 2 },
				moreRemaining: true
			}),
		(error: unknown) =>
			error instanceof ScheduleIdentityError && /older schedule revision/.test(error.message)
	);
});

test('a closed batch refuses the rest of an append to that batch', () => {
	assert.throws(
		() =>
			acknowledgeStageIdentity({
				current: { batchId: 'batch-1', revision: 3 },
				receipt: { batchId: '', revision: 0 },
				moreRemaining: true
			}),
		(error: unknown) => error instanceof ScheduleIdentityError && /batch closed/.test(error.message)
	);
});

test('a final stage may acknowledge that its mutation closed the reviewed batch', () => {
	const identity = acknowledgeStageIdentity({
		current: { batchId: 'batch-1', revision: 3 },
		receipt: { batchId: '', revision: 0 },
		moreRemaining: false
	});
	assert.deepEqual(identity, { batchId: '', revision: 0 });
});

test('an empty batch id with a revision is invalid at any stage', () => {
	for (const moreRemaining of [true, false]) {
		assert.throws(
			() =>
				acknowledgeStageIdentity({
					current: { batchId: 'batch-1', revision: 3 },
					receipt: { batchId: '', revision: 4 },
					moreRemaining
				}),
			(error: unknown) =>
				error instanceof ScheduleIdentityError &&
				/invalid scheduled batch revision/.test(error.message)
		);
	}
});

test('a final stage still refuses a foreign or older acknowledgement', () => {
	assert.throws(
		() =>
			acknowledgeStageIdentity({
				current: { batchId: 'batch-1', revision: 3 },
				receipt: { batchId: 'batch-2', revision: 3 },
				moreRemaining: false
			}),
		(error: unknown) =>
			error instanceof ScheduleIdentityError && /different scheduled batch/.test(error.message)
	);
	assert.throws(
		() =>
			acknowledgeStageIdentity({
				current: { batchId: 'batch-1', revision: 3 },
				receipt: { batchId: 'batch-1', revision: 2 },
				moreRemaining: false
			}),
		(error: unknown) =>
			error instanceof ScheduleIdentityError && /older schedule revision/.test(error.message)
	);
});

test('a first-batch run may continue after its mutation closed the empty batch', () => {
	const identity = acknowledgeStageIdentity({
		current: { batchId: '', revision: 0 },
		receipt: { batchId: '', revision: 0 },
		moreRemaining: true
	});
	assert.deepEqual(identity, { batchId: '', revision: 0 });
});

test('a mixed-version server that omits a new batch receipt refuses the rest', () => {
	assert.throws(
		() =>
			acknowledgeStageIdentity({
				current: { batchId: '', revision: 0 },
				receipt: undefined,
				moreRemaining: true
			}),
		(error: unknown) =>
			error instanceof ScheduleIdentityError && /did not return the new/.test(error.message)
	);
});

test('an append keeps its reviewed identity when a mixed-version server omits the receipt', () => {
	const identity = acknowledgeStageIdentity({
		current: { batchId: 'batch-1', revision: 3 },
		receipt: undefined,
		moreRemaining: true
	});
	assert.deepEqual(identity, { batchId: 'batch-1', revision: 3 });
});

test('the last stage does not require a receipt just to finish the run', () => {
	const identity = acknowledgeStageIdentity({
		current: { batchId: '', revision: 0 },
		receipt: undefined,
		moreRemaining: false
	});
	assert.deepEqual(identity, { batchId: '', revision: 0 });
});
