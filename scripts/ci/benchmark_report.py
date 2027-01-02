# SPDX-License-Identifier: MPL-2.0
"""Compare offline full-PR benchmark receipts (one JSON batch per file)."""

import argparse
from collections import Counter
from datetime import datetime
from html import escape
import json
from pathlib import Path
import re
from statistics import mean, median

from .ci_report import SUITE_DEFINITIONS
from .race_matrix import race_matrix


LOADS = (1, 2, 3, 5, 8)
GATE = 'Benchmark / Gate'
SCOPE = 'CI / Change Scope'
UNEXPANDED_RACE = "format('Race / {0} · {1} of {2}', matrix.suite, matrix.index, matrix.total)"
POOLS = ('ubuntu-latest', 'ubuntu-24.04', 'windows-latest', 'blacksmith-4vcpu-ubuntu-2404')
RESULTS = ('success', 'failure', 'cancelled', 'timed_out', 'skipped', 'neutral',
           'action_required', 'startup_failure', 'stale')
METRICS = {
    'mean_s': 'Mean wait s', 'median_s': 'Median wait s', 'batch_s': 'Last gate s',
    'successes_per_hour': 'Success/h', 'runner_minutes': 'Runner min',
    'median_runner_wait_s': 'Median queue s', 'start_skew_s': 'Start skew s',
    'last_queued_start_s': 'Last queued start s', 'peak': 'Peak runners', 'mean_busy': 'Mean busy',
}
LIMITS = [
    'Synthetic hosted replicas only; no actual PRs or simulation estimates included. Unrun cells are simulation only.',
    'B unavailable: Bun and Chromium retained sequential execution. C unavailable: requires B and verified selection.',
    'Retain baseline. Validate against a real PR, check spare capacity and routing, then collect at least three matched pairs per load.',
    'Descriptive medians, not paired evidence. Coverage equivalence, cache state, competing load, crossover and budgets are unverified.',
    'First attempts only. Queue estimate excludes prerequisites but may include other delays. Last queued start is measured from first submission.',
    'Workflow creation and attempt start are distinct from first observed job creation (submission_to_creation_s). Approval and unrelated traffic are unknown.',
    'Interrupted batches are excluded from medians. Observed minutes cover timed jobs only. Null means unknown or not applicable.',
]


def topology(variant):
    """Expand the full PR graph, including both current browser dependencies."""
    parents = {name: [SCOPE] if suite in ('Platform', 'Browser') else []
               for suite, names in SUITE_DEFINITIONS if suite != 'Gate' for name in names}
    for row in race_matrix() if variant == 'baseline' else race_matrix(2, 3):
        parents['Race / {suite} · {index} of {total}'.format(**row)] = [SCOPE]
    parents[GATE] = list(parents)
    return parents


def require(condition, message):
    if not condition:
        raise ValueError(message)


def timestamp(value):
    if value is None:
        return None
    require(isinstance(value, str) and re.fullmatch(
        r'\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,6})?(?:Z|\+00:00)', value),
        'expected ISO 8601 UTC timestamp or null')
    return datetime.fromisoformat(value.replace('Z', '+00:00'))


def chronological(*times):
    observed = [t for t in times if t is not None]
    require(observed == sorted(observed), 'inconsistent timestamp order')


def seconds(end, start):
    if end is not None and start is not None:
        require(end >= start, 'inconsistent timestamp order')
        return (end - start).total_seconds()


def complete(operation, values):
    values = list(values)
    if values and None not in values:
        return operation(values)


def balance(jobs, suite):
    siblings = [j for j in jobs if j['name'].startswith(f'Race / {suite} · ')]
    durations = [j['execution_s'] for j in siblings if j['conclusion'] == 'success']
    if len(durations) == len(siblings) > 1 and complete(median, durations):
        return max(durations) / median(durations)


def runner_wait(job, prerequisites, interrupted):
    if job['conclusion'] == 'skipped':
        return None
    first = job['started_at'] or job['completed_at']
    ready = [job['created_at']]
    for prior in prerequisites:
        # A lower bound can disprove chronology but cannot establish queue readiness.
        lower = prior.get('completed_at') or prior.get('started_at') or prior.get('created_at')
        if first and lower and lower > first:
            require(interrupted and job['conclusion'] in ('cancelled', 'failure'), 'job precedes a prerequisite')
            return None
        ready.append(prior.get('completed_at'))
    return seconds(job['started_at'], complete(max, ready))


def replica(raw, parents, partial):
    for key in ('id', 'run_id', 'attempt'):
        require(type(raw[key]) is int and raw[key] > 0, f'invalid {key}')
    require(raw['attempt'] == 1 and raw['conclusion'] in RESULTS, 'expected concluded first attempt')
    submitted = timestamp(raw['submitted_at'])
    workflow, attempt = timestamp(raw.get('created_at')), timestamp(raw.get('run_started_at'))
    chronological(submitted, workflow, attempt)
    require(isinstance(raw['jobs'], list) and (raw['jobs'] or raw['conclusion'] == 'cancelled'),
            'expected jobs unless cancelled')
    jobs = {}
    for job in raw['jobs']:
        name, result, labels = job['name'], job['conclusion'], job['labels']
        unexpanded = result in ('skipped', 'cancelled') and name in (UNEXPANDED_RACE, '${{ ' + UNEXPANDED_RACE + ' }}')
        if unexpanded:
            name = UNEXPANDED_RACE
        require((name in parents or unexpanded) and name not in jobs, 'unexpected or duplicate job')
        require(result in RESULTS and isinstance(labels, list) and all(isinstance(v, str) for v in labels),
                'invalid job conclusion or labels')
        pool = next((label for label in labels if label in POOLS), 'unknown')
        created, start, end = (timestamp(job[k]) for k in ('created_at', 'started_at', 'completed_at'))
        # Skipped checks consume no runner interval. GitHub can stamp the
        # placeholder start *after* completion (e.g. queue run 53272357253).
        if result != 'skipped':
            chronological(submitted, workflow, attempt, created, start, end)
        jobs[name] = dict(name=name, conclusion=result, pool=pool, created_at=created, started_at=start,
                          completed_at=end, execution_s=None if result == 'skipped' else seconds(end, start))
    full = jobs.keys() == parents.keys()
    if UNEXPANDED_RACE in jobs:
        parents = {**parents, UNEXPANDED_RACE: [SCOPE], GATE: [*parents[GATE], UNEXPANDED_RACE]}
    gate = jobs.get(GATE)
    if raw['conclusion'] == 'success' or (gate and gate['conclusion'] == 'success'):
        require(full and raw['conclusion'] in ('success', 'cancelled') and
                all(j['conclusion'] == 'success' for j in jobs.values()), 'success requires all jobs')
    stopped_gate = not gate or gate['conclusion'] in ('cancelled', 'skipped')
    interrupted = partial or not full or raw['conclusion'] == 'cancelled' or stopped_gate
    for name, job in jobs.items():
        job['runner_wait_s'] = runner_wait(job, (jobs.get(n, {}) for n in parents[name]), interrupted)
    active = [j for j in jobs.values() if j['conclusion'] != 'skipped']
    first_job = complete(min, (j['created_at'] for j in active))
    finish = None if stopped_gate else gate['completed_at']
    ratios = {suite: balance(jobs.values(), suite) if full else None for suite in ('Packages', 'Services')}
    return dict(id=raw['id'], run_id=raw['run_id'], attempt=1, conclusion=raw['conclusion'],
                full_topology=full, interrupted=interrupted, submitted_at=submitted, created_at=workflow, run_started_at=attempt,
                gate_completed_at=finish, developer_s=seconds(finish, submitted),
                first_start=complete(min, (j['started_at'] for j in active)),
                submission_to_workflow_s=seconds(workflow, submitted), workflow_to_attempt_s=seconds(attempt, workflow),
                submission_to_attempt_s=seconds(attempt, submitted), attempt_to_first_job_s=seconds(first_job, attempt),
                attempt_to_gate_s=seconds(finish, attempt),
                submission_to_creation_s=seconds(first_job, submitted),
                slowest_over_median=ratios, jobs=list(jobs.values()))


def occupancy(jobs, window):
    total = complete(sum, (j['execution_s'] for j in jobs))
    peak = None
    if total is not None:
        events = Counter()
        for job in jobs:
            events[job['started_at']] += 1
            events[job['completed_at']] -= 1
        busy = peak = 0
        for t in sorted(events):
            busy += events[t]
            peak = max(peak, busy)
    return dict(peak=peak, mean_busy=total / window if window and total is not None else None,
                runner_minutes=total / 60 if total is not None else None)


def batch(raw):
    keys = {'experiment', 'variant', 'revision', 'replicas'}
    require(isinstance(raw, dict) and set(raw) in (keys, keys | {'requested_replicas', 'partial'}),
            'expected a single batch receipt')
    variant, items = raw['variant'], raw['replicas']
    require(variant in ('baseline', 'A') and isinstance(items, list) and items, 'invalid variant or replicas')
    size, partial = raw.get('requested_replicas', len(items)), raw.get('partial', False)
    require(type(size) is int and size in LOADS and type(partial) is bool, 'invalid batch size or partial flag')
    require(re.fullmatch('[0-9a-f]{32}', raw['experiment']), 'invalid experiment')
    require(re.fullmatch('[0-9a-f]{40}', raw['revision']), 'invalid revision')
    parents = topology(variant)
    replicas = [replica(r, parents, partial) for r in items]
    ids = {r['id'] for r in replicas}
    expected = set(range(1, size + 1))
    require(len(ids) == len(items) and ids <= expected and (partial or ids == expected), 'invalid replica IDs')
    comparable = not any(r['interrupted'] for r in replicas)
    first = complete(min, (r['submitted_at'] for r in replicas))
    duration = seconds(complete(max, (r['gate_completed_at'] for r in replicas)), first) if comparable else None
    results = Counter(r['conclusion'] for r in replicas)
    work = [j for r in replicas for j in r['jobs'] if j['conclusion'] != 'skipped']
    pools = {}
    for pool in sorted({j['pool'] for j in work}):
        jobs = [j for j in work if j['pool'] == pool]
        by_result = {}
        for result in sorted({j['conclusion'] for j in jobs}):
            elapsed = complete(sum, (j['execution_s'] for j in jobs if j['conclusion'] == result))
            by_result[result] = elapsed / 60 if elapsed is not None else None
        pools[pool] = dict(**occupancy(jobs, duration), minutes_by_conclusion=by_result)
    row = dict(experiment=raw['experiment'], variant=variant, size=size, replicas=replicas,
               partial=partial, missing_replica_ids=sorted(expected - ids), comparable=comparable,
               conclusions=dict(results), pools=pools)
    if not comparable:
        timed = [j['execution_s'] for j in work if j['execution_s'] is not None]
        return dict(row, **dict.fromkeys(METRICS), observed_runner_minutes=sum(timed) / 60 if timed else None)
    starts = [r['first_start'] for r in replicas]
    waits = [r['developer_s'] for r in replicas]
    queue = [j['runner_wait_s'] for j in work]
    last = max((j['started_at'] for j in work if j['runner_wait_s']), default=None)
    return dict(row, **occupancy(work, duration), batch_s=duration,
                mean_s=complete(mean, waits), median_s=complete(median, waits),
                successes_per_hour=results['success'] * 3600 / duration if duration else None,
                start_skew_s=seconds(complete(max, starts), complete(min, starts)),
                median_runner_wait_s=complete(median, queue),
                last_queued_start_s=seconds(last, first) if None not in queue else None)


def compare(receipts):
    observations = [batch(raw) for raw in receipts]
    revisions = {raw['revision'] for raw in receipts}
    require(len(revisions) <= 1, 'mismatched revisions')
    require(len({b['experiment'] for b in observations}) == len(observations), 'duplicate experiment')
    runs = [r['run_id'] for b in observations for r in b['replicas']]
    require(len(runs) == len(set(runs)), 'duplicate run ID')
    batches = [b for b in observations if b['comparable']]
    interrupted = [b for b in observations if not b['comparable']]
    grid = []
    for size in LOADS:
        for variant in ('baseline', 'A', 'B', 'C'):
            rows = [b for b in batches if b['size'] == size and b['variant'] == variant]
            medians = {key: complete(median, (b[key] for b in rows)) for key in METRICS}
            if variant == 'baseline':
                baseline = medians
            delta = {k: v - baseline[k] if v is not None and baseline[k] is not None else None
                     for k, v in medians.items()}
            excluded = sum(b['size'] == size and b['variant'] == variant for b in interrupted)
            state = 'unavailable' if variant in ('B', 'C') else 'unrun'
            if rows or excluded:
                state = 'observed' if rows else 'interrupted'
            unsuccessful = sum(r['conclusion'] != 'success' for b in rows for r in b['replicas'])
            grid.append(dict(size=size, variant=variant, state=state, batches=len(rows), interrupted=excluded,
                             unsuccessful=unsuccessful if rows else None, medians=medians, delta_vs_baseline=delta))
    return dict(revision=next(iter(revisions), None), limits=LIMITS, grid=grid, batches=batches, interrupted=interrupted)


def render(report):
    def display(value):
        return 'unknown' if value is None else f'{value:.2f}'

    parts = ['<!doctype html><html lang="en"><meta charset="utf-8"><title>PR concurrency benchmark</title>',
             '<meta name="viewport" content="width=device-width, initial-scale=1">',
             '<style>body{font:1rem system-ui;overflow-wrap:anywhere}div{overflow:auto}'
             'th,td{padding:.4rem;border-bottom:1px solid #aaa;white-space:nowrap}pre{white-space:pre-wrap}</style>',
             '<h1>PR concurrency benchmark</h1>', 'Revision: ' + (report['revision'] or 'unrun'),
             *[f'<p>{escape(note)}</p>' for note in report['limits']],
             '<h2>Synthetic hosted replicas: batch medians</h2><div tabindex="0"><table><tr>'
             '<th>Load<th>Variant<th>State<th>Batches<th>Interrupted<th>Unsuccessful replicas']
    columns = []
    for key, label in METRICS.items():
        parts.append('<th>' + label)
        columns.append(('medians', key))
        if key in ('mean_s', 'batch_s'):
            parts.append('<th>Δ vs baseline s')
            columns.append(('delta_vs_baseline', key))
    for row in report['grid']:
        parts.append('<tr><td>{size}<td>{variant}<td>{state}<td>{batches}<td>{interrupted}'.format(**row))
        if not row['batches']:
            parts.append(f'<td colspan="{len(columns) + 1}">No comparable batches')
            continue
        parts.append('<td>' + str(row['unsuccessful']))
        parts.extend('<td>' + display(row[group][key]) for group, key in columns)
    parts.append('</table></div>')
    for group, title in (('batches', 'Comparable synthetic batches'), ('interrupted', 'Interrupted observations')):
        parts.append(f'<h2>{title}: results, pools and timings</h2>')
        for row in report[group]:
            summary = '{variant} × {size} — {experiment}: {conclusions}'.format(**row)
            if not row['comparable']:
                summary += ' — observed runner min: ' + display(row['observed_runner_minutes'])
            raw = json.dumps(row, indent=2, default=datetime.isoformat, ensure_ascii=False)
            parts.append(f'<details><summary>{escape(summary)}</summary><pre>{escape(raw)}</pre></details>')
    return '\n'.join(parts)


def unique_keys(pairs):
    obj = dict(pairs)
    require(len(obj) == len(pairs), 'duplicate JSON key')
    return obj


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('outdir', type=Path)
    parser.add_argument('receipts', type=Path, nargs='*')
    args = parser.parse_args()
    try:
        output, page = args.outdir / 'report.json', args.outdir / 'report.html'
        for path in args.receipts:
            require(path.resolve() not in (output.resolve(), page.resolve()), 'receipt would be overwritten')
        report = compare([json.loads(p.read_text(encoding='utf-8'), object_pairs_hook=unique_keys)
                          for p in args.receipts])
        args.outdir.mkdir(parents=True, exist_ok=True)
        output.write_text(json.dumps(report, indent=2, default=datetime.isoformat) + '\n', encoding='utf-8')
        page.write_text(render(report), encoding='utf-8')
    except (OSError, ValueError, KeyError, TypeError) as exc:
        parser.error(str(exc))


if __name__ == '__main__':
    main()
