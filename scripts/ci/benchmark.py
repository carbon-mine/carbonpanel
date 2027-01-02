# SPDX-License-Identifier: MPL-2.0
"""Plan one isolated PR benchmark. Monitor live work and stop it explicitly."""

import argparse
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import re
import secrets
import subprocess
import sys


REPO = 'carbon-mine/carbonpanel'
WORKFLOW = 'ci-benchmark.yml'
LOADS = (1, 2, 3, 5, 8)
VARIANTS = ('baseline', 'A')
ACTIVE = ('requested', 'waiting', 'pending', 'queued', 'in_progress')
ERRORS = (ValueError, TypeError, KeyError, OSError, subprocess.TimeoutExpired)
RESULTS = ('success', 'failure', 'cancelled', 'timed_out', 'skipped', 'neutral',
           'action_required', 'startup_failure', 'stale')


def require(condition, message):
    if not condition:
        raise ValueError(message)


def api(path, body=None):
    args = ['gh', 'api', '--hostname', 'github.com', f'repos/{REPO}/{path}']
    if body is not None:
        args += ['--method', 'POST', '--input', '-']
    result = subprocess.run(args, input=json.dumps(body) if body is not None else None,
                            capture_output=True, encoding='utf-8', timeout=30)
    require(result.returncode == 0, f'GitHub request failed: {path}')
    return json.loads(result.stdout) if result.stdout else None


def listing(path, key):
    page = api(path + ('&' if '?' in path else '?') + 'per_page=100')
    rows = page[key]
    require(isinstance(rows, list) and type(page['total_count']) is int and
            page['total_count'] == len(rows), f'incomplete {key} response')
    return rows


def titles(batch):
    require(re.fullmatch('[0-9a-f]{32}', batch['experiment']) and
            re.fullmatch('[0-9a-f]{40}', batch['revision']) and
            batch['variant'] in VARIANTS and type(batch['replicas']) is int and
            batch['replicas'] in LOADS, 'invalid batch')
    return [f"Benchmark {batch['experiment']} {batch['variant']} {i}"
            for i in range(1, batch['replicas'] + 1)]


def verify_run(run, batch, expected):
    require(run['path'] == f'.github/workflows/{WORKFLOW}' and run['event'] == 'workflow_dispatch'
            and run['head_branch'] == 'main' and run['head_sha'] == batch['revision']
            and run['display_title'] in expected and type(run['id']) is int and run['id'] > 0
            and type(run['run_attempt']) is int and run['run_attempt'] == 1,
            'unrelated work, mismatched benchmark run or rerun')


def preflight(batch, submitted):
    active = {}
    for status in ACTIVE:
        for run in listing(f'actions/runs?status={status}', 'workflow_runs'):
            verify_run(run, batch, submitted)
            require(active.setdefault(run['display_title'], run['id']) == run['id'], 'ambiguous replica')
    require(api('actions/variables/CI_BENCHMARK_REVISION')['value'] == batch['revision'],
            'revision not approved by CI_BENCHMARK_REVISION')
    approval = f"{batch['experiment']}:{batch['variant']}:{batch['replicas']}"
    require(api('actions/variables/CI_BENCHMARK_BATCH')['value'] == approval,
            'batch not approved by CI_BENCHMARK_BATCH')
    require(api('git/ref/heads/main')['object']['sha'] == batch['revision'],
            'approved revision is not current main')


def record(stream, value):
    stream.write(json.dumps(value) + '\n')
    stream.flush()
    os.fsync(stream.fileno())


def stop_marker(state):
    return Path(str(state) + '.stop')


def dispatch(state, batch):
    names = titles(batch)
    marker = stop_marker(state)
    with state.open('x', encoding='utf-8') as stream:
        record(stream, batch)
        for index, name in enumerate(names):
            preflight(batch, names[:index])
            require(not marker.exists(), 'stop requested')
            inputs = {key: batch[key] for key in ('experiment', 'variant', 'revision')}
            inputs['replica'] = str(index + 1)
            inputs['count'] = str(batch['replicas'])
            # Persist the intent before POST: a timeout may still have created a run.
            record(stream, datetime.now(timezone.utc).isoformat(timespec='seconds'))
            require(not marker.exists(), 'stop requested during submission')
            api(f'actions/workflows/{WORKFLOW}/dispatches', {'ref': 'main', 'inputs': inputs})
            print(name, flush=True)
        record(stream, 'dispatched')


def timestamp(value):
    require(re.fullmatch(r'[0-9]{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:Z|\+00:00)', value),
            'expected UTC timestamp')
    datetime.fromisoformat(value.replace('Z', '+00:00'))
    return value


def read_state(state):
    batch, *times = map(json.loads, state.read_text(encoding='utf-8').splitlines())
    names = titles(batch)
    require(set(batch) == {'experiment', 'variant', 'revision', 'replicas'}, 'invalid state')
    complete = bool(times) and times[-1] == 'dispatched'
    if complete:
        times.pop()
    require(len(times) <= len(names) and (not complete or len(times) == len(names)), 'invalid intents')
    return batch, dict(zip(names, map(timestamp, times))), complete


def find_runs(batch, submitted):
    # Finish pagination before verifying each replica independently.
    path = (f'actions/workflows/{WORKFLOW}/runs?event=workflow_dispatch'
            f"&head_sha={batch['revision']}&per_page=100")
    matches = {}
    seen = set()
    total = None
    for page in range(1, 11):  # GitHub caps filtered run searches at 1,000.
        data = api(f'{path}&page={page}')
        if total is None:
            total = data['total_count']
        rows = data['workflow_runs']
        require(type(total) is int and 0 <= total < 1000 and total == data['total_count']
                and isinstance(rows, list) and len(rows) == min(100, total - len(seen)),
                'incomplete benchmark run listing')
        for run in rows:
            require(run['id'] not in seen, 'duplicate run; refresh listing')
            seen.add(run['id'])
            name = run['display_title']
            if name in submitted:
                matches.setdefault(name, []).append(run)
        if len(seen) == total:
            return matches
    raise ValueError('incomplete benchmark run listing')


def verified_match(batch, name, candidates):
    require(len(candidates) == 1, 'ambiguous replica')
    run = candidates[0]
    verify_run(run, batch, [name])
    return run


def cancel_run(batch, name, run_id):
    path = f'actions/runs/{run_id}'

    def finished():
        current = api(path)
        verify_run(current, batch, [name])
        require(current['id'] == run_id, 'run identity changed')
        require(current['status'] in ACTIVE or current['status'] == 'completed', 'unknown run status')
        return current['status'] == 'completed'

    if not finished():
        try:
            api(path + '/cancel', {})
        except ERRORS:
            # A run may finish between verification and the cancellation request.
            if not finished():
                raise


def stop(state, cancel):
    if cancel:
        stop_marker(state).touch()
    batch, submitted, _ = read_state(state)
    matches = find_runs(batch, submitted)
    failures = []
    for name in submitted:
        try:
            require(name in matches, 'submission not visible; recheck stop after dispatch settles')
            run = verified_match(batch, name, matches[name])
            if run['status'] == 'completed':
                continue
            require(run['status'] in ACTIVE, 'unknown run status')
            print(name, run['id'], 'requesting cancellation' if cancel else 'would cancel')
            if cancel:
                cancel_run(batch, name, run['id'])
        except ERRORS as error:
            failures.append(f'{name}: {error}')
    require(not failures, '; '.join(failures))


def job_record(job, run_id):
    require(type(job['run_id']) is int and job['run_id'] == run_id
            and type(job['run_attempt']) is int and job['run_attempt'] == 1 and job['status'] == 'completed'
            and job['conclusion'] in RESULTS and isinstance(job['name'], str) and job['name']
            and isinstance(job['labels'], list) and all(isinstance(v, str) for v in job['labels']),
            'invalid attempt job')
    result = {key: job[key] for key in ('name', 'labels', 'conclusion')}
    for key in ('created_at', 'started_at', 'completed_at'):
        result[key] = timestamp(job[key]) if job[key] is not None else None
    return result


def collect(state, output):
    stopped = stop_marker(state).exists()
    batch, submitted, complete = read_state(state)
    require(complete or stopped, 'stop incomplete dispatch with --stop STATE --cancel before collection')
    matches = find_runs(batch, submitted)
    require(matches and (not complete or len(matches) == len(submitted)), 'missing benchmark run')
    replicas = []
    for i, (name, when) in enumerate(submitted.items(), 1):
        if name not in matches:
            print(f'{name}: submission not visible; recheck after dispatch settles', file=sys.stderr)
            continue
        run = verified_match(batch, name, matches[name])
        require(run['status'] == 'completed' and run['conclusion'] in RESULTS, 'run not concluded')
        jobs = listing(f"actions/runs/{run['id']}/attempts/1/jobs", 'jobs')
        records = [job_record(job, run['id']) for job in jobs]
        require((records or run['conclusion'] == 'cancelled') and
                len({r['name'] for r in records}) == len(records), 'missing or duplicate jobs')
        times = {key: timestamp(run[key]) if run.get(key) is not None else None
                 for key in ('created_at', 'run_started_at')}
        replicas.append(dict(id=i, submitted_at=when, run_id=run['id'], attempt=1,
                             conclusion=run['conclusion'], jobs=records, **times))
    with output.open('x', encoding='utf-8') as stream:
        json.dump(dict(batch, replicas=replicas, requested_replicas=batch['replicas'],
                       partial=not complete), stream, indent=2)
        stream.write('\n')


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument('--dispatch', type=Path, metavar='STATE', help='launch once; create new JSON Lines state')
    mode.add_argument('--stop', type=Path, metavar='STATE', help='preview cancellation (read-only)')
    mode.add_argument('--collect', type=Path, metavar='STATE', help='read completed first attempts')
    parser.add_argument('--revision', help='approved full current main SHA; offline plan by default')
    parser.add_argument('--experiment', help='approved ID from the offline plan; required with --dispatch')
    parser.add_argument('--variant', choices=VARIANTS)
    parser.add_argument('--replicas', type=int, choices=LOADS)
    parser.add_argument('--confirm-prereqs', action='store_true', help='routing and prerequisites checked')
    parser.add_argument('--confirm-capacity', action='store_true', help='live org limit and spare capacity checked')
    parser.add_argument('--confirm-quiet', action='store_true', help='quiet window; monitor competing checks')
    parser.add_argument('--confirm-comparison', action='store_true', help='hosted baseline verified against real PR')
    parser.add_argument('--cancel', action='store_true', help='mark stopped and request cancellation with --stop')
    parser.add_argument('--output', type=Path, help='new JSON receipt for --collect')
    args = parser.parse_args(argv)
    if (args.cancel and not args.stop) or bool(args.output) != bool(args.collect):
        parser.error('--cancel requires --stop; --collect and --output must be paired')
    if bool(args.dispatch) != (args.experiment is not None):
        parser.error('--dispatch and --experiment must be paired')
    if args.stop or args.collect:
        if args.revision is not None or args.variant or args.replicas:
            parser.error('batch identity comes from STATE')
        return stop(args.stop, args.cancel) if args.stop else collect(args.collect, args.output)
    if not args.revision:
        parser.error('--revision is required to plan or dispatch')
    batch = dict(experiment=args.experiment if args.dispatch else secrets.token_hex(16), revision=args.revision,
                 variant=args.variant or 'baseline', replicas=args.replicas or 1)
    names = titles(batch)
    if not args.dispatch:
        print(json.dumps(dict(batch, dry_run=True, names=names), indent=2))
        return
    require(args.confirm_prereqs and args.confirm_capacity and args.confirm_quiet,
            'confirm prerequisites, capacity and quiet window')
    require(args.confirm_comparison or (batch['variant'] == 'baseline' and len(names) == 1),
            'verify one hosted baseline against its real PR before scaling')
    dispatch(args.dispatch, batch)


if __name__ == '__main__':
    try:
        main()
    except ERRORS as error:
        print(f'Benchmark stopped: {error}. Check existing STATE with --stop; do not redispatch.', file=sys.stderr)
        sys.exit(1)
