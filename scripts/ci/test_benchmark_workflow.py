# SPDX-License-Identifier: MPL-2.0
import re
import unittest

from . import benchmark_workflow as mirror
from .benchmark_report import topology
from .race_matrix import race_matrix


class BenchmarkMirrorTest(unittest.TestCase):
    def test_reproducible_manual_only_trusted_mirror(self):
        source = mirror.TARGET.read_text(encoding='utf-8')
        self.assertEqual(source, mirror.render(), 'regenerate: python3 -m scripts.ci.benchmark_workflow')
        header, jobs = source.split('\njobs:\n')
        self.assertEqual(re.findall(r'^  (\w+):$', header, re.M), ['workflow_dispatch'])
        self.assertIn('group: ci-benchmark-${{ inputs.experiment }}-${{ inputs.replica }}', header)
        self.assertIn('cancel-in-progress: false', header)
        self.assertIn('permissions:\n  contents: read', header)
        for forbidden in ('Merge Queue Gate', 'Go Race Detector', ': write', 'github.event',
                          'pull_request_target', 'vars.CI_FRONTEND_SELECTION', 'continue-on-error: true\n    runs-on:'):
            self.assertNotIn(forbidden, source)
        for clause in ("github.ref == 'refs/heads/main'", "github.run_attempt == '1'",
                       'github.sha == inputs.revision', 'vars.CI_BENCHMARK_REVISION == github.sha',
                       "vars.CI_BENCHMARK_BATCH == format('{0}:{1}:{2}', inputs.experiment, inputs.variant, inputs.count)",
                       'fromJSON(inputs.replica) <= fromJSON(inputs.count)',
                       "github.repository == 'carbon-mine/carbonpanel'"):
            self.assertIn(clause, mirror.GUARD)
        blocks = dict(re.findall(r'^  ([\w-]+):\n(.*?)(?=^  [\w-]+:|\Z)', jobs, re.M | re.S))
        self.assertEqual(len(blocks), 18)
        gate = blocks.pop('benchmark-gate')
        self.assertTrue(gate.startswith('    name: Benchmark / Gate\n    if: always() && ' + mirror.GUARD + '\n'))
        self.assertEqual(set(re.findall(r'^      - ([\w-]+)$', gate, re.M)), blocks.keys())
        self.assertIn("job['result'] != 'success'", gate)
        self.assertTrue(all(b.startswith('    if: ' + mirror.GUARD + '\n') for b in blocks.values()))
        self.assertIn('python3 scripts/ci/race_ci.py "${args[@]}" --timings', blocks['test-race'])
        self.assertIn('fail-fast: false', blocks['test-race'])
        self.assertIn('--count 2 --parallel 2', blocks['test-race'])
        self.assertIn('split services "${RACE_LANE#services-}" 3', blocks['test-race'])
        self.assertEqual(jobs.count('--packaged-routes-only'), 2)
        for variant, layout in [('baseline', (1, 2)), ('A', (2, 3))]:
            names = {re.search(r'^    name: (.*)$', block, re.M)[1]
                     for key, block in blocks.items() if key != 'test-race'}
            names.update('Race / {suite} · {index} of {total}'.format(**row) for row in race_matrix(*layout))
            self.assertEqual(names | {'Benchmark / Gate'}, topology(variant).keys())
