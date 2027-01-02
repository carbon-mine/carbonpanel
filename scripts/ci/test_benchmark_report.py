# SPDX-License-Identifier: MPL-2.0
from datetime import datetime, timedelta, timezone
import json
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest

from . import benchmark_report as report
from .ci_report import SUITE_DEFINITIONS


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
