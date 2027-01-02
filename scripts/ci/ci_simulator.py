# SPDX-License-Identifier: MPL-2.0
"""Offline PR queue forecasts, not a workflow selector. See docs/research/ci-simulator.md."""

import argparse
import csv
from dataclasses import asdict, dataclass
import json
from pathlib import Path
from statistics import mean, median


TIMINGS = Path(__file__).with_name('testdata') / 'ci_timings.csv'
TRAIN = [('53149802894', str(n)) for n in (1, 2, 3)]
CONTROL = ('53147495907', '1')
GATE = 'merge-queue-gate'
RACE = ('packages', 'services-1', 'services-2')
WINDOWS = ('test-windows-compile', 'test-windows-files')
EXTERNAL = {'lint-backend', 'mcp-coverage', 'test-windows-compile'}
CHROMIUM = 'test-frontend-a11y'
CROSS_ENGINE = 'test-frontend-a11y-cross-engine'
WORKLOADS = ('full', 'eligible', 'mixed', 'presentation')


@dataclass
class Job:
    replica: int  # zero denotes unrelated work
    name: str
    seconds: int
    pool: str = 'hosted'
    needs: tuple[str, ...] = ()
    created: int = 0
    fails: bool = False
    ready: int | None = None
    start: int | None = None
    end: int | None = None
    result: str | None = None

    @property
    def wait(self):
        if self.start is not None and self.ready is not None:
            return self.start - self.ready
        return None


def simulate(jobs, capacity, cancellations=None):
    """Schedule in place. Ties use input order; completion wins a cancellation tie."""
    cancellations = cancellations or {}
    index = {(j.replica, j.name): j for j in jobs}
    if len(index) != len(jobs) or any(j.seconds <= 0 or capacity.get(j.pool, 0) <= 0 for j in jobs):
        raise ValueError('expected unique jobs and positive durations and capacities')
    now = 0
    while True:
        free = capacity.copy()
        events = []
        for j in jobs:
            if j.result:
                continue
            cancel = cancellations.get(j.replica)
            if j.end == now:
                j.result = 'failed' if j.fails else 'success'
            elif cancel == now:
                j.result, j.end = 'cancelled', now
            elif j.start is not None:
                free[j.pool] -= 1
                events.append(j.end)
            elif j.created > now:
                events.append(j.created)

        # Propagate skipped dependants before evaluating the always-run gate.
        changed = True
        while changed:
            changed = False
            for j in jobs:
                if j.result or j.ready is not None or j.created > now:
                    continue
                parents = [index[j.replica, name] for name in j.needs]
                if any(not p.result for p in parents):
                    continue
                if any(p.result != 'success' for p in parents):
                    if j.name != GATE:
                        j.result, j.end = 'skipped', now
                        changed = True
                        continue
                    j.fails = True
                j.ready = now

        queue = [j for j in jobs if not j.result and j.ready is not None and j.start is None]
        for j in sorted(queue, key=lambda j: j.ready):
            if free[j.pool]:
                free[j.pool] -= 1
                j.start, j.end = now, now + j.seconds
                events.append(j.end)
        if all(j.result for j in jobs):
            return
        if not events:
            raise ValueError('blocked dependency cycle')
        now = min(events + [t for t in cancellations.values() if t > now])


def graph(durations, replica=1, arrival=0, external=True):
    """Expanded PR needs at 1a22c9adb; the gate joins every selected matrix child."""
    jobs = []
    for name in sorted(durations):
        seconds = durations[name]
        if name == GATE:
            continue
        scoped = name in WINDOWS or name.startswith(('packages', 'services-'))
        pool = 'external' if external and name in EXTERNAL else 'hosted'
        jobs.append(Job(replica, name, seconds, pool, ('scope',) if scoped else (), arrival))
    jobs.append(Job(replica, GATE, durations[GATE], 'hosted', tuple(j.name for j in jobs), arrival))
    return jobs


def observations():
    attempts = {key: {} for key in [*TRAIN, CONTROL]}
    with TIMINGS.open(newline='', encoding='utf-8') as source:
        for row in csv.DictReader(source):
            attempt = attempts[row['run'], row['attempt']]
            name = row['job']
            times = tuple(int(row[k]) for k in ('created', 'start', 'end'))
            if row['runner'] not in {'ubuntu-latest', 'ubuntu-24.04', 'windows-latest'}:
                raise ValueError('expected hosted baseline')
            if name in attempt or not 0 <= times[0] <= times[1] < times[2]:
                raise ValueError(f'invalid observation: {row}')
            attempt[name] = times
    names = attempts[TRAIN[0]].keys()
    if len(names) != 20 or any(a.keys() != names for a in attempts.values()):
        raise ValueError('incomplete baseline inventory')
    durations = {name: median(attempts[key][name][2] - attempts[key][name][1] for key in TRAIN)
                 for name in names}
    traces = {}
    for key, attempt in attempts.items():
        jobs = graph(durations, external=False)
        for j in jobs:
            j.created, j.start, j.end = attempt[j.name]
            j.ready = max([j.created] + [attempt[n][2] for n in j.needs])
            j.seconds, j.result = j.end - j.start, 'success'
            if j.wait < 0:
                raise ValueError(f'{j.name} started before its prerequisites')
        traces[key] = jobs
    return durations, traces


def split(total, count, overhead):
    """Divide only the parallel part, charging setup on each new runner."""
    part, remainder = divmod(total - overhead, count)
    return [overhead + part + (i < remainder) for i in range(count)]


def forecast(baseline, variant, scope, cold=False):
    durations = baseline.copy()
    if scope == 'presentation':
        for job in RACE + WINDOWS:
            del durations[job]
    elif variant != 'baseline':
        # 16s setup + 120s compile proxy; services already pay twice.
        for i, seconds in enumerate(split(durations.pop('packages'), 3, 136), 1):
            durations[f'packages-{i}'] = seconds
        services = durations['services-1'] + durations['services-2']
        durations['services-1'], durations['services-2'] = split(services, 2, 0)
    if cold:
        for name in durations:
            if name.startswith(('packages', 'services-')):
                durations[name] += 60
    if variant in ('B', 'C'):
        durations['test-frontend'] -= 350  # retain diagnostics, lint and production build
        durations['bun-1'] = durations['bun-2'] = 7 + 350 // 2
        chromium = durations.pop(CHROMIUM)
        if variant == 'C' and scope == 'eligible':
            del durations[CROSS_ENGINE]
        else:
            durations['chromium-1'] = 56 + 178
            durations['chromium-2'] = chromium - 178
    return durations


def background():
    return [Job(0, 'CodeQL', 300), Job(0, 'build-inputs', 240, 'external'),
            Job(0, 'other-repo', 180, created=90)]


def pool_metrics(jobs, horizon):
    events = []
    seconds = dict(success=0, failed=0, cancelled=0, background=0)
    for j in jobs:
        if j.start is not None:
            events.extend([(j.start, 1), (j.end, -1)])
            seconds[j.result if j.replica else 'background'] += j.end - j.start
    busy = peak = 0
    for _, delta in sorted(events):
        busy += delta
        peak = max(peak, busy)
    return dict(peak=peak, mean_busy=sum(seconds.values()) / horizon if horizon else None,
                runner_minutes={k: v / 60 for k, v in seconds.items()})


def lower_bound(work, capacity):
    """Successful PRs only; exclude unrelated demand, launch gaps and queueing."""
    paths = {}
    for j in sorted(work, key=lambda j: j.end):
        paths[j.replica, j.name] = j.seconds + max((paths[j.replica, n] for n in j.needs), default=0)
    bounds = [sum(j.seconds for j in work if j.pool == p) / cap for p, cap in capacity.items()]
    return max(bounds + list(paths.values()))


def summarize(jobs, arrivals, capacity, raw=False):
    gates = [j for j in jobs if j.name == GATE]
    batch = max((j.end for j in gates if j.result != 'cancelled'), default=None)
    waits = [j.end - arrivals[j.replica] if j.result != 'cancelled' else None for j in gates]
    completed = [w for w in waits if w is not None]
    horizon = max(j.end for j in jobs)
    pools = {p: pool_metrics([j for j in jobs if j.pool == p], horizon) for p in capacity}
    work = [j for j in jobs if j.replica and j.start is not None]
    compute = sum(j.end - j.start for j in work)
    runner_waits = [j.wait for j in work]
    balance = {}
    for suite in ('packages', 'services', 'bun', 'chromium'):
        siblings = {}
        for j in jobs:  # Include planned siblings that never started.
            if j.replica and j.name.startswith(suite + '-'):
                siblings.setdefault(j.replica, []).append(j)
        shards = []
        for group in siblings.values():
            if len(group) > 1 and all(j.result == 'success' for j in group):
                shards.extend(j.seconds for j in group)
        if shards:
            balance[suite] = max(shards) / median(shards)

    success = sum(j.result == 'success' for j in gates)
    report = dict(
        gate_results=[j.result for j in gates], developer_s=waits,
        mean_s=mean(completed) if completed else None, median_s=median(completed) if completed else None,
        batch_s=batch, successes_per_hour=success * 3600 / batch if batch else None,
        runner_minutes=compute / 60, pools=pools, occupancy_window_s=horizon,
        lower_bound_s=lower_bound(work, capacity) if success == len(gates) else None,
        median_runner_wait_s=median(runner_waits) if runner_waits else None,
        last_queued_start_s=max((j.start for j in jobs if j.wait), default=None),
        unrelated_wait_s={j.name: j.wait for j in jobs if not j.replica},
        slowest_over_median=balance,
    )
    if raw:
        report['jobs'] = [dict(asdict(j), wait=j.wait, execution_s=j.end - j.start if j.start is not None else None)
                          for j in jobs]
    return report


def replay(baseline, variant, size, workload, capacity, stagger=0, cold=False,
           cancel_at=None, raw=False):
    arrivals = {i + 1: i * stagger for i in range(size)}
    jobs = background()
    for i, arrival in arrivals.items():
        scope = ('full' if i % 2 else 'eligible') if workload == 'mixed' else workload
        jobs.extend(graph(forecast(baseline, variant, scope, cold), i, arrival))
    simulate(jobs, capacity, {1: cancel_at} if cancel_at is not None else {})
    return summarize(jobs, arrivals, capacity, raw)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--workload', choices=WORKLOADS, default='mixed')
    parser.add_argument('--stagger', action='store_true', help='submit at 60-second intervals')
    parser.add_argument('--constrained', action='store_true', help='10 hosted / 2 external instead of 20 / 4')
    parser.add_argument('--cold', action='store_true', help='add 60 seconds to each race lane')
    parser.add_argument('--cancel-at', type=int, help='cancel first replica at this second')
    parser.add_argument('--raw', action='store_true', help='include individual job timelines')
    args = parser.parse_args()
    if args.cancel_at is not None and args.cancel_at < 0:
        parser.error('cancellation time must be non-negative')
    capacity = dict(hosted=10, external=2) if args.constrained else dict(hosted=20, external=4)
    durations, traces = observations()
    historical = {'/'.join(k): summarize(jobs, {1: 0}, {'hosted': 20}, args.raw)
                  for k, jobs in traces.items()}
    for row in historical.values():
        # Only the attempt start is known, not the developer's submission time.
        row['attempt_to_gate_s'] = row.pop('developer_s')
    control = graph(durations, external=False)
    simulate(control, {'hosted': 20})
    prediction = summarize(control, {1: 0}, {'hosted': 20}, args.raw)
    actual = historical['/'.join(CONTROL)]
    errors = {key: (prediction[key] / actual[key] - 1) * 100 for key in ('batch_s', 'runner_minutes')}
    forecasts = []
    for size in (1, 2, 3, 5, 8):
        for variant in ('baseline', 'A', 'B', 'C'):
            row = replay(durations, variant, size, args.workload, capacity,
                         60 if args.stagger else 0, args.cold, args.cancel_at, args.raw)
            if variant == 'baseline':
                reference = row
            delta = {k: row[k] - reference[k] if row[k] is not None and reference[k] is not None else None
                     for k in ('mean_s', 'batch_s', 'runner_minutes', 'successes_per_hour')}
            forecasts.append(dict(size=size, variant=variant, delta_vs_baseline=delta, **row))
    training = [historical['/'.join(k)] for k in TRAIN]
    medians = {k: median(a[k] for a in training) for k in ('batch_s', 'runner_minutes')}
    print(json.dumps(dict(observed=historical, observed_medians=medians, training_median_s=durations,
                          held_out_prediction=prediction, held_out_error_pct=errors,
                          unknown=['observed developer wait', 'dispatch', 'approvals', 'organisation traffic', 'live capacity'],
                          assumptions=vars(args), capacity=capacity, hypothetical=forecasts), indent=2))


if __name__ == '__main__':
    main()
