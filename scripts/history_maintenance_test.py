"""Test the operator CLI on the schema produced by the Bot's migrate command."""

import gzip
import json
import os
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from contextlib import closing
from pathlib import Path
from unittest.mock import patch

if sys.flags.isolated:
    sys.path.insert(0, str(Path(__file__).resolve().parent))

import history_maintenance as history

PAYLOAD = "synthetic private result \n🌱" * 300
OLD = "2020-02-12 08:00:00+00:00"


class HistoryTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        directory = tempfile.TemporaryDirectory()
        cls.addClassCleanup(directory.cleanup)
        cls.schema = Path(directory.name) / "schema.db"
        binary = os.environ.get("HISTORY_TEST_BOT")
        bot = [binary] if binary else ["go", "run", "./cmd/life-ustc-bot"]
        subprocess.run(
            bot + ["migrate"], check=True, cwd=Path(__file__).resolve().parents[1],
            env=dict(os.environ, BOT_DB_PATH=str(cls.schema)),
        )

    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.folder = self.root / "history"
        self.path = self.root / "data/life-ustc-bot.db"
        self.path.parent.mkdir(mode=0o700)
        (self.root / "tmp").mkdir(mode=0o700)
        shutil.copyfile(self.schema, self.path)
        self.path.chmod(0o600)
        with closing(sqlite3.connect(self.path)) as db:
            db.execute("""INSERT INTO conversation_jobs
                (id,user_id,platform,external_user_id,conversation_type,conversation_id,
                 sequence,source_event_id,state,input_json,invocation_json,created_at,updated_at)
                VALUES (5,6,'sample','user','private','chat',1,'source','completed','{}','{}',?,?)""", (OLD, OLD))
            db.execute("""INSERT INTO capability_executions
                (id,user_id,platform,external_user_id,conversation_type,conversation_id,
                 job_id,sequence,dedupe_key,capability,arguments_json,effect,state,result,updated_at)
                VALUES ('operation',6,'sample','user','private','chat',5,1,'key','todo','[]','read',
                        'succeeded','private receipt',?)""", (OLD,))
            db.execute("""INSERT INTO conversation_compactions
                (platform,conversation_type,conversation_id,covered_event_id,summary)
                VALUES ('sample','private','chat',5,'summary')""")
            # Include raw user input, two results, a recent suffix and the
            # coverage anchor. Only the two results should ever move.
            for number in range(1, 87):
                kind, source = ("tool_result", "agent") if number == 3 else ("assistant", "command")
                if number == 1:
                    kind = "user"
                body = PAYLOAD + str(number) if number in (1, 2, 3, 5, 6) else "unchanged"
                db.execute("""INSERT INTO conversation_events
                    (id,platform,conversation_type,conversation_id,external_user_id,dedupe_key,
                     type,source,job_id,content,created_at)
                    VALUES (?,'sample','private','chat','user',?,?,?,?,?,?)""",
                           (number, "key-" + str(number), kind, source, 5 if number < 5 else 0, body, OLD))
            db.commit()

    def query(self, sql, args=()):
        with closing(sqlite3.connect(self.path)) as db:
            result = db.execute(sql, args).fetchall()
            db.commit()
            return result

    def events(self):
        return self.query("SELECT * FROM conversation_events ORDER BY id")

    def run_cli(self, *args):
        return subprocess.run(
            [sys.executable, "-I", "-B", history.__file__, str(self.root), *args],
            capture_output=True, text=True, check=False,
        )

    def apply(self, **kwargs):
        return history.maintain(self.root, apply=True, **kwargs)

    def test_preview_is_default_and_preserves_content_and_permissions(self):
        before = self.events()
        preview = self.run_cli()
        self.assertEqual(preview.returncode, 0, preview.stderr)
        self.assertEqual(json.loads(preview.stdout), {
            "events": 2, "bytes": 2 * (len(PAYLOAD.encode()) + 1), "preview": True, "action": "archive",
        })
        self.assertFalse(self.folder.exists())
        self.assertEqual(list((self.root / "tmp").iterdir()), [])
        self.assertEqual(before, self.events())
        self.assertNotIn("private", preview.stdout + preview.stderr)

    def test_round_trip_and_repeat_preserve_context_receipts_and_newer_work(self):
        before = self.events()
        receipts = self.query("SELECT * FROM capability_executions")
        jobs = self.query("SELECT * FROM conversation_jobs")
        summaries = self.query("SELECT * FROM conversation_compactions")
        first = self.apply()
        name = first["archive"]
        self.assertEqual(first["events"], 2)
        self.assertEqual(self.folder.stat().st_mode & 0o777, 0o700)
        self.assertEqual((self.folder / name).stat().st_mode & 0o777, 0o600)
        with gzip.open(self.folder / name, "rt") as file:
            self.assertEqual([x[0] for x in json.load(file)["events"]], [2, 3])
        self.assertEqual([i for i, (a, b) in enumerate(zip(before, self.events()), 1) if a != b], [2, 3])
        self.assertEqual(self.apply()["events"], 0)
        self.assertEqual(history.maintain(self.root, restore=name)["events"], 2)
        self.query("UPDATE conversation_events SET content='newer' WHERE id=86")
        self.assertEqual(self.apply(restore=name)["events"], 2)
        self.assertEqual(self.apply(restore=name)["events"], 0)
        self.assertEqual(before[:-1], self.events()[:-1])
        self.assertEqual(self.query("SELECT content FROM conversation_events WHERE id=86"), [("newer",)])
        self.assertEqual(receipts, self.query("SELECT * FROM capability_executions"))
        self.assertEqual(jobs, self.query("SELECT * FROM conversation_jobs"))
        self.assertEqual(summaries, self.query("SELECT * FROM conversation_compactions"))
        self.assertEqual(self.apply()["archive"], name)

    def test_protected_or_uncertain_work_is_never_selected(self):
        statements = [
            "UPDATE conversation_compactions SET summary='  '",
            "UPDATE conversation_compactions SET summary=char(9,10,13)",
            "UPDATE conversation_compactions SET claim_token='in flight'",
            "UPDATE conversation_compactions SET claim_expires_at=CURRENT_TIMESTAMP",
            "UPDATE conversation_compactions SET covered_event_id=2",
            "UPDATE conversation_compactions SET covered_event_id=99",
            "UPDATE conversation_compactions SET conversation_id='elsewhere'",
            "UPDATE conversation_events SET job_id=5 WHERE id=6",
            "UPDATE conversation_events SET created_at=CURRENT_TIMESTAMP WHERE id=1",
            "UPDATE conversation_events SET occurred_at=CURRENT_TIMESTAMP WHERE id=1",
            "UPDATE conversation_events SET created_at='invalid' WHERE id=1",
            "UPDATE conversation_events SET external_user_id='other' WHERE id=1",
            "UPDATE conversation_events SET parts_json='[{}]' WHERE id IN (2,3)",
            "UPDATE conversation_events SET tool_calls_json='[{}]' WHERE id IN (2,3)",
            "UPDATE conversation_events SET source='unknown' WHERE id IN (2,3)",
            "UPDATE conversation_events SET content='small' WHERE id IN (2,3)",
            "UPDATE conversation_jobs SET updated_at=CURRENT_TIMESTAMP",
            "UPDATE conversation_jobs SET state='waiting_auth'",
            "UPDATE conversation_jobs SET state='waiting_confirmation'",
            "UPDATE conversation_jobs SET lease_token='claimed'",
            "UPDATE capability_executions SET effect='write'",
            "UPDATE capability_executions SET state='unknown'",
            "UPDATE capability_executions SET confirmation_outbox_id=123",
            "UPDATE capability_executions SET confirmation_event_id='confirmation'",
            "UPDATE capability_executions SET updated_at=CURRENT_TIMESTAMP",
            "DELETE FROM capability_executions",
            "INSERT INTO agent_checkpoints(id,job_id,payload) VALUES ('saved',5,'private')",
            """INSERT INTO outgoing_messages(dedupe_key,kind,platform,conversation_type,
                conversation_id,payload_json,status) VALUES
                ('conversation-job:5:revision:1:part:1','card','sample','private','chat','{}','accepted')""",
        ]
        with closing(sqlite3.connect(self.path)) as db:
            for statement in statements:
                with self.subTest(statement):
                    db.execute("BEGIN")
                    db.execute(statement)
                    self.assertEqual(len(history.select_batch(db, 90, 100)), 0)
                    db.rollback()

    def test_recent_window_and_batch_bounds(self):
        for args in ({"limit": 0}, {"limit": 501}, {"days": 89}, {"days": 36501}):
            with self.assertRaises(history.ReleaseError):
                self.apply(**args)
        with patch.object(history, "MAX_BYTES", len(PAYLOAD.encode()) + 1):
            self.assertEqual(history.maintain(self.root)["events"], 1)
        self.assertEqual(self.apply(limit=1)["events"], 1)
        self.assertEqual(self.apply(limit=1)["events"], 1)
        self.assertEqual(self.apply(limit=1)["events"], 0)
        for path in self.folder.iterdir():
            self.apply(restore=path.name)
        self.query("DELETE FROM conversation_events WHERE id > 81")
        self.assertEqual(self.apply()["events"], 0)

    def test_restore_refuses_conflicts_and_other_owners_atomically(self):
        name = self.apply()["archive"]
        self.query("UPDATE conversation_events SET conversation_id='another' WHERE id=3")
        before = self.events()
        with self.assertRaises(history.ReleaseError):
            self.apply(restore=name)
        self.assertEqual(before, self.events())
        self.query("UPDATE conversation_events SET conversation_id='chat',content='later edit' WHERE id=3")
        before = self.events()
        with self.assertRaises(history.ReleaseError):
            self.apply(restore=name)
        self.assertEqual(before, self.events())

    def test_private_archive_only_and_corruption_safe(self):
        name = self.apply()["archive"]
        path = self.folder / name
        before = self.events()
        for invalid in ("../" + name, str(path), "missing.json.gz"):
            with self.assertRaises(history.ReleaseError):
                self.apply(restore=invalid)
        path.chmod(0o644)
        with self.assertRaises(history.ReleaseError):
            self.apply(restore=name)
        path.chmod(0o600)
        path.write_bytes(gzip.compress(b"private value"))
        failure = self.run_cli("--apply", "--restore", name)
        self.assertNotEqual(failure.returncode, 0)
        self.assertNotIn("private value", failure.stdout + failure.stderr)
        self.assertEqual(before, self.events())
        path.unlink()
        path.symlink_to(self.path)
        with self.assertRaises(history.ReleaseError):
            self.apply(restore=name)

    def test_interrupted_sql_rolls_back_and_reuses_verified_archive(self):
        before = self.events()
        real_update = history.update

        def interrupt(db, rows, restore):
            real_update(db, rows[:1], restore)
            raise KeyboardInterrupt

        with patch.object(history, "update", interrupt), self.assertRaises(KeyboardInterrupt):
            self.apply()
        self.assertEqual(before, self.events())
        name, = [p.name for p in self.folder.iterdir()]
        self.assertEqual(self.apply()["archive"], name)
        archived = self.events()
        with patch.object(history, "update", interrupt), self.assertRaises(KeyboardInterrupt):
            self.apply(restore=name)
        self.assertEqual(archived, self.events())
        self.apply(restore=name)
        self.assertEqual(before, self.events())

    def test_concurrent_commit_during_publication_aborts(self):
        before = self.events()
        real_publish = history.publish

        def publish(folder, rows):
            name = real_publish(folder, rows)
            self.query("UPDATE conversation_jobs SET state='queued'")
            return name

        with patch.object(history, "publish", publish), self.assertRaises(history.ReleaseError):
            self.apply()
        self.assertEqual(self.events(), before)
        with self.assertRaises(history.ReleaseError):
            self.apply()

    def test_wal_reader_and_reply_context_are_unchanged(self):
        self.query("""INSERT INTO outgoing_messages(dedupe_key,kind,platform,conversation_type,
                   conversation_id,payload_json,status) VALUES
                   ('other-job','card','sample','private','chat','{"reply":"retained"}','accepted')""")
        replies = self.query("SELECT * FROM outgoing_messages")
        with closing(sqlite3.connect(self.path)) as reader:
            self.assertEqual(reader.execute("PRAGMA journal_mode=WAL").fetchone(), ("wal",))
            reader.execute("BEGIN")
            original = reader.execute("SELECT content FROM conversation_events WHERE id=2").fetchone()
            name = self.apply()["archive"]
            self.assertEqual(reader.execute("SELECT content FROM conversation_events WHERE id=2").fetchone(), original)
            reader.rollback()
            self.assertNotEqual(reader.execute("SELECT content FROM conversation_events WHERE id=2").fetchone(), original)
            self.apply(restore=name)
            self.assertEqual(reader.execute("SELECT content FROM conversation_events WHERE id=2").fetchone(), original)
        self.assertEqual(self.query("SELECT * FROM outgoing_messages"), replies)

    def test_pending_deployment_and_unsafe_archive_directory_block_changes(self):
        before = self.events()
        pending = self.root / "tmp/deploy.pending"
        pending.touch()
        with self.assertRaises(history.ReleaseError):
            self.apply()
        pending.unlink()
        self.folder.symlink_to(self.root / "tmp")
        with self.assertRaises(history.ReleaseError):
            self.apply()
        self.assertEqual(before, self.events())

    def test_unsafe_resources_or_failed_backup_block_changes(self):
        before = self.events()
        for name in ("backup.lock", "deploy.lock"):
            with history.lock(self.root / "tmp" / name), self.assertRaises(history.ReleaseError):
                self.apply()
        with patch.object(history, "read_archive", side_effect=OSError), self.assertRaises(OSError):
            self.apply()
        self.path.chmod(0o644)
        with self.assertRaises(history.ReleaseError):
            self.apply()
        self.path.chmod(0o600)
        self.query("PRAGMA user_version=14")
        with self.assertRaises(history.ReleaseError):
            self.apply()
        self.assertEqual(before, self.events())


if __name__ == "__main__":
    unittest.main()
