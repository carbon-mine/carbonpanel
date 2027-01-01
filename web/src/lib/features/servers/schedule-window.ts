// SPDX-License-Identifier: MPL-2.0

/** The three windows the scheduler actually publishes. Nothing else is offered. */
export type ScheduleChoice = 'next_restart' | 'at_time' | 'idle';

export interface ScheduleWindowDraft {
	choice: ScheduleChoice;
	/** UTC seconds. Only set for at_time. */
	applyAtUnix: number;
	/** Only set for idle. */
	idleMinutes: number;
}

export const DEFAULT_IDLE_MINUTES = 15;

export function nextRestartWindow(): ScheduleWindowDraft {
	return { choice: 'next_restart', applyAtUnix: 0, idleMinutes: 0 };
}

/** Convert a stored batch window into the dialog's draft shape. */
export function draftFromStoredWindow(
	window: 'next_restart' | 'at_time' | 'idle' | string,
	applyAtUnix: number,
	idleMinutes: number
): ScheduleWindowDraft {
	const choice: ScheduleChoice =
		window === 'at_time' ? 'at_time' : window === 'idle' ? 'idle' : 'next_restart';
	return {
		choice,
		applyAtUnix: choice === 'at_time' ? applyAtUnix : 0,
		idleMinutes: choice === 'idle' ? Math.max(1, idleMinutes || DEFAULT_IDLE_MINUTES) : 0
	};
}

export function scheduleWindowLabel(draft: ScheduleWindowDraft): string {
	switch (draft.choice) {
		case 'at_time':
			return draft.applyAtUnix
				? `At ${new Date(draft.applyAtUnix * 1000).toLocaleString()}`
				: 'Choose a time';
		case 'idle':
			return `After ${draft.idleMinutes} idle ${draft.idleMinutes === 1 ? 'minute' : 'minutes'}`;
		default:
			return 'Next restart';
	}
}

/**
 * The dashboard card's primary fact. A timed window names the local date, time
 * and timezone together; the stored UTC instant stays in the detail line.
 */
export function scheduleWindowHeadline(draft: ScheduleWindowDraft): string {
	switch (draft.choice) {
		case 'at_time':
			if (!draft.applyAtUnix) return 'Choose a time';
			return new Intl.DateTimeFormat(undefined, {
				weekday: 'short',
				year: 'numeric',
				month: 'short',
				day: 'numeric',
				hour: 'numeric',
				minute: '2-digit',
				timeZoneName: 'short'
			}).format(new Date(draft.applyAtUnix * 1000));
		case 'idle':
			return 'When empty';
		default:
			return 'Next restart';
	}
}

/** Supporting sentence under the dashboard card's primary window fact. */
export function scheduleWindowDetail(draft: ScheduleWindowDraft): string {
	switch (draft.choice) {
		case 'at_time':
			return draft.applyAtUnix
				? `Local time with timezone. Stored as UTC: ${utcDateTimeLabel(draft.applyAtUnix)}.`
				: 'Pick a local date and time for this schedule.';
		case 'idle':
			return `After ${draft.idleMinutes} idle ${
				draft.idleMinutes === 1 ? 'minute' : 'minutes'
			}. A player joining resets the wait.`;
		default:
			return 'Applies with the next start or restart.';
	}
}

/** Local datetime input value for the stored UTC instant. */
export function localDateTimeValue(unix: number): string {
	if (!unix) return '';
	const when = new Date(unix * 1000);
	const pad = (n: number) => String(n).padStart(2, '0');
	return `${when.getFullYear()}-${pad(when.getMonth() + 1)}-${pad(when.getDate())}T${pad(when.getHours())}:${pad(when.getMinutes())}`;
}

/** UTC label makes the saved instant explicit without hiding the local picker. */
export function utcDateTimeLabel(unix: number): string {
	if (!unix) return '';
	return new Date(unix * 1000).toUTCString();
}

export function unixFromLocalInput(value: string): number {
	if (!value) return 0;
	const when = new Date(value);
	if (Number.isNaN(when.getTime())) return 0;
	return Math.floor(when.getTime() / 1000);
}
