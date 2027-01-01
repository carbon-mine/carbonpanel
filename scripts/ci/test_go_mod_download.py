# SPDX-License-Identifier: MPL-2.0
"""Exercise the actual dependency subprocess boundary with recorded failure shape."""
from pathlib import Path
import contextlib
import io
import subprocess
import sys
import tempfile
import unittest

from .go_mod_download import download


class GoModuleDownloadTests(unittest.TestCase):
    def exercise(self, failures):
        with tempfile.TemporaryDirectory() as directory:
            source, counter = Path(directory) / "fetch.py", Path(directory) / "attempts"
            source.write_text(
                "from pathlib import Path\nimport sys\n"
                "counter = Path(sys.argv[1])\n"
                "attempt = int(counter.read_text()) + 1 if counter.exists() else 1\n"
                "counter.write_text(str(attempt))\n"
                f"if attempt <= {failures}:\n"
                "    sys.exit(1)\n", encoding="utf-8")
            with contextlib.redirect_stdout(io.StringIO()):
                result = download((sys.executable, str(source), str(counter)), delay=0)
            return result, int(counter.read_text())

    def test_flat_release_launcher_forwards_download_status_from_another_cwd(self):
        source = Path(__file__).resolve().parents[1] / "go_mod_download.py"
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp) / "pinned checkout" / "scripts"
            package = directory / "ci"
            package.mkdir(parents=True)
            (package / "__init__.py").touch()
            launcher = directory / source.name
            launcher.write_bytes(source.read_bytes())
            (package / source.name).write_text("def download(): return 23\n", encoding="utf-8")
            result = subprocess.run([sys.executable, "-E", str(launcher)], cwd=tmp,
                                    capture_output=True, text=True)
            self.assertEqual(result.returncode, 23, result.stderr)

    def test_transport_failure_recovers_before_checks_start(self):
        self.assertEqual(self.exercise(2), (0, 3))

    def test_persistent_failure_still_fails_the_job(self):
        self.assertEqual(self.exercise(9), (1, 3))

    def test_success_has_no_duplicate_download(self):
        self.assertEqual(self.exercise(0), (0, 1))


if __name__ == "__main__":
    unittest.main()
