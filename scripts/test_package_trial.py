# SPDX-License-Identifier: MPL-2.0
import unittest
from collections import Counter

from scripts.package_trial import matrix, tree_rss
from scripts.race_matrix import race_matrix


class PackageTrialTests(unittest.TestCase):
    trial = dict(GITHUB_EVENT_NAME='pull_request', GITHUB_HEAD_REF='ci/oss-595-package-experiment',
                 GITHUB_BASE_REF='ci/oss-588-reviewed-base', GITHUB_RUN_ATTEMPT='2')

    def test_no_changes_outside_the_experiment(self):
        for override in (dict(GITHUB_EVENT_NAME='push'), dict(GITHUB_EVENT_NAME='merge_group'),
                         dict(GITHUB_HEAD_REF='topic'), dict(GITHUB_BASE_REF='main'),
                         dict(GITHUB_RUN_ATTEMPT='21')):
            with self.subTest(override=override):
                self.assertEqual(matrix({**self.trial, **override}), race_matrix())

    def test_process_tree_counts_concurrent_siblings_and_descendants_only(self):
        table = '15 14 300\n12 11 200\n13 11 100\n14 13 200\n11 10 10\n16 10 900'
        self.assertEqual(tree_rss(11, table), 810)
        self.assertEqual(tree_rss(17, table), 0)

    def test_three_blocks_and_spare_cover_every_variant(self):
        for start in (1, 6, 11, 16):
            observed = Counter()
            for attempt in range(start, start + 5):
                rows = matrix(dict(self.trial, GITHUB_RUN_ATTEMPT=str(attempt)))
                count = len(rows) - 2
                parallel = rows[0]['parallel']
                self.assertEqual(rows, [dict(r, parallel=parallel, trial=True)
                                        for r in race_matrix(packages=count)])
                observed[count, parallel] += 1
            self.assertEqual(observed, Counter([(1, 1), (2, 1), (2, 2), (3, 1), (3, 2)]))
