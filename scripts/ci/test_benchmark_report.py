# SPDX-License-Identifier: MPL-2.0
from datetime import datetime, timedelta, timezone
import json
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from . import benchmark, benchmark_report as report
from .ci_report import SUITE_DEFINITIONS
from .test_benchmark import EXPERIMENT, SHA, job as cancelled_gate, run_for


def iso(offset):
    return (datetime(2026, 1, 1, tzinfo=timezone.utc) + timedelta(seconds=offset)).isoformat()


def receipt(number=1, variant='baseline', size=1, gate_end=15):
    names = [n for suite, group in SUITE_DEFINITIONS if suite != 'Gate' for n in group]
    counts = (1, 2) if variant == 'baseline' else (2, 3)
    for suite, count in zip(('Packages', 'Services'), counts):
        names.extend(f'Race / {suite} · {i} of {count}' for i in range(1, count + 1))
    replicas = []
    for i in range(size):
        offset = i * 3
        jobs = []
        for name in names + ['Benchmark / Gate']:
            created, start, end = 1, 2, 6
            if name.startswith(('Browser /', 'Windows /', 'Race /')):
                start, end = 7, 11
            if name == 'Browser / Firefox & WebKit':
                created = 7
            if name.startswith('Race / Services · 2'):
                end = 13
            if name == 'Benchmark / Gate':
                start, end = 14, gate_end
            label = {'Windows / Runtime': 'windows-latest', 'Backend / Lint & Vet': 'blacksmith-4vcpu-ubuntu-2404'}
            jobs.append(dict(name=name, created_at=iso(offset + created), started_at=iso(offset + start),
                             completed_at=iso(offset + end), labels=[label.get(name, 'ubuntu-latest')],
                             conclusion='success'))
        replicas.append(dict(id=i + 1, submitted_at=iso(offset), run_id=number * 10 + i, attempt=1,
                             conclusion='success', jobs=jobs[::-1]))
    return dict(experiment=f'{number:032x}', variant=variant, revision='a' * 40, replicas=replicas)


class BenchmarkReportTests(unittest.TestCase):
    def test_staggered_batch_joins_current_scope_and_all_shards(self):
        row = report.compare([receipt(size=2)])['batches'][0]
        self.assertEqual((row['mean_s'], row['median_s'], row['batch_s']), (15, 15, 18))
        self.assertEqual(row['successes_per_hour'], 400)
        self.assertEqual(row['start_skew_s'], 3)
        self.assertEqual(row['last_queued_start_s'], 17)
        self.assertEqual(row['median_runner_wait_s'], 1)
        first = row['replicas'][0]
        self.assertEqual(first['submission_to_creation_s'], 1)
        self.assertEqual(first['slowest_over_median'], {'Packages': None, 'Services': 6 / 5})
        waits = {j['name']: j['runner_wait_s'] for j in first['jobs']}
        self.assertEqual(len(waits), 20)
        self.assertEqual(waits['Browser / Firefox & WebKit'], 0)
        for name in ('Windows / Runtime', 'Browser / Accessibility, World View, OIDC & Recovery',
                     'Race / Packages · 1 of 1', 'Benchmark / Gate'):
            self.assertEqual(waits[name], 1, name)
        self.assertEqual(row['peak'], 24)
        self.assertAlmostEqual(row['mean_busy'], 158 / 18)
        self.assertAlmostEqual(row['runner_minutes'], 158 / 60)
        self.assertEqual(row['pools']['blacksmith-4vcpu-ubuntu-2404']['peak'], 2)
        self.assertAlmostEqual(row['pools']['windows-latest']['mean_busy'], 8 / 18)

    def test_same_load_medians_and_unpaired_differences(self):
        data = report.compare([receipt(1, gate_end=40), receipt(2, gate_end=16), receipt(3, gate_end=21),
                               receipt(4, 'A'), receipt(5, 'A', size=3)])
        cells = {(c['size'], c['variant']): c for c in data['grid']}
        self.assertEqual(cells[1, 'baseline']['medians']['batch_s'], 21)
        for key in ('mean_s', 'batch_s'):
            self.assertEqual(cells[1, 'A']['delta_vs_baseline'][key], -6)
            self.assertIsNone(cells[3, 'A']['delta_vs_baseline'][key])
        replica = data['batches'][3]['replicas'][0]
        self.assertEqual(len(replica['jobs']), 22)
        self.assertEqual(replica['slowest_over_median'], {'Packages': 1, 'Services': 1.5})

    def test_failed_and_cancelled_compute_is_charged_but_not_a_success(self):
        raw = receipt(size=2)
        first = raw['replicas'][0]
        first['conclusion'] = first['jobs'][0]['conclusion'] = 'failure'
        first['jobs'][1]['conclusion'] = 'cancelled'
        data = report.compare([raw])
        self.assertEqual(data['grid'][4]['unsuccessful'], 1)
        row = data['batches'][0]
        self.assertEqual(row['successes_per_hour'], 200)
        self.assertEqual(row['conclusions'], {'failure': 1, 'success': 1})
        self.assertIsNone(row['replicas'][0]['slowest_over_median']['Services'])
        charged = row['pools']['ubuntu-latest']['minutes_by_conclusion']
        self.assertAlmostEqual(charged['cancelled'], 6 / 60)
        self.assertAlmostEqual(charged['failure'], 1 / 60)
        first['conclusion'] = first['jobs'][0]['conclusion'] = 'cancelled'
        row = report.batch(raw)
        for key in ('batch_s', 'mean_s', 'successes_per_hour'):
            self.assertIsNone(row[key])

    def test_full_cancelled_replica_or_stopped_gate_excludes_the_entire_batch(self):
        for conclusion, gate in (('cancelled', 'success'), ('cancelled', 'failure'), ('cancelled', 'cancelled'),
                                 ('failure', 'cancelled'), ('failure', 'skipped')):
            with self.subTest(conclusion=conclusion, gate=gate):
                stopped = receipt(2, size=2, gate_end=60)
                first = stopped['replicas'][0]
                first['conclusion'] = conclusion
                first['jobs'][0]['conclusion'] = gate
                if gate == 'skipped':
                    first['jobs'][0].update(started_at=iso(61), completed_at=iso(60))
                data = report.compare([stopped, receipt(size=2)])
                self.assertEqual(data['grid'][4]['medians']['batch_s'], 18)
                self.assertEqual(data['grid'][4]['batches'], 1)
                row, = data['interrupted']
                self.assertEqual(row['conclusions'], {conclusion: 1, 'success': 1})
                self.assertGreater(row['observed_runner_minutes'], 0)

    def test_collected_cancellation_preserves_workflow_intervals_and_observed_cost(self):
        plan = dict(experiment=EXPERIMENT, revision=SHA, variant='baseline', replicas=1)
        run = dict(run_for(1), status='completed', conclusion='cancelled',
                   created_at=iso(2), run_started_at=iso(5))
        gate = dict(cancelled_gate(101), created_at=iso(8), started_at=iso(9), completed_at=iso(12))
        responses = [dict(total_count=1, workflow_runs=[run]), dict(total_count=1, jobs=[gate])]
        with TemporaryDirectory() as tmp, patch.object(benchmark, 'api', side_effect=responses):
            state, output = Path(tmp) / 'state', Path(tmp) / 'receipt'
            state.write_text('\n'.join(map(json.dumps, (plan, iso(0), 'dispatched'))), encoding='utf-8')
            benchmark.collect(state, output)
            data = report.compare([json.loads(output.read_text(encoding='utf-8'))])
        row, = data['interrupted']
        replica, = row['replicas']
        self.assertEqual(replica['submission_to_workflow_s'], 2)
        self.assertEqual(replica['workflow_to_attempt_s'], 3)
        self.assertEqual(replica['attempt_to_first_job_s'], 3)
        self.assertEqual(replica['submission_to_creation_s'], 8)
        self.assertIsNone(replica['jobs'][0]['runner_wait_s'])
        self.assertEqual(row['conclusions'], {'cancelled': 1})
        self.assertAlmostEqual(row['observed_runner_minutes'], 3 / 60)
        self.assertIsNone(row['runner_minutes'])
        self.assertEqual(data['grid'][0]['state'], 'interrupted')
        self.assertIn('observed runner min: 0.05', report.render(data))

    def test_partial_and_incomplete_batches_do_not_change_any_load_medians(self):
        partial = dict(receipt(2, size=3, gate_end=60), requested_replicas=3, partial=True)
        partial['replicas'].pop(1)
        cancelled = dict(receipt(3), requested_replicas=1, partial=False)
        cancelled['replicas'][0].update(conclusion='cancelled', jobs=[])
        data = report.compare([partial, cancelled, receipt(), receipt(4, size=3)])
        self.assertEqual(len(data['batches']), 2)
        first, second = data['interrupted']
        self.assertEqual(first['missing_replica_ids'], [2])
        self.assertGreater(first['observed_runner_minutes'], 0)
        self.assertIsNone(second['observed_runner_minutes'])
        self.assertEqual(second['conclusions'], {'cancelled': 1})
        for row in (first, second):
            self.assertIsNone(row['batch_s'])
        self.assertEqual(data['grid'][0]['medians']['batch_s'], 15)
        self.assertEqual(data['grid'][4]['state'], 'unrun')
        self.assertEqual(data['grid'][8]['medians']['batch_s'], 21)
        with self.assertRaisesRegex(ValueError, 'duplicate run ID'):
            report.compare([partial, dict(receipt(2), experiment='f' * 32)])

    def test_unexpanded_race_and_early_termination_keep_only_observed_work(self):
        expression = report.UNEXPANDED_RACE
        workflow = (Path(__file__).resolve().parents[2] / '.github/workflows/ci-benchmark.yml').read_text(encoding='utf-8')
        self.assertIn('name: ${{ ' + expression + ' }}', workflow)
        raw = receipt()
        first, = raw['replicas']
        jobs = {j['name']: j for j in first['jobs']}
        scope, gate = jobs[report.SCOPE], jobs[report.GATE]
        gate.update(conclusion='failure', started_at=iso(4), completed_at=iso(5))
        race = dict(gate, conclusion='cancelled')
        first.update(conclusion='failure', jobs=[scope, race, gate])
        for name, result in ((expression, 'skipped'), ('${{ ' + expression + ' }}', 'cancelled')):
            race.update(name=name, conclusion=result)
            row, = report.compare([raw])['interrupted']
            self.assertEqual(row['conclusions'], {'failure': 1})
            self.assertAlmostEqual(row['observed_runner_minutes'], (5 if result == 'skipped' else 6) / 60)
            for job in row['replicas'][0]['jobs'][1:]:
                self.assertIsNone(job['runner_wait_s'])
        race['name'] += '!'
        with self.assertRaisesRegex(ValueError, 'unexpected'):
            report.batch(raw)

    def test_partial_metadata_cannot_hide_invalid_replica_ids_or_success(self):
        raw = dict(receipt(), requested_replicas=2, partial=True)
        first, = raw['replicas']
        self.assertFalse(report.batch(dict(raw, requested_replicas=1))['comparable'])
        for change in (dict(requested_replicas=True), dict(requested_replicas=4), dict(partial=1), dict(replicas=[]),
                       dict(partial=False), dict(replicas=[first, first]), dict(replicas=[dict(first, id=3)]),
                       dict(replicas=[dict(first, jobs=first['jobs'][:1])])):
            with self.subTest(change=change), self.assertRaises(ValueError):
                report.batch(dict(raw, **change))

    def test_known_chronology_survives_gaps(self):
        raw = receipt()
        first, = raw['replicas']
        first.update(created_at=None, run_started_at=iso(1))
        result, = report.batch(raw)['replicas']
        self.assertIsNone(result['workflow_to_attempt_s'])
        self.assertEqual(result['submission_to_attempt_s'], 1)
        self.assertEqual(result['attempt_to_gate_s'], 14)
        for change in (dict(created_at=iso(2)), dict(run_started_at=iso(3)),
                       dict(created_at=iso(-1), run_started_at=None)):
            with self.subTest(change=change), self.assertRaises(ValueError):
                report.batch(dict(raw, replicas=[dict(first, **change)]))
        jobs = {j['name']: j for j in first['jobs']}
        for created, start in ((iso(1), iso(30)), (iso(20), None)):
            jobs[report.SCOPE].update(created_at=created, started_at=start, completed_at=None)
            jobs['Windows / Runtime']['started_at'] = None
            with self.assertRaisesRegex(ValueError, 'prerequisite'):
                report.batch(raw)

    def test_missing_times_do_not_fabricate_wait_or_free_compute(self):
        raw = receipt()
        jobs = {j['name']: j for j in raw['replicas'][0]['jobs']}
        jobs['CI / Change Scope']['completed_at'] = None
        jobs['Windows / Runtime']['created_at'] = None
        data = report.compare([raw, receipt(2)])
        row = data['batches'][0]
        for key in ('median_runner_wait_s', 'last_queued_start_s', 'runner_minutes', 'peak', 'mean_busy'):
            self.assertIsNone(row[key])
            self.assertIsNone(data['grid'][0]['medians'][key])
        self.assertEqual(row['mean_s'], 15)
        self.assertAlmostEqual(row['pools']['windows-latest']['runner_minutes'], 4 / 60)
        for j in row['replicas'][0]['jobs']:
            if j['name'].startswith(('Race /', 'Browser /', 'Windows /', 'Benchmark /')):
                self.assertIsNone(j['runner_wait_s'])
        raw['replicas'][0]['submitted_at'] = None
        self.assertIsNone(report.batch(raw)['batch_s'])

    def test_refuse_bogus_cells_and_inconsistent_timestamps(self):
        raw = receipt()
        for bad in (dict(raw, variant='B'), dict(raw, variant='A'), dict(raw, experiment='invalid'),
                    dict(raw, replicas=[]), receipt(size=4), receipt(size=9)):
            with self.assertRaises(ValueError):
                report.compare([bad])
        jobs = raw['replicas'][0]['jobs']
        for change in (dict(jobs=jobs[:-1]), dict(jobs=jobs + jobs[:1]),
                       dict(attempt=2), dict(id=True), dict(id=2), dict(run_id=0),
                       dict(submitted_at='2026-01-01T00:00:00'), dict(conclusion='pass')):
            with self.subTest(change=change), self.assertRaises(ValueError):
                report.compare([dict(raw, replicas=[dict(raw['replicas'][0], **change)])])
        for change in (dict(name='Merge Queue Gate'), dict(name='CI / Run Report'),
                       dict(started_at=iso(12)), dict(completed_at=iso(10)), dict(conclusion='skipped')):
            bad = receipt()
            bad['replicas'][0]['jobs'][0].update(change)
            with self.subTest(change=change), self.assertRaises(ValueError):
                report.compare([bad])
        for other in (dict(receipt(2), revision='b' * 40), dict(receipt(2), experiment=raw['experiment']),
                      dict(receipt(2), replicas=raw['replicas'])):
            with self.assertRaises(ValueError):
                report.compare([raw, other])

    def test_offline_command_unrun_grid_and_sanitised_outputs(self):
        with TemporaryDirectory() as tmp:
            out = Path(tmp) / 'out'
            cmd = [sys.executable, '-m', 'scripts.ci.benchmark_report', str(out)]
            subprocess.run(cmd, check=True)
            data = json.loads((out / 'report.json').read_text(encoding='utf-8'))
            self.assertEqual(len(data['grid']), 20)
            self.assertEqual(data['batches'], [])
            for row in data['grid']:
                self.assertEqual(row['state'], 'unavailable' if row['variant'] in ('B', 'C') else 'unrun')
                self.assertIsNone(row['medians']['batch_s'])
            self.assertIn('simulation only', (out / 'report.html').read_text(encoding='utf-8'))
            source = Path(tmp) / 'receipt.json'
            raw = receipt()
            raw['replicas'][0]['jobs'][0]['labels'] = ['<script>private</script>']
            source.write_text(json.dumps(raw), encoding='utf-8')
            subprocess.run([*cmd, str(source)], check=True)
            page = (out / 'report.html').read_text(encoding='utf-8')
            machine = (out / 'report.json').read_text(encoding='utf-8')
            self.assertNotIn('private', machine + page)
            self.assertIn('Lint &amp; Vet', page)
            self.assertEqual(json.loads(machine)['batches'][0]['batch_s'], 15)
            refused = subprocess.run([*cmd, str(source), str(source)], capture_output=True)
            self.assertNotEqual(refused.returncode, 0)
            self.assertIn(b'duplicate experiment', refused.stderr)
            self.assertEqual(machine, (out / 'report.json').read_text(encoding='utf-8'))
            with self.assertRaisesRegex(ValueError, 'duplicate JSON key'):
                json.loads('{"variant":"A", "variant":"baseline"}', object_pairs_hook=report.unique_keys)
