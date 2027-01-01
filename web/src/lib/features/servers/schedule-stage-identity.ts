// SPDX-License-Identifier: MPL-2.0

/**
 * OSS-505: continue a multi-section stage on the batch identity the successful
 * mutation acknowledged.
 *
 * A first stage of a new batch returns the batch it created. Passing the
 * original empty reviewed identity to the next section would make the backend
 * refuse it as a batch that appeared after review. A later read is not a safe
 * substitute: another surface could replace the batch between the mutation and
 * that read. This helper only advances on a receipt from the same mutation.
 */

export interface ScheduledStageReceipt {
	readonly batchId: string;
	/** The batch revision committed by the stage; zero when no batch remains. */
	readonly revision: number;
}

/** A stage returned an identity the caller must review before continuing. */
export class ScheduleIdentityError extends Error {
	constructor(message: string) {
		super(message);
		this.name = 'ScheduleIdentityError';
	}
}

export interface StageIdentityStep {
	/** Identity the just-completed stage was addressed to. */
	readonly current: ScheduledStageReceipt;
	/** Identity acknowledged by that stage, if the server returned one. */
	readonly receipt: ScheduledStageReceipt | null | void;
	/** Whether another eligible section still needs this identity. */
	readonly moreRemaining: boolean;
}

/**
 * Return the identity for the next stage, or refuse without sending it.
 *
 * - A first stage may acknowledge the batch it created.
 * - A stage on an open batch may only continue on that same batch, with its
 *   successor revision.
 * - A batch that a mutation closed (for example a full revert) may start a new
 *   batch only when the run itself started with no reviewed batch, or finish a
 *   run whose last stage legitimately emptied the reviewed batch.
 * - A different non-empty id is foreign and is never adopted.
 * - A mixed-version server may omit the receipt. Re-using the reviewed identity
 *   is safe (it can only join that exact batch or be refused), but a first-stage
 *   run cannot invent the new batch id.
 */
export function acknowledgeStageIdentity({
	current,
	receipt,
	moreRemaining
}: StageIdentityStep): ScheduledStageReceipt {
	if (!receipt) {
		if (current.batchId === '' && moreRemaining) {
			throw new ScheduleIdentityError(
				'The server did not return the new scheduled batch identity. Review the scheduled batch before scheduling the remaining changes.'
			);
		}
		return current;
	}
	if (!Number.isSafeInteger(receipt.revision) || receipt.revision < 0) {
		throw new ScheduleIdentityError(
			'The server returned an invalid scheduled batch revision. Review the schedule before retrying.'
		);
	}
	if (receipt.batchId === '') {
		if (receipt.revision !== 0) {
			throw new ScheduleIdentityError(
				'The server returned an invalid scheduled batch revision. Review the schedule before retrying.'
			);
		}
		// A successful final stage may legitimately empty the reviewed batch:
		// staging a runtime value back to its live base removes the last item and
		// closes the batch. Nothing remains to send, so that receipt is success.
		// Before the final stage the next send would need an identity, so refuse.
		if (current.batchId !== '' && moreRemaining) {
			throw new ScheduleIdentityError(
				'The scheduled batch closed while changes were being added. Review the schedule before adding the remaining changes.'
			);
		}
		return { batchId: '', revision: 0 };
	}
	if (current.batchId !== '' && receipt.batchId !== current.batchId) {
		throw new ScheduleIdentityError(
			'The server staged the change on a different scheduled batch. Review the schedule before retrying.'
		);
	}
	if (current.batchId !== '' && receipt.revision < current.revision) {
		throw new ScheduleIdentityError(
			'The server acknowledged an older schedule revision. Review the schedule before retrying.'
		);
	}
	return { batchId: receipt.batchId, revision: receipt.revision };
}
