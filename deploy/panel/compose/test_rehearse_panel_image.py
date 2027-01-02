# SPDX-License-Identifier: MPL-2.0
"""Exercise the seeded SQLite rehearsal without Docker or an installed panel."""

from contextlib import closing
from pathlib import Path
import shutil
import sqlite3
from subprocess import CompletedProcess
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from deploy.panel.compose import rehearse_panel_image as rehearsal


RESTARTS = ("seeded base", "interrupt candidate", "recover candidate", "rollback base")


class RehearsePanelImageTests(unittest.TestCase):
    def rehearse(self, *, skip_open=None, wrong_inventory=None):
        scratch = TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        work = Path(scratch.name).resolve()
        data = work / "data"
        live = data / "carbon-panel.db"
        backup = data / "carbon-panel.db.pre-migrate.bak"
        snapshot = work / "carbon-panel-db-test.sqlite"

        def boot(root, image, phase, *, interrupt=False):
            self.assertEqual(root, work)
            self.assertEqual(image, "candidate" if "candidate" in phase else "base")
            self.assertEqual(interrupt, phase == "interrupt candidate")
            if phase == skip_open:
                return  # Healthy, but using another database; any old backup stays put.
            with closing(sqlite3.connect(live)) as db:
                if phase == "initialize base schema":
                    (data / "installation-id").write_text("fixture")
                    db.execute("""CREATE TABLE servers (id, name, mod_loader, mc_version,
                                  status, data_path, created_at, updated_at)""")
                    return
                backup.unlink(missing_ok=True)
                db.execute("VACUUM INTO ?", (str(backup),))
            if phase == wrong_inventory:
                with closing(sqlite3.connect(backup)) as db, db:
                    db.execute("DELETE FROM servers")

        def run(args, **kwargs):
            if args == ["bash", rehearsal.HERE / "snapshot-panel-db.sh", "--data-dir", data]:
                shutil.copyfile(live, snapshot)
            else:
                self.assertEqual(args[:-1], ["bash", rehearsal.HERE / "compose-upgrade-rollback.sh",
                                            "--apply", "--data-dir", data, "--snapshot"])
                if not args[-1].is_file():
                    return CompletedProcess(args, 1, stderr=b"snapshot not found")
                self.assertEqual(args[-1], snapshot)
                shutil.copyfile(snapshot, live)
            return CompletedProcess(args, 0)

        with patch.object(rehearsal, "boot", boot), patch.object(rehearsal.subprocess, "run", run):
            rehearsal.rehearse(work, "base", "candidate")

    def test_fresh_seeded_backups_pass(self):
        self.rehearse()

    def test_healthy_restart_without_opening_seeded_database_fails(self):
        for phase in RESTARTS:
            with self.subTest(phase=phase), self.assertRaisesRegex(RuntimeError, phase + ": missing fresh"):
                self.rehearse(skip_open=phase)

    def test_fresh_backup_without_seeded_inventory_fails(self):
        for phase in RESTARTS:
            with self.subTest(phase=phase), self.assertRaisesRegex(RuntimeError, "seeded inventory changed"):
                self.rehearse(wrong_inventory=phase)
