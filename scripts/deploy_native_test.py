"""Exercise the real filesystem and SQLite transaction with stand-in services."""

import json
import os
import shutil
import sqlite3
import subprocess
import tempfile
import unittest
from contextlib import closing
from pathlib import Path
from unittest.mock import patch

import deploy_native as deploy

OLD, NEW = "a" * 40, "b" * 40


class Services:
    def __init__(self, root, db):
        self.root, self.db = root, db
        self.events = []
        self.running = {deploy.BOT, deploy.RENDERER}
        self.fault = None

    def preflight(self):
        self.events.append("preflight")
        deploy.require(self.fault != "duplicate", "duplicate writer")

    def stop(self, name):
        self.events.append("stop " + name)
        if self.fault == "stop" and name == deploy.BOT:
            raise deploy.ReleaseError("stop failed")
        self.running.discard(name)
        if name == deploy.BOT and self.fault == "late":
            self.write("INSERT INTO conversation_jobs VALUES ('queued')")
        if name == deploy.BOT and self.fault == "wal":
            Path(str(self.db) + "-wal").write_bytes(b"not empty")

    def start_and_check(self, endpoint):
        assert endpoint == "http://127.0.0.1:9123/healthz"
        version = deploy.version(self.root / "bin")
        self.events.append("start " + version[0])
        deploy.verify(self.root / "bin")
        assert self.root.joinpath("data/active").exists()
        assert json.loads((self.root / "runtime.json").read_bytes())["BOT_BUILD_VERSION"] == version
        self.running.add(deploy.RENDERER)
        if self.fault == "renderer" and version == NEW:
            raise deploy.ReleaseError("renderer unavailable")
        self.running.add(deploy.BOT)
        if self.fault == "channel" and version == NEW:
            self.write("INSERT INTO outgoing_messages VALUES ('accepted')")
            raise deploy.ReleaseError("channel unavailable")
        if self.fault == "both":
            raise deploy.ReleaseError("recovery requires intervention")

    def write(self, sql):
        with closing(sqlite3.connect(self.db)) as db:
            db.execute(sql)
            db.commit()


class ReleaseTest(unittest.TestCase):
    def setUp(self):
        self.addCleanup(os.umask, os.umask(0o077))
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.root = Path(work.name).resolve() / "production"
        self.root.mkdir()
        for name in ("data", "tmp", "backups", "agents", "ops", "bin", "release"):
            (self.root / name).mkdir()
        self.marker = self.root / "data/active"
        self.marker.touch()
        self.db = self.root / "data/life-ustc-bot.db"
        self.host = Services(self.root, self.db)
        with closing(sqlite3.connect(self.db)) as db:
            db.executescript("""
                PRAGMA user_version=15;
                CREATE TABLE conversation_jobs(state);
                CREATE TABLE outgoing_messages(status);
                CREATE TABLE agent_runs(status);
                CREATE TABLE capability_executions(state);
                INSERT INTO conversation_jobs VALUES ('completed');
            """)
        self.config = self.root / "runtime.json"
        self.settings = {
            "BOT_DB_PATH": str(self.db),
            "BOT_BUILD_VERSION": OLD,
            "BOT_RENDER_ENDPOINT": "http://127.0.0.1:9123/render",
            "EXTRA": "$(false)\\nprivate-value",
        }
        self.original = json.dumps(self.settings).encode()
        self.config.write_bytes(self.original)
        self.candidate = self.root / "release"
        for path, revision in ((self.root / "bin", OLD), (self.candidate, NEW)):
            info = json.dumps({"modified": False, "revision": revision, "sqlite_schema": 15})
            deploy.atomic(path / deploy.BOT, ("#!/bin/sh\necho '" + info + "'\n").encode(), 0o700)
            deploy.atomic(path / deploy.RENDERER, revision.encode(), 0o700)
            deploy.atomic(path / "SHA256SUMS", deploy.manifest(path), 0o600)

    def activate(self):
        deploy.activate(self.root, self.candidate, NEW, self.host)

    def assert_old(self):
        self.assertEqual(deploy.version(self.root / "bin"), OLD)
        self.assertEqual(self.config.read_bytes(), self.original)
        self.assertEqual(self.host.running, {deploy.BOT, deploy.RENDERER})
        self.assertFalse((self.root / "tmp/deploy.pending").exists())

    def test_build_discovers_staged_module(self):
        stage = self.root / "tmp/release.fixture"
        stage.mkdir()
        (stage / "go.mod").write_text("module example.test/staged\n\ngo 1.26.0\n")
        (stage / "staged.go").write_text("package staged\nconst Answer = 42\n")
        local_go = self.root.parent / "toolchain/bin/go"
        local_go.parent.mkdir(parents=True)
        local_go.symlink_to(shutil.which("go"))
        env = deploy.build_environment(stage, self.root)
        self.assertEqual(env["PATH"].split(os.pathsep)[0], str(local_go.parent))
        subprocess.run(
            ["go", "build", "-mod=vendor", "-buildvcs=false", "-o", "staged.a", "."],
            cwd=stage,
            env=env,
            check=True,
        )
        self.assertGreater((stage / "staged.a").stat().st_size, 0)
        scratch = Path(env["TMPDIR"])
        self.assertEqual(scratch.parent, stage)
        deploy.owned(scratch, directory=True)
        self.assert_old()

    def test_online_snapshot_and_cutover(self):
        self.activate()
        self.assertEqual(
            self.host.events, ["preflight", "stop life-ustc-bot", "stop renderd", "start b"]
        )
        self.assertEqual(
            json.loads(self.config.read_bytes()), dict(self.settings, BOT_BUILD_VERSION=NEW)
        )
        (backup,) = (self.root / "backups").iterdir()
        deploy.check_stopped(backup / self.db.name)
        self.assertEqual(deploy.version(backup / "bin"), OLD)
        self.assertFalse((backup / "runtime.json").exists())
        self.assertEqual(self.config.stat().st_mode & 0o777, 0o600)

    def test_online_backup_includes_committed_wal(self):
        with closing(sqlite3.connect(self.db)) as db:
            db.execute("PRAGMA journal_mode=WAL")
            db.execute("INSERT INTO outgoing_messages VALUES ('accepted')")
            db.commit()
            dest = self.root / "backups/copy.db"
            deploy.snapshot(self.db, dest)
            with closing(sqlite3.connect(dest)) as copy:
                self.assertEqual(
                    copy.execute("SELECT * FROM outgoing_messages").fetchall(), [("accepted",)]
                )

    def test_in_flight_work_blocks_shutdown(self):
        self.host.write("INSERT INTO outgoing_messages VALUES ('delivering')")
        with self.assertRaisesRegex(deploy.ReleaseError, "work in progress"):
            self.activate()
        self.assertEqual(self.host.events, ["preflight"])
        self.assertFalse(list((self.root / "backups").iterdir()))
        self.assert_old()

    def test_wal_after_shutdown_blocks_switch(self):
        self.host.fault = "wal"
        with self.assertRaisesRegex(deploy.ReleaseError, "outstanding transactions"):
            self.activate()
        self.assert_old()
        self.assertNotIn("stop renderd", self.host.events)

    def test_arrival_during_shutdown_resumes_old_version(self):
        self.host.fault = "late"
        with self.assertRaisesRegex(deploy.ReleaseError, "work in progress"):
            self.activate()
        self.assert_old()

    def test_stop_failure(self):
        self.host.fault = "stop"
        with self.assertRaisesRegex(deploy.ReleaseError, "stop failed"):
            self.activate()
        self.assert_old()

    def test_renderer_failure_restores_both_programs(self):
        self.host.fault = "renderer"
        with self.assertRaisesRegex(deploy.ReleaseError, "renderer unavailable"):
            self.activate()
        self.assert_old()
        self.assertEqual((self.root / "bin/renderd").read_text(), OLD)

    def test_channel_rollback_does_not_replay_delivery(self):
        self.host.fault = "channel"
        with self.assertRaisesRegex(deploy.ReleaseError, "channel unavailable"):
            self.activate()
        self.assert_old()
        with closing(sqlite3.connect(self.db)) as db:
            self.assertEqual(
                db.execute("SELECT * FROM outgoing_messages").fetchall(), [("accepted",)]
            )

    def test_interrupted_binary_copy(self):
        original = deploy.atomic

        def interrupted(path, data, mode):
            if path == self.root / "bin/renderd" and data == NEW.encode():
                raise KeyboardInterrupt
            original(path, data, mode)

        with patch.object(deploy, "atomic", interrupted), self.assertRaises(KeyboardInterrupt):
            self.activate()
        self.assert_old()

    def test_failed_recovery_blocks_next_release(self):
        self.host.fault = "both"
        with self.assertRaisesRegex(deploy.ReleaseError, "recovery requires"):
            self.activate()
        with self.assertRaisesRegex(deploy.ReleaseError, "unfinished release"):
            self.activate()

    def test_duplicate_service(self):
        self.host.fault = "duplicate"
        with self.assertRaisesRegex(deploy.ReleaseError, "duplicate writer"):
            self.activate()
        self.assert_old()

    def test_bad_checksums_and_revision(self):
        with self.assertRaisesRegex(deploy.ReleaseError, "revision mismatch"):
            deploy.activate(self.root, self.candidate, OLD, self.host)
        (self.candidate / "renderd").write_bytes(b"incomplete")
        with self.assertRaisesRegex(deploy.ReleaseError, "checksums"):
            self.activate()
        self.assert_old()

    def test_private_config_and_active_marker(self):
        self.config.chmod(0o644)
        with self.assertRaises(deploy.ReleaseError):
            self.activate()
        self.config.chmod(0o600)
        for data in (
            b'{"X":"one","X":"two"}',
            json.dumps(dict(self.settings, BOT_DB_PATH="/old")).encode(),
        ):
            self.config.write_bytes(data)
            with self.assertRaises(deploy.ReleaseError):
                self.activate()
        self.config.write_bytes(self.original)
        self.marker.unlink()
        self.marker.symlink_to(self.config)
        with self.assertRaises(deploy.ReleaseError):
            self.activate()
        self.assert_old()

    def test_schema_change_is_separate(self):
        self.host.write("PRAGMA user_version=14")
        with self.assertRaisesRegex(deploy.ReleaseError, "schema"):
            self.activate()
        self.assert_old()

    def test_exclusive_lock(self):
        lock = self.root / "tmp/deploy.lock"
        with deploy.lock(lock), self.assertRaises(deploy.ReleaseError), deploy.lock(lock):
            self.fail("duplicate deploy")


if __name__ == "__main__":
    unittest.main()
