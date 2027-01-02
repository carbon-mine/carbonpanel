# SPDX-License-Identifier: MPL-2.0
import json
from pathlib import Path
import re
import subprocess
import sys
import unittest

from . import ci_simulator as ci


class SchedulerTests(unittest.TestCase):
    def test_serial_and_uncontended_dependency_bound(self):
        # Two independent roots, then one blocked child and the gate.
        for slots, starts, finish, bound in [(1, [0, 3, 8, 10], 11, 11), (100, [0, 0, 3, 5], 6, 6)]:
            jobs = [ci.Job(1, 'a', 3), ci.Job(1, 'b', 5), ci.Job(1, 'c', 2, needs=('a',)),
                    ci.Job(1, ci.GATE, 1, needs=('a', 'b', 'c'))]
            capacity = {'hosted': slots}
            ci.simulate(jobs, capacity)
            self.assertEqual([j.start for j in jobs], starts)
            self.assertEqual(jobs[2].wait, starts[2] - 3)
            report = ci.summarize(jobs, {1: 0}, capacity)
            self.assertEqual(report['batch_s'], finish)
            self.assertEqual(report['lower_bound_s'], bound)
            self.assertEqual(report['pools']['hosted']['mean_busy'], 11 / finish)
            self.assertEqual(report['pools']['hosted']['peak'], min(slots, 2))

    def test_simultaneous_fifo_then_later_arrival_and_separate_pools(self):
        jobs = [ci.Job(1, ci.GATE, 4), ci.Job(2, ci.GATE, 2, created=1),
                ci.Job(3, ci.GATE, 3), ci.Job(0, 'build', 8, 'external')]
        capacity = dict(hosted=1, external=1)
        ci.simulate(jobs, capacity)
        self.assertEqual([j.start for j in jobs], [0, 7, 4, 0])
        report = ci.summarize(jobs, {1: 0, 2: 1, 3: 0}, capacity)
        self.assertEqual(report['developer_s'], [4, 8, 7])
        self.assertEqual(report['median_s'], 7)
        self.assertEqual(report['last_queued_start_s'], 7)
        self.assertEqual(report['successes_per_hour'], 1200)

    def test_cancellation_truncates_charge_and_clears_queue(self):
        jobs = [ci.Job(1, 'running', 20), ci.Job(1, 'queued', 3),
                ci.Job(1, ci.GATE, 1, needs=('running', 'queued')), ci.Job(2, ci.GATE, 2)]
        ci.simulate(jobs, {'hosted': 1}, {1: 4})
        self.assertEqual([j.start for j in jobs], [0, None, None, 4])
        report = ci.summarize(jobs, {1: 0, 2: 0}, {'hosted': 1})
        self.assertEqual(report['gate_results'], ['cancelled', 'success'])
        self.assertEqual(report['developer_s'], [None, 6])
        self.assertEqual(report['runner_minutes'], 6 / 60)
        self.assertEqual(report['pools']['hosted']['runner_minutes']['cancelled'], 4 / 60)
        self.assertEqual(report['successes_per_hour'], 600)
        self.assertIsNone(report['lower_bound_s'])

    def test_shard_balance_counts_unstarted_siblings_when_checking_completeness(self):
        jobs = [ci.Job(1, f'packages-{i}', 2) for i in (1, 2, 3)]
        jobs.append(ci.Job(1, ci.GATE, 1, needs=tuple(j.name for j in jobs)))
        ci.simulate(jobs, {'hosted': 2}, {1: 2})
        self.assertEqual([j.result for j in jobs], ['success', 'success', 'cancelled', 'cancelled'])
        report = ci.summarize(jobs, {1: 0}, {'hosted': 2})
        self.assertNotIn('packages', report['slowest_over_median'])

    def test_failed_scope_skips_dependants_but_runs_and_fails_gate(self):
        jobs = [ci.Job(1, 'scope', 3, fails=True), ci.Job(1, 'race', 4, needs=('scope',)),
                ci.Job(1, ci.GATE, 1, needs=('scope', 'race'))]
        ci.simulate(jobs, {'hosted': 2})
        self.assertEqual([j.result for j in jobs], ['failed', 'skipped', 'failed'])
        report = ci.summarize(jobs, {1: 0}, {'hosted': 2})
        self.assertEqual(report['batch_s'], 4)
        self.assertEqual(report['successes_per_hour'], 0)
        self.assertEqual(report['pools']['hosted']['runner_minutes']['failed'], 4 / 60)

    def test_refuse_blocked_or_impossible_schedules(self):
        with self.assertRaisesRegex(ValueError, 'cycle'):
            ci.simulate([ci.Job(1, 'a', 2, needs=('a',))], {'hosted': 1})
        with self.assertRaises(ValueError):
            ci.simulate([ci.Job(1, 'a', 2)], {'hosted': 0})


class ForecastTests(unittest.TestCase):
    def setUp(self):
        self.baseline, self.traces = ci.observations()

    def test_reviewed_totals_and_race_wait_after_scope(self):
        for key, gate, seconds, waits in zip(ci.TRAIN, [1196, 1169, 1724], [5140, 4924, 5176],
                                            [[27, 32, 32], [18, 2, 2], [1, 1, 20]], strict=True):
            jobs = {j.name: j for j in self.traces[key]}
            self.assertEqual(jobs[ci.GATE].end, gate)
            self.assertEqual(sum(j.seconds for j in jobs.values()), seconds)
            self.assertEqual([jobs[n].wait for n in ci.RACE], waits)

    def test_snapshot_matches_pr_needs_matrix_and_conditional_runner_routes(self):
        source = (Path(__file__).parents[2] / '.github/workflows/ci.yml').read_text(encoding='utf-8')
        blocks = re.split(r'^  ([\w-]+):\s*$', source.split('\njobs:\n')[1], flags=re.M)
        workflow = dict(zip(blocks[1::2], blocks[2::2], strict=True))
        race = workflow['test-race']
        if 'needs.scope.outputs.race_matrix' in race:
            # The literal JSON fallback in a generated matrix is main's full lane.
            from .race_matrix import race_matrix
            self.assertIn('python3 scripts/ci/race_matrix.py', workflow['scope'])
            lanes = [row['lane'] for row in race_matrix()]
        else:
            lanes = json.loads(re.search(r"'pull_request' && '(\[.*?\])'", race)[1])
        self.assertEqual(tuple(lanes), ci.RACE)
        graph = {j.name: j for j in ci.graph(self.baseline)}
        # The historical trace predates the temporary OSS-600 setup edge.
        # Check it explicitly without inventing producer timings for that trace.
        producer = workflow['chromium-build']
        self.assertIn("    if: github.event_name == 'pull_request' && needs.scope.outputs.chromium_layout == 'C'\n", producer)
        self.assertIn('    needs: scope\n', producer)
        self.assertIn('    runs-on: ubuntu-24.04\n', producer)
        self.assertEqual(graph.keys(), (workflow.keys() - {'test-race', 'chromium-build'}) | set(lanes))
        for name, job in graph.items():
            block = workflow['test-race' if name in lanes else name]
            self.assertEqual(job.pool == 'external', 'BLACKSMITH_ENABLED' in block)
            if name == ci.GATE:
                needs = set(re.findall(r'^      - ([\w-]+)$', block, re.M))
                self.assertIn('test-race', needs)
                self.assertEqual(set(job.needs), (needs - {'test-race'}) | set(lanes))
            elif name == ci.CHROMIUM:
                self.assertEqual(job.needs, ())
                self.assertIn('    needs: [scope, chromium-build]\n', block)
                self.assertIn('needs.scope.outputs.chromium_matrix', block)
            else:
                self.assertEqual(list(job.needs), re.findall(r'^    needs: (.+)$', block, re.M))

    def test_paired_selection_and_repeated_setup(self):
        b = ci.forecast(self.baseline, 'B', 'full')
        self.assertEqual(sum(b.values()) - sum(self.baseline.values()), 2 * 136 + 2 * 7 + 56)
        self.assertEqual(ci.forecast(self.baseline, 'C', 'unknown'), b)
        self.assertEqual(ci.forecast(self.baseline, 'C', 'full'), b)
        eligible = ci.forecast(self.baseline, 'C', 'eligible')
        self.assertEqual(eligible, {k: v for k, v in b.items()
                                    if k not in ('chromium-1', 'chromium-2', ci.CROSS_ENGINE)})
        cold = ci.forecast(self.baseline, 'B', 'full', cold=True)
        self.assertEqual(sum(cold.values()) - sum(b.values()), 5 * 60)
        for variant in ('baseline', 'A', 'B', 'C'):
            full = ci.forecast(self.baseline, variant, 'full')
            presentation = ci.forecast(self.baseline, variant, 'presentation')
            self.assertEqual(presentation, {k: v for k, v in full.items()
                                           if k not in ci.WINDOWS and not k.startswith(('packages', 'services-'))})

    def test_deterministic_sweep_and_capacity(self):
        for variant in ('baseline', 'A', 'B', 'C'):
            for size in (1, 2, 3, 5, 8):
                for capacity, stagger in [(dict(hosted=20, external=4), 0), (dict(hosted=10, external=2), 60)]:
                    args = (self.baseline, variant, size, 'mixed', capacity, stagger)
                    row = ci.replay(*args)
                    self.assertEqual(row, ci.replay(*args))
                    self.assertEqual(row['gate_results'], ['success'] * size)
                    self.assertLessEqual(row['lower_bound_s'], row['batch_s'])
                    self.assertEqual(set(row['unrelated_wait_s']), {'CodeQL', 'build-inputs', 'other-repo'})
                    for pool, cap in capacity.items():
                        self.assertGreater(row['pools'][pool]['peak'], 0)
                        self.assertLessEqual(row['pools'][pool]['peak'], cap)

    def test_cancellation_before_launch_has_no_gate_time_or_execution(self):
        row = ci.replay(self.baseline, 'baseline', 1, 'full', dict(hosted=20, external=4), cancel_at=0, raw=True)
        self.assertIsNone(row['batch_s'])
        self.assertEqual(row['runner_minutes'], 0)
        self.assertTrue(all(j['execution_s'] is None for j in row['jobs'] if j['replica']))

    def test_shard_balance_uses_only_complete_replica_groups(self):
        capacity = dict(hosted=20, external=4)
        # At 800s only services-1 has finished on the cancelled replica.
        partial = ci.replay(self.baseline, 'baseline', 1, 'full', capacity, cancel_at=800)
        self.assertNotIn('services', partial['slowest_over_median'])
        paired = ci.replay(self.baseline, 'baseline', 2, 'full', capacity, cancel_at=800)
        expected = 1033 / ((776 + 1033) / 2)
        self.assertEqual(paired['slowest_over_median']['services'], expected)
        # Completing the siblings suffices even if the gate is later cancelled.
        complete = ci.replay(self.baseline, 'baseline', 1, 'full', capacity, cancel_at=1100)
        self.assertEqual(complete['slowest_over_median']['services'], expected)

    def test_offline_entry_point_separates_control_from_predictions(self):
        result = json.loads(subprocess.check_output([sys.executable, ci.__file__, '--raw']))
        observed = result['observed']['53147495907/1']
        self.assertEqual(observed['batch_s'], 1170)
        self.assertEqual(observed['attempt_to_gate_s'], [1170])
        self.assertNotIn('developer_s', observed)
        self.assertIn('developer_s', result['hypothetical'][0])
        prediction = result['held_out_prediction']
        self.assertEqual(prediction['batch_s'], 1144)
        jobs = {j['name']: j for j in prediction['jobs']}
        self.assertEqual(jobs.keys(), self.baseline.keys())
        gate = jobs[ci.GATE]
        self.assertEqual((gate['start'], gate['end'], gate['execution_s'], gate['wait']), (1142, 1144, 2, 0))
        self.assertAlmostEqual(result['held_out_error_pct']['runner_minutes'], 100 * (5007 / 4626 - 1))
        self.assertEqual(len(result['hypothetical']), 20)
        self.assertEqual(len(result['hypothetical'][0]['jobs']), 23)
