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
    'Dispatch, approval, organisation traffic and unrelated check delay are unknown. Null means unknown or not applicable; incomplete aggregates are not imputed.',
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


def replica(raw, parents):
    for key in ('id', 'run_id', 'attempt'):
        require(type(raw[key]) is int and raw[key] > 0, f'invalid {key}')
    require(raw['attempt'] == 1 and raw['conclusion'] in RESULTS, 'expected concluded first attempt')
    submitted = timestamp(raw['submitted_at'])
    require(isinstance(raw['jobs'], list), 'expected jobs array')
    jobs = {}
    for job in raw['jobs']:
        name, result, labels = job['name'], job['conclusion'], job['labels']
        require(name in parents and name not in jobs, 'unexpected or duplicate job')
        require(result in RESULTS and isinstance(labels, list) and all(isinstance(v, str) for v in labels),
                'invalid job conclusion or labels')
        pool = next((label for label in labels if label in POOLS), 'unknown')
        created, start, end = (timestamp(job[k]) for k in ('created_at', 'started_at', 'completed_at'))
        observed = [t for t in (submitted, created, start, end) if t is not None]
        require(observed == sorted(observed), 'inconsistent job timestamps')
        jobs[name] = dict(name=name, conclusion=result, pool=pool, created_at=created, started_at=start,
                          completed_at=end, execution_s=None if result == 'skipped' else seconds(end, start))
    require(jobs.keys() == parents.keys(), 'missing full-PR jobs')
    gate = jobs[GATE]
    if raw['conclusion'] == 'success' or gate['conclusion'] == 'success':
        require(raw['conclusion'] == 'success' and all(j['conclusion'] == 'success' for j in jobs.values()),
                'success requires all jobs')
    for name, needs in parents.items():
        job = jobs[name]
        ready = [job['created_at'], *(jobs[n]['completed_at'] for n in needs)]
        job['runner_wait_s'] = None
        if job['conclusion'] != 'skipped':
            first_observed = job['started_at'] or job['completed_at']
            require(not first_observed or all(t <= first_observed for t in ready if t),
                    'job precedes a prerequisite')
            job['runner_wait_s'] = seconds(job['started_at'], complete(max, ready))
    active = [j for j in jobs.values() if j['conclusion'] != 'skipped']
    finish = gate['completed_at'] if gate['conclusion'] not in ('cancelled', 'skipped') else None
    ratios = {suite: balance(jobs.values(), suite) for suite in ('Packages', 'Services')}
    return dict(id=raw['id'], run_id=raw['run_id'], attempt=1, conclusion=raw['conclusion'],
                submitted_at=submitted, gate_completed_at=finish, developer_s=seconds(finish, submitted),
                first_start=complete(min, (j['started_at'] for j in active)),
                submission_to_creation_s=seconds(complete(min, (j['created_at'] for j in active)), submitted),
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
    require(isinstance(raw, dict) and set(raw) == {'experiment', 'variant', 'revision', 'replicas'},
            'expected a single batch receipt')
    variant, items = raw['variant'], raw['replicas']
    require(variant in ('baseline', 'A') and isinstance(items, list) and len(items) in LOADS,
            'invalid variant or batch size')
    require(re.fullmatch('[0-9a-f]{32}', raw['experiment']), 'invalid experiment')
    require(re.fullmatch('[0-9a-f]{40}', raw['revision']), 'invalid revision')
    parents = topology(variant)
    replicas = [replica(r, parents) for r in items]
    require(sorted(r['id'] for r in replicas) == list(range(1, len(items) + 1)), 'invalid replica IDs')
    first = complete(min, (r['submitted_at'] for r in replicas))
    duration = seconds(complete(max, (r['gate_completed_at'] for r in replicas)), first)
    starts = [r['first_start'] for r in replicas]
    waits = [r['developer_s'] for r in replicas]
    results = Counter(r['conclusion'] for r in replicas)
    work = [j for r in replicas for j in r['jobs'] if j['conclusion'] != 'skipped']
    queue = [j['runner_wait_s'] for j in work]
    last = max((j['started_at'] for j in work if j['runner_wait_s']), default=None)
    pools = {}
    for pool in sorted({j['pool'] for j in work}):
        jobs = [j for j in work if j['pool'] == pool]
        by_result = {}
        for result in sorted({j['conclusion'] for j in jobs}):
            elapsed = complete(sum, (j['execution_s'] for j in jobs if j['conclusion'] == result))
            by_result[result] = elapsed / 60 if elapsed is not None else None
        pools[pool] = dict(**occupancy(jobs, duration), minutes_by_conclusion=by_result)
    return dict(experiment=raw['experiment'], variant=variant, size=len(items), replicas=replicas,
                conclusions=dict(results), pools=pools, **occupancy(work, duration), batch_s=duration,
                mean_s=complete(mean, waits), median_s=complete(median, waits),
                successes_per_hour=results['success'] * 3600 / duration if duration else None,
                start_skew_s=seconds(complete(max, starts), complete(min, starts)),
                median_runner_wait_s=complete(median, queue),
                last_queued_start_s=seconds(last, first) if None not in queue else None)


def compare(receipts):
    batches = [batch(raw) for raw in receipts]
    revisions = {raw['revision'] for raw in receipts}
    require(len(revisions) <= 1, 'mismatched revisions')
    require(len({b['experiment'] for b in batches}) == len(batches), 'duplicate experiment')
    runs = [r['run_id'] for b in batches for r in b['replicas']]
    require(len(runs) == len(set(runs)), 'duplicate run ID')
    grid = []
    for size in LOADS:
        for variant in ('baseline', 'A', 'B', 'C'):
            rows = [b for b in batches if b['size'] == size and b['variant'] == variant]
            medians = {key: complete(median, (b[key] for b in rows)) for key in METRICS}
            if variant == 'baseline':
                baseline = medians
            delta = {k: v - baseline[k] if v is not None and baseline[k] is not None else None
                     for k, v in medians.items()}
            state = 'observed' if rows else 'unavailable' if variant in ('B', 'C') else 'unrun'
            unsuccessful = sum(r['conclusion'] != 'success' for b in rows for r in b['replicas'])
            grid.append(dict(size=size, variant=variant, state=state, batches=len(rows),
                             unsuccessful=unsuccessful if rows else None, medians=medians, delta_vs_baseline=delta))
    return dict(revision=next(iter(revisions), None), limits=LIMITS, grid=grid, batches=batches)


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
             '<th>Load<th>Variant<th>State<th>Batches<th>Unsuccessful replicas']
    columns = []
    for key, label in METRICS.items():
        parts.append('<th>' + label)
        columns.append(('medians', key))
        if key in ('mean_s', 'batch_s'):
            parts.append('<th>Δ vs baseline s')
            columns.append(('delta_vs_baseline', key))
    for row in report['grid']:
        parts.append('<tr><td>{size}<td>{variant}<td>{state}<td>{batches}'.format(**row))
        if not row['batches']:
            parts.append(f'<td colspan="{len(columns) + 1}">No observations')
            continue
        parts.append('<td>' + str(row['unsuccessful']))
        parts.extend('<td>' + display(row[group][key]) for group, key in columns)
    parts.append('</table></div><h2>Raw synthetic batches: results, pools, balance and job timings</h2>')
    for row in report['batches']:
        summary = '{variant} × {size} — {experiment}: {conclusions}'.format(**row)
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
