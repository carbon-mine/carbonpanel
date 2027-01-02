# SPDX-License-Identifier: MPL-2.0
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

from . import chromium_trial as trial


PR = dict(GITHUB_EVENT_NAME='pull_request', GITHUB_REPOSITORY='carbon-mine/carbonpanel',
          HEAD_REPOSITORY='carbon-mine/carbonpanel', GITHUB_HEAD_REF='ci/oss-600-chromium-experiment',
          GITHUB_BASE_REF='ci/oss-588-current-base', GITHUB_RUN_ATTEMPT='3')


class ChromiumLayouts(unittest.TestCase):
    def test_whole_attempts_only_on_exact_pr(self):
        self.assertEqual(''.join(trial.layout(dict(PR, GITHUB_RUN_ATTEMPT=str(i)))
                                 for i in range(1, 13)), 'ABCCBABACABC')
        for key in PR:
            with self.subTest(key=key):
                self.assertEqual(trial.layout({k: v for k, v in PR.items() if k != key}), 'A')
                self.assertEqual(trial.layout({**PR, key: PR[key] + '-other'}), 'A')
        for event in ('push', 'merge_group', 'pull_request_target'):
            self.assertEqual(trial.layout(dict(PR, GITHUB_EVENT_NAME=event)), 'A')
        for attempt in ('', '0', '13', '03', '3.0'):
            self.assertEqual(trial.layout(dict(PR, GITHUB_RUN_ATTEMPT=attempt)), 'A')
        self.assertEqual(trial.layout(dict(PR, HEAD_REPOSITORY='fork/panel', GITHUB_REPOSITORY='fork/panel')), 'A')


class ChromiumBuild(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.env = dict(PR, GITHUB_SHA='a' * 40, GITHUB_RUN_ID='123', RUNNER_TEMP=str(self.root),
                        GITHUB_OUTPUT=str(self.root / 'outputs'))
        self.build = self.root / 'web/build'
        self.download = self.root / 'chromium-build'
        self.build.mkdir(parents=True)
        (self.build / '.gitkeep').touch()
        self.download.mkdir()
        (self.download / '.gitkeep').touch()
        (self.download / '.hidden').mkdir()
        (self.download / '.hidden/chunk.js').write_bytes(b'chunk')
        (self.download / 'index.html').write_bytes(b'shell')
        (self.download / 'version.json').write_bytes(b'{"version":"abc"}')
        self.env['BUILD_DIGEST'] = trial.fingerprint(self.download, self.env)

    def test_producer_and_two_isolated_consumers(self):
        def run(command):
            return subprocess.check_output([sys.executable, trial.__file__, command], cwd=self.root,
                                           env={**os.environ, **self.env}, text=True)

        shutil.copytree(self.download, self.build, dirs_exist_ok=True)
        receipt = run('fingerprint')
        output = Path(self.env['GITHUB_OUTPUT']).read_text(encoding='utf-8').strip()
        self.assertEqual(output, 'digest=' + self.env['BUILD_DIGEST'])
        for _ in range(2):
            shutil.rmtree(self.build)
            self.build.mkdir()
            (self.build / '.gitkeep').touch()
            self.assertEqual(run('verify'), receipt)
            self.assertEqual((self.build / '.hidden/chunk.js').read_bytes(), b'chunk')
            self.assertTrue((self.build / '.gitkeep').is_file())
            shutil.copytree(self.build, self.download)

    def test_refuse_other_revision_run_attempt_or_missing_digest(self):
        for key in ('GITHUB_SHA', 'GITHUB_RUN_ID', 'GITHUB_RUN_ATTEMPT', 'BUILD_DIGEST'):
            with self.subTest(key=key), self.assertRaisesRegex(ValueError, 'digest mismatch'):
                trial.restore(self.download, self.build, {**self.env, key: ''})
        self.assertFalse((self.build / 'index.html').exists())

    def test_refuse_incomplete_changed_extra_or_stale_files(self):
        (self.build / 'old.js').touch()
        with self.assertRaisesRegex(ValueError, 'unexpected'):
            trial.restore(self.download, self.build, self.env)
        (self.build / 'old.js').unlink()
        extra = self.download / 'extra.js'
        extra.touch()
        with self.assertRaisesRegex(ValueError, 'digest mismatch'):
            trial.restore(self.download, self.build, self.env)
        extra.unlink()
        chunk = self.download / '.hidden/chunk.js'
        chunk.write_bytes(b'other')
        with self.assertRaisesRegex(ValueError, 'digest mismatch'):
            trial.restore(self.download, self.build, self.env)
        chunk.unlink()
        with self.assertRaisesRegex(ValueError, 'digest mismatch'):
            trial.restore(self.download, self.build, self.env)
        for name in ('index.html', 'version.json', '.gitkeep'):
            path = self.download / name
            contents = path.read_bytes()
            path.unlink()
            with self.assertRaisesRegex(ValueError, 'missing build file'):
                trial.fingerprint(self.download, self.env)
            path.write_bytes(contents)
        self.assertFalse((self.build / 'index.html').exists())

    def test_refuse_symlinks_before_upload_or_restore(self):
        try:
            (self.download / 'link').symlink_to(self.build, target_is_directory=True)
        except OSError as exc:
            self.skipTest(f'cannot create directory symlink: {exc}')
        with self.assertRaisesRegex(ValueError, 'unsupported'):
            trial.fingerprint(self.download, self.env)
