"""Archive large, summarized read results. Without --apply, always read-only."""

import argparse
import gzip
import hashlib
import json
import os
import re
import sqlite3
import stat
import sys
import tempfile
from contextlib import ExitStack, closing
from pathlib import Path

if sys.flags.isolated:
    # Import the sibling operator library when run with python3 -I.
    sys.path.insert(0, str(Path(__file__).resolve().parent))

from deploy_native import SCHEMA, ReleaseError, check_db, lock, owned, require

MAX_ROWS = 500
MAX_BYTES = 16 << 20
MAX_JSON = 2 * MAX_BYTES + (1 << 20)
MIN_BYTES = 4096
VERSION = 1
HISTORY_SCHEMA = 14  # Revalidate selectors and restore bindings before upgrading.

# Keep the boundary event, the latest 80 events, and every event of any
# partially summarized job. Never move user input, tool arguments, images,
# execution receipts, reply contexts, outbox records or deduplication keys.
ELIGIBLE = """
SELECT e.id, length(CAST(e.content AS BLOB))
FROM conversation_events e
JOIN conversation_compactions c USING (platform, conversation_type, conversation_id)
JOIN conversation_jobs j ON j.id = e.job_id AND j.platform = e.platform
    AND j.conversation_type = e.conversation_type AND j.conversation_id = e.conversation_id
    AND j.external_user_id = e.external_user_id
WHERE ((e.type='assistant' AND e.source='command') OR (e.type='tool_result' AND e.source='agent'))
    AND typeof(e.content) = 'text' AND length(CAST(e.content AS BLOB)) BETWEEN :minimum AND :maximum
    AND e.parts_json IN ('[]','null') AND e.tool_calls_json IN ('[]','null')
    AND length(trim(e.dedupe_key)) > 0
    AND length(trim(c.summary, char(9,10,13,32))) > 0 AND coalesce(c.claim_token,'') = ''
    AND c.claim_expires_at IS NULL AND e.id < c.covered_event_id
    AND EXISTS (
        SELECT 1 FROM conversation_events anchor WHERE anchor.id = c.covered_event_id
        AND anchor.platform = c.platform AND anchor.conversation_type = c.conversation_type
        AND anchor.conversation_id = c.conversation_id
    )
    AND e.id < (
        SELECT recent.id FROM conversation_events recent WHERE recent.platform = e.platform
        AND recent.conversation_type = e.conversation_type AND recent.conversation_id = e.conversation_id
        ORDER BY recent.id DESC LIMIT 1 OFFSET 79
    )
    AND j.state = 'completed' AND coalesce(j.lease_token,'') = ''
    AND max(julianday(j.created_at),julianday(j.updated_at)) < :cutoff
    AND NOT EXISTS (
        SELECT 1 FROM conversation_events other WHERE other.job_id = j.id AND (
            other.id >= c.covered_event_id OR other.platform IS NOT j.platform
            OR other.conversation_type IS NOT j.conversation_type
            OR other.conversation_id IS NOT j.conversation_id
            OR other.external_user_id IS NOT j.external_user_id
            OR coalesce(julianday(other.created_at),:cutoff) >= :cutoff
            OR (other.occurred_at IS NOT NULL AND coalesce(julianday(other.occurred_at),:cutoff) >= :cutoff)
        )
    )
    AND EXISTS (SELECT 1 FROM capability_executions a WHERE a.job_id = j.id)
    AND NOT EXISTS (
        SELECT 1 FROM capability_executions a WHERE a.job_id = j.id AND (
            a.effect IS NOT 'read' OR a.state IS NOT 'succeeded'
            OR coalesce(julianday(a.updated_at),:cutoff) >= :cutoff
            OR coalesce(a.confirmation_outbox_id,0) != 0 OR coalesce(a.confirmation_event_id,0) != 0
        )
    )
    AND NOT EXISTS (SELECT 1 FROM agent_checkpoints p WHERE p.job_id = j.id)
    AND NOT EXISTS (SELECT 1 FROM agent_runs r WHERE r.job_id = j.id AND r.status = 'started')
    AND NOT EXISTS (
        SELECT 1 FROM outgoing_messages o WHERE o.dedupe_key GLOB 'conversation-job:' || j.id || ':*'
    )
ORDER BY e.id LIMIT :limit
"""


def encode(value):
    return json.dumps(value, ensure_ascii=False, sort_keys=True, separators=(",", ":")).encode()


def digest(data):
    return hashlib.sha256(data).hexdigest()


def event(db, event_id):
    # Bind the archive to every other column, including ownership, job,
    # original time, actor and idempotency key. Never print any row values.
    cursor = db.execute("SELECT * FROM conversation_events WHERE id=?", (event_id,))
    row = cursor.fetchone()
    require(row is not None, "archive event is missing")
    metadata = dict(zip((column[0] for column in cursor.description), row))
    content = metadata.pop("content")
    return [event_id, digest(encode(metadata)), content]


def select_batch(db, days, limit):
    require(90 <= days <= 36500 and 1 <= limit <= MAX_ROWS, "invalid age or batch limit")
    cutoff = db.execute("SELECT julianday('now') - ?", (days,)).fetchone()[0]
    args = dict(cutoff=cutoff, limit=limit, minimum=MIN_BYTES, maximum=MAX_BYTES)
    entries, total = [], 0
    for event_id, size in db.execute(ELIGIBLE, args):
        if total + size > MAX_BYTES:
            break
        entries.append(event(db, event_id))
        total += size
    return entries


def marker(entry):
    return "[archived history v1 " + digest(encode(entry)) + "]"


def read_archive(folder, name):
    require(re.fullmatch(r"[0-9a-f]{64}\.json\.gz", name), "invalid archive name")
    path = folder / name
    owned(folder, directory=True)
    owned(path)
    with open(os.open(path, os.O_RDONLY | os.O_NOFOLLOW), "rb") as file:
        info = os.fstat(file.fileno())
        require(stat.S_ISREG(info.st_mode) and info.st_nlink == 1 and info.st_size <= MAX_JSON,
                "invalid archive file")
        with gzip.GzipFile(fileobj=file) as stream:
            data = stream.read(MAX_JSON + 1)
    require(len(data) <= MAX_JSON and name == digest(data) + ".json.gz", "archive integrity failure")
    doc = json.loads(data)
    require(doc["schema"] == SCHEMA and doc["version"] == VERSION, "unsupported archive format")
    entries = doc["events"]
    require(isinstance(entries, list) and 0 < len(entries) <= MAX_ROWS, "invalid archive count")
    previous, total = 0, 0
    for event_id, binding, content in entries:
        require(type(event_id) is int and event_id > previous and re.fullmatch(r"[0-9a-f]{64}", binding),
                "invalid archive entry")
        size = len(content.encode())
        total += size
        require(size >= MIN_BYTES and total <= MAX_BYTES, "invalid payload size")
        previous = event_id
    return entries


def sync_directory(folder):
    fd = os.open(folder, os.O_RDONLY | os.O_DIRECTORY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def publish(folder, entries):
    data = encode({"schema": SCHEMA, "version": VERSION, "events": entries})
    require(len(data) <= MAX_JSON, "batch too large, reduce --limit")
    name = digest(data) + ".json.gz"
    folder.mkdir(mode=0o700, exist_ok=True)
    owned(folder, directory=True)
    sync_directory(folder.parent)
    path = folder / name
    if not os.path.lexists(path):
        # The maintenance locks serialize publication. A crash can leave an
        # unpublished temporary file, never a partially written final name.
        with tempfile.NamedTemporaryFile(dir=folder, delete=False) as file:
            temp = Path(file.name)
            try:
                file.write(gzip.compress(data, compresslevel=6, mtime=0))
                file.flush()
                os.fsync(file.fileno())
                require(not os.path.lexists(path), "archive already exists")
                os.rename(temp, path)
            finally:
                temp.unlink(missing_ok=True)
    sync_directory(folder)
    require(read_archive(folder, name) == entries, "archive verification failed")
    return name


def restore_batch(db, entries):
    changes = []
    for entry in entries:
        event_id, binding, original = entry
        _, actual, current = event(db, event_id)
        require(actual == binding, "archive event identity changed")
        if current == original:
            continue
        require(current == marker(entry), "archive content conflict")
        changes.append(entry)
    return changes


def update(db, entries, restore):
    for entry in entries:
        event_id, _, content = entry
        old, new = content, marker(entry)
        if restore:
            old, new = new, old
        result = db.execute(
            "UPDATE conversation_events SET content=? WHERE id=? AND content=?", (new, event_id, old)
        )
        require(result.rowcount == 1, "history changed during maintenance")


def maintain(root, *, apply=False, restore=None, limit=100, days=90):
    require(SCHEMA == HISTORY_SCHEMA, "history maintenance requires schema review")
    owned(root, directory=True)
    owned(root / "data", directory=True)
    path = root / "data/life-ustc-bot.db"
    owned(path)
    require(path.stat().st_nlink == 1, "unexpected database link")
    folder = root / "history"
    mode = "rw" if apply else "ro"
    with ExitStack() as resources:
        if apply:
            owned(root / "tmp", directory=True)
            for name in ("deploy.lock", "backup.lock"):
                resources.enter_context(lock(root / "tmp" / name))
            require(not os.path.lexists(root / "tmp/deploy.pending"), "unfinished deployment")
        db = resources.enter_context(closing(sqlite3.connect(
            path.as_uri() + "?mode=" + mode, uri=True, isolation_level=None, timeout=0
        )))
        db.execute("PRAGMA trusted_schema=OFF")
        db.execute("PRAGMA temp_store=MEMORY")
        db.execute("PRAGMA foreign_keys=ON")
        if not apply:
            db.execute("PRAGMA query_only=ON")
        db.execute("BEGIN")
        version = db.execute("PRAGMA data_version").fetchone()
        check_db(db, idle=apply)
        triggers = db.execute(
            "SELECT 1 FROM sqlite_master WHERE type='trigger' AND tbl_name='conversation_events'"
        ).fetchone()
        require(not triggers, "unexpected event triggers")
        if restore is not None:
            entries = restore_batch(db, read_archive(folder, restore))
        else:
            entries = select_batch(db, days, limit)
        db.rollback()
        summary = {
            "action": "restore" if restore is not None else "archive",
            "preview": not apply,
            "events": len(entries),
            "bytes": sum(len(row[2].encode()) for row in entries),
        }
        if not apply or not entries:
            return summary
        # Compression, durable publication and verification never hold the
        # SQLite writer lock. An arrival invalidates this whole snapshot.
        if restore is None:
            summary["archive"] = publish(folder, entries)
        db.execute("BEGIN IMMEDIATE")
        require(db.execute("PRAGMA data_version").fetchone() == version, "database changed, preview again")
        update(db, entries, restore is not None)
        expected = [] if restore is not None else entries
        require(restore_batch(db, entries) == expected, "history verification failed")
        db.commit()
        return summary


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("root", type=Path, help="private native service directory")
    parser.add_argument("--apply", action="store_true", help="perform the verified transaction")
    parser.add_argument("--restore", metavar="ARCHIVE", help="filename in the service history directory")
    parser.add_argument("--days", type=int, default=90, help="minimum age in days (90 or more)")
    parser.add_argument("--limit", type=int, default=100, help="events per archive (1-500)")
    args = parser.parse_args()
    if args.restore is not None and (args.limit != 100 or args.days != 90):
        parser.error("restore always processes a complete archive")
    result = maintain(args.root.absolute(), apply=args.apply, restore=args.restore, days=args.days, limit=args.limit)
    print(json.dumps(result, sort_keys=True))


if __name__ == "__main__":
    try:
        main()
    except Exception as error:
        # SQLite errors, filenames and malformed payloads can contain user data.
        sys.exit("history: " + (str(error) if isinstance(error, ReleaseError) else type(error).__name__))
