# SPDX-License-Identifier: MPL-2.0
"""Offline controller tests. Even live-mode fixtures replace the gh process."""

from contextlib import redirect_stderr, redirect_stdout
from io import StringIO
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from . import benchmark


SHA = 'c' * 40
EXPERIMENT = 'e' * 32
CONFIRM = ['--confirm-prereqs', '--confirm-capacity', '--confirm-quiet']
BASE = 'repos/carbon-mine/carbonpanel/'
WORKFLOW = 'actions/workflows/ci-benchmark.yml'


def run_for(index, variant='baseline'):
    return dict(id=100 + index, display_title=f'Benchmark {EXPERIMENT} {variant} {index}',
                head_sha=SHA, head_branch='main', event='workflow_dispatch', run_attempt=1,
                path='.github/workflows/ci-benchmark.yml', status='queued', conclusion=None)


def job(run_id):
    return dict(name='Benchmark / Gate', run_id=run_id, run_attempt=1, status='completed',
                labels=['ubuntu-latest'], conclusion='cancelled', runner_name='private', steps=['private'],
                created_at='2026-12-01T12:34:56Z', started_at=None, completed_at='2026-12-01T12:34:57Z')


class BenchmarkTest(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.state = str(Path(directory.name) / 'state.jsonl')
        self.output = Path(directory.name) / 'receipt.json'
        self.launch = ['--revision', SHA, '--dispatch', self.state, *CONFIRM, '--experiment', EXPERIMENT]
        self.collect = ['--collect', self.state, '--output', str(self.output)]
        self.stop = ['--stop', self.state, '--cancel']
        self.runs = []
        self.jobs = [job(101)]
        self.posts = []
        self.head = SHA
        self.approved = SHA
        self.batch = f'{EXPERIMENT}:baseline:1'
        self.gh = self.enterContext(patch.object(benchmark.subprocess, 'run', side_effect=self.gh_api))
        self.token = self.enterContext(patch.object(benchmark.secrets, 'token_hex', return_value=EXPERIMENT))
        self.stdout = self.enterContext(redirect_stdout(StringIO()))
        self.stderr = self.enterContext(redirect_stderr(StringIO()))

    def gh_api(self, args, *, input, **kwargs):
        self.assertEqual(args[:4], ['gh', 'api', '--hostname', 'github.com'])
        self.assertTrue(args[4].startswith(BASE))
        path = args[4][len(BASE):]
        result = None
        if input is not None:
            self.assertEqual(args[5:], ['--method', 'POST', '--input', '-'])
            body = json.loads(input)
            self.posts.append((path, body))
            if path == WORKFLOW + '/dispatches':
                fields = body['inputs']
                self.assertEqual(body['ref'], 'main')
                self.assertEqual(fields['revision'], self.head)
                self.assertEqual(fields['experiment'], EXPERIMENT)
                self.assertEqual(f"{fields['experiment']}:{fields['variant']}:{fields['count']}", self.batch)
                self.assertEqual(fields['replica'], str(len(self.runs) + 1))
                self.runs.append(run_for(int(fields['replica']), fields['variant']))
            else:
                self.assertRegex(path, r'^actions/runs/\d+/cancel$')
                target, = [run for run in self.runs if path == f"actions/runs/{run['id']}/cancel"]
                self.assertNotEqual(target['status'], 'completed')
                target.update(status='completed', conclusion='cancelled')
        elif path == 'actions/variables/CI_BENCHMARK_REVISION':
            result = {'value': self.approved}
        elif path == 'actions/variables/CI_BENCHMARK_BATCH':
            result = {'value': self.batch}
        elif path == 'git/ref/heads/main':
            result = {'object': {'sha': self.head}}
        elif path.startswith('actions/runs?status='):
            self.assertTrue(path.endswith('&per_page=100'))
            status = path.split('=')[1].split('&')[0]
            runs = [r for r in self.runs if r['status'] == status]
            result = dict(total_count=len(runs), workflow_runs=runs)
        elif path.startswith(f'{WORKFLOW}/runs?event=workflow_dispatch&head_sha={SHA}&per_page=100&page='):
            offset = (int(path.split('=')[-1]) - 1) * 100
            result = dict(total_count=len(self.runs), workflow_runs=self.runs[offset:offset + 100])
        elif path in {f"actions/runs/{r['id']}" for r in self.runs}:
            result, = [r for r in self.runs if path == f"actions/runs/{r['id']}"]
        elif path in {f"actions/runs/{r['id']}/attempts/1/jobs?per_page=100" for r in self.runs}:
            result = dict(total_count=len(self.jobs), jobs=self.jobs)
        else:
            self.fail(f'unexpected gh call: {args}')
        return subprocess.CompletedProcess(args, 0, json.dumps(result) if result else '')

    def test_offline_plan_has_unique_names_and_no_writes(self):
        self.token.side_effect = [EXPERIMENT, 'b' * 32]
        benchmark.main(['--revision', SHA])
        plan = json.loads(self.stdout.getvalue())
        self.assertTrue(plan['dry_run'])
        self.assertEqual(plan['names'], [f'Benchmark {EXPERIMENT} baseline 1'])
        self.stdout.truncate(0)
        self.stdout.seek(0)
        benchmark.main(['--revision', SHA, '--variant', 'A', '--replicas', '8'])
        self.assertEqual(json.loads(self.stdout.getvalue())['names'],
                         [f"Benchmark {'b' * 32} A {i}" for i in range(1, 9)])
        self.token.assert_called_with(16)
        self.gh.assert_not_called()

    def test_refuse_unapproved_inputs_before_state_or_network(self):
        for extra in (['--replicas', '0'], ['--replicas', '4'], ['--replicas', '9'],
                      ['--variant', 'B'], ['--variant', 'C'], ['--revision', 'main'],
                      ['--revision', SHA[:-1]], ['--cancel'], ['--output', 'receipt'],
                      ['--replicas', '2'], ['--variant', 'A'], ['--disp', self.state]):
            with self.subTest(extra=extra), self.assertRaises((SystemExit, ValueError)):
                benchmark.main(self.launch + extra)
        for flag in CONFIRM:
            with self.subTest(flag=flag), self.assertRaisesRegex(ValueError, 'confirm'):
                benchmark.main([arg for arg in self.launch if arg != flag])
        self.assertFalse(Path(self.state).exists())
        self.gh.assert_not_called()

    def test_dispatch_requires_explicit_valid_plan_id(self):
        for value in (None, '', EXPERIMENT.upper(), EXPERIMENT[:-1], 'z' * 32, EXPERIMENT + '\n'):
            with self.subTest(value=value), self.assertRaises((ValueError, SystemExit)):
                benchmark.main(self.launch[:-2] + (['--experiment', value] if value is not None else []))
        for mode in (self.stop, self.collect):
            with self.subTest(mode=mode), self.assertRaises(SystemExit):
                benchmark.main(mode + ['--experiment', EXPERIMENT])
        self.assertFalse(Path(self.state).exists())
        self.token.assert_not_called()
        self.gh.assert_not_called()

    def test_batch_approval_must_match_exactly(self):
        for approval in ('', f"{'a' * 32}:baseline:1", f'{EXPERIMENT}:A:1',
                         f'{EXPERIMENT}:baseline:2', f'{EXPERIMENT}:baseline:1 '):
            self.batch = approval
            with self.subTest(approval=approval), self.assertRaisesRegex(ValueError, 'CI_BENCHMARK_BATCH'):
                benchmark.main(self.launch)
            Path(self.state).unlink()
        self.assertFalse(self.posts)

    def test_scaling_rechecks_head_and_background_before_each_post(self):
        for change in ('head', 'approval', 'batch', 'requested', 'waiting', 'pending', 'queued', 'in_progress', 'stop'):
            with self.subTest(change=change):
                self.batch = f'{EXPERIMENT}:baseline:2'

                def competing_work(*args, **kwargs):
                    response = self.gh_api(*args, **kwargs)
                    if kwargs['input']:
                        if change == 'head':
                            self.head = 'b' * 40
                        elif change == 'approval':
                            self.approved = 'b' * 40
                        elif change == 'batch':
                            self.batch = ''
                        elif change == 'stop':
                            Path(self.state + '.stop').touch()
                        else:
                            self.runs.append(dict(run_for(9), event='pull_request', status=change))
                    return response

                self.gh.side_effect = competing_work
                with self.assertRaisesRegex(ValueError, 'unrelated|main|stop requested|not approved'):
                    benchmark.main(self.launch + ['--replicas', '2', '--confirm-comparison'])
                self.assertEqual(len(self.posts), 1)
                with self.assertRaisesRegex(ValueError, 'stop|not concluded'):
                    benchmark.main(self.collect)
                self.posts.clear()
                self.runs.clear()
                self.head = self.approved = SHA
                Path(self.state).unlink()

    def test_dispatch_and_stop_are_bounded_and_isolated(self):
        self.batch = f'{EXPERIMENT}:A:3'
        self.token.return_value = 'b' * 32
        benchmark.main(self.launch + ['--replicas', '3', '--variant', 'A', '--confirm-comparison'])
        self.token.assert_not_called()
        self.assertEqual(self.posts, [(WORKFLOW + '/dispatches', {'ref': 'main', 'inputs': {
            'revision': SHA, 'experiment': EXPERIMENT, 'variant': 'A', 'replica': str(i), 'count': '3'}})
            for i in range(1, 4)])
        with self.assertRaises(FileExistsError):
            benchmark.main(self.launch)
        self.runs[1].update(status='completed', conclusion='success')
        self.runs.extend([run_for(4, 'A'), run_for(5), dict(run_for(6), display_title='Continuous Integration'),
                          dict(run_for(7), display_title=f'Benchmark {EXPERIMENT} A 1 extra')])
        benchmark.main(['--stop', self.state])
        self.assertIn('would cancel', self.stdout.getvalue())
        self.assertFalse(Path(self.state + '.stop').exists())
        self.assertEqual(len(self.posts), 3)
        benchmark.main(self.stop)
        self.assertTrue(Path(self.state + '.stop').exists())
        self.assertEqual(self.posts[3:], [('actions/runs/101/cancel', {}), ('actions/runs/103/cancel', {})])

    def test_stop_rechecks_conflicts_and_aggregates_only_unresolved_failures(self):
        self.batch = f'{EXPERIMENT}:baseline:5'
        benchmark.main(self.launch + ['--replicas', '5', '--confirm-comparison'])
        self.runs[2]['run_attempt'] = 2
        attempts = []

        def conflict(args, **kwargs):
            if args[4].endswith('/cancel'):
                attempts.append(int(args[4].split('/')[-2]))
                if attempts[-1] == 104:
                    self.runs[3].update(status='completed', conclusion='success')
                if attempts[-1] != 102:
                    return subprocess.CompletedProcess(args, 1, '')
            return self.gh_api(args, **kwargs)

        self.gh.side_effect = conflict
        with self.assertRaises(ValueError) as failure:
            benchmark.main(self.stop)
        self.assertEqual(attempts, [101, 102, 104, 105])
        self.assertEqual(self.runs[1]['conclusion'], 'cancelled')
        self.assertNotIn('baseline 4', str(failure.exception))
        for index in (1, 3, 5):
            self.assertIn(f'baseline {index}', str(failure.exception))
        self.assertIn('rerun', str(failure.exception))

    def test_never_cancel_ambiguous_mismatched_or_rerun_targets(self):
        benchmark.main(self.launch)
        for changes in ({'event': 'push'}, {'head_sha': 'b' * 40}, {'head_branch': 'topic'},
                        {'path': '.github/workflows/ci.yml'}, {'run_attempt': 2}, {'id': True}):
            with self.subTest(changes=changes), self.assertRaises(ValueError):
                self.runs = [dict(run_for(1), **changes)]
                benchmark.main(self.stop)
        self.runs = [run_for(1), dict(run_for(1), id=102)]
        with self.assertRaisesRegex(ValueError, 'ambiguous'):
            benchmark.main(self.stop)
        self.assertEqual(len(self.posts), 1)

    def test_stop_rechecks_identity_after_paginated_lookup(self):
        benchmark.main(self.launch)
        self.runs = [run_for(i) for i in range(10, 110)] + self.runs

        def rerun_after_listing(*args, **kwargs):
            response = self.gh_api(*args, **kwargs)
            if args[0][4].endswith('&page=2'):
                self.runs[-1]['run_attempt'] = 2
            return response

        self.gh.side_effect = rerun_after_listing
        with self.assertRaisesRegex(ValueError, 'rerun'):
            benchmark.main(self.stop)
        self.assertEqual(len(self.posts), 1)

    def test_stop_during_intent_flush_blocks_post(self):
        original = benchmark.record

        def interrupt(stream, value):
            original(stream, value)
            if isinstance(value, str):
                Path(self.state + '.stop').touch()

        with patch.object(benchmark, 'record', interrupt), self.assertRaisesRegex(ValueError, 'stop requested'):
            benchmark.main(self.launch)
        self.assertFalse(self.posts)

    def test_lost_dispatch_response_requires_stop_before_partial_collection(self):
        def lost(*args, **kwargs):
            response = self.gh_api(*args, **kwargs)
            if kwargs['input']:
                raise subprocess.TimeoutExpired('gh', 30)
            return response

        self.gh.side_effect = lost
        with self.assertRaises(subprocess.TimeoutExpired):
            benchmark.main(self.launch)
        self.gh.side_effect = self.gh_api
        with self.assertRaisesRegex(ValueError, 'stop'):
            benchmark.main(self.collect)
        with self.assertRaises(FileExistsError):
            benchmark.main(self.launch)
        benchmark.main(self.stop)
        self.assertEqual(len(self.posts), 2)
        self.assertEqual(self.posts[-1], ('actions/runs/101/cancel', {}))
        self.jobs = []
        benchmark.main(self.collect)
        result = json.loads(self.output.read_text())
        self.assertIs(result['partial'], True)
        self.assertEqual(result['requested_replicas'], 1)
        self.assertEqual(result['replicas'][0]['jobs'], [])
        self.assertIsNone(result['replicas'][0]['created_at'])
        self.assertIsNone(result['replicas'][0]['run_started_at'])

    def test_stopped_partial_batch_requires_settlement_and_preserves_indexes(self):
        self.batch = f'{EXPERIMENT}:baseline:3'

        def interrupt(*args, **kwargs):
            response = self.gh_api(*args, **kwargs)
            if kwargs['input'] and len(self.runs) == 2:
                self.batch = ''
            return response

        self.gh.side_effect = interrupt
        with self.assertRaisesRegex(ValueError, 'not approved'):
            benchmark.main(self.launch + ['--replicas', '3', '--confirm-comparison'])
        self.gh.side_effect = self.gh_api
        second = self.runs.pop()
        self.runs.clear()
        with self.assertRaisesRegex(ValueError, 'not visible'):
            benchmark.main(self.stop)
        with self.assertRaisesRegex(ValueError, 'missing'):
            benchmark.main(self.collect)
        self.runs.append(second)
        with self.assertRaisesRegex(ValueError, 'not concluded'):
            benchmark.main(self.collect)
        second.update(status='completed', conclusion='success')
        self.jobs = [dict(job(102), conclusion='success')]
        second['run_attempt'] = 2
        with self.assertRaisesRegex(ValueError, 'rerun'):
            benchmark.main(self.collect)
        second['run_attempt'] = 1
        self.stderr.truncate(0)
        self.stderr.seek(0)
        benchmark.main(self.collect)
        self.assertIn('baseline 1', self.stderr.getvalue())
        result = json.loads(self.output.read_text())
        self.assertIs(result['partial'], True)
        self.assertEqual(result['requested_replicas'], 3)
        self.assertEqual([r['id'] for r in result['replicas']], [2])
        self.assertEqual(result['replicas'][0]['jobs'][0]['conclusion'], 'success')

    def test_collect_new_sanitized_first_attempt_receipt(self):
        benchmark.main(self.launch)
        self.runs[0].update(created_at='2026-12-01T12:34:50Z', run_started_at='2026-12-01T12:34:52Z')
        benchmark.main(self.stop)
        benchmark.main(self.collect)
        result = json.loads(self.output.read_text(encoding='utf-8'))
        when = json.loads(Path(self.state).read_text().splitlines()[1])
        self.assertRegex(when, r'T\d\d:\d\d:\d\d\+00:00$')
        expected = {k: job(101)[k] for k in ('name', 'labels', 'conclusion', 'created_at', 'started_at', 'completed_at')}
        self.assertEqual(result, dict(experiment=EXPERIMENT, revision=SHA, variant='baseline',
                                      requested_replicas=1, partial=False, replicas=[
            dict(id=1, submitted_at=when, run_id=101, attempt=1, conclusion='cancelled', jobs=[expected],
                 created_at='2026-12-01T12:34:50Z', run_started_at='2026-12-01T12:34:52Z')]))
        with self.assertRaises(FileExistsError):
            benchmark.main(self.collect)

    def test_dispatched_batch_cannot_hide_missing_replica_as_partial(self):
        self.batch = f'{EXPERIMENT}:baseline:2'
        benchmark.main(self.launch + ['--replicas', '2', '--confirm-comparison'])
        benchmark.main(self.stop)
        self.runs.pop()
        with self.assertRaisesRegex(ValueError, 'missing'):
            benchmark.main(self.collect)
        self.assertFalse(self.output.exists())

    def test_collect_refuses_unfinished_or_invalid_evidence_without_output(self):
        benchmark.main(self.launch)
        with self.assertRaisesRegex(ValueError, 'not concluded'):
            benchmark.main(self.collect)
        benchmark.main(self.stop)
        for key in ('created_at', 'run_started_at'):
            self.runs[0][key] = 'yesterday'
            with self.subTest(key=key), self.assertRaisesRegex(ValueError, 'timestamp'):
                benchmark.main(self.collect)
            self.runs[0][key] = None
        self.runs[0]['conclusion'] = 'failure'
        for jobs in ([], [job(101), job(101)], [job(102)], [dict(job(101), run_attempt=2)],
                     [dict(job(101), status='queued')], [dict(job(101), started_at='yesterday')]):
            with self.subTest(jobs=jobs), self.assertRaises(ValueError):
                self.jobs = jobs
                benchmark.main(self.collect)
        self.runs.clear()
        with self.assertRaisesRegex(ValueError, 'missing'):
            benchmark.main(self.collect)
        self.assertFalse(self.output.exists())

    def test_bad_status_response_does_not_mean_idle(self):
        for response in (subprocess.CompletedProcess([], 1, 'private error'),
                         subprocess.CompletedProcess([], 0, '{"total_count": 1, "workflow_runs": []}')):
            self.gh.side_effect = None
            self.gh.return_value = response
            with self.assertRaisesRegex(ValueError, 'failed|incomplete'):
                benchmark.main(self.launch)
            Path(self.state).unlink()
        self.assertFalse(self.posts)
