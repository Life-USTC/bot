"""Update an existing macOS user service. Run from a committed, private stage."""

import fcntl
import hashlib
import json
import os
import plistlib
import re
import shutil
import signal
import sqlite3
import stat
import subprocess
import sys
import tempfile
import time
from contextlib import closing, contextmanager
from datetime import datetime, timezone
from pathlib import Path
from urllib.parse import urlsplit
from urllib.request import ProxyHandler, build_opener

BOT = "life-ustc-bot"
RENDERER = "renderd"
ARTIFACTS = (BOT, RENDERER, "SHA256SUMS")
SCHEMA = 14


class ReleaseError(Exception):
    """Only use non-sensitive, operator-facing messages."""


def require(condition, message):
    if not condition:
        raise ReleaseError(message)


def owned(path, directory=False):
    mode = path.lstat()
    kind = stat.S_ISDIR if directory else stat.S_ISREG
    require(
        kind(mode.st_mode) and mode.st_uid == os.getuid() and not mode.st_mode & 0o077,
        "unsafe private path: " + path.name,
    )


@contextmanager
def lock(path):
    with open(os.open(path, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600), "r+") as handle:
        owned(path)
        try:
            fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise ReleaseError("maintenance is already running") from None
        yield


def atomic(path, data, mode):
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as file:
        temp = Path(file.name)
        try:
            file.write(data)
            file.flush()
            os.fchmod(file.fileno(), mode)
            os.fsync(file.fileno())
            os.replace(temp, path)
        finally:
            temp.unlink(missing_ok=True)


def manifest(directory):
    return "".join(
        hashlib.sha256((directory / name).read_bytes()).hexdigest() + "  " + name + "\n"
        for name in (BOT, RENDERER)
    ).encode()


def verify(directory):
    for name in ARTIFACTS:
        owned(directory / name)
    require(
        manifest(directory) == (directory / "SHA256SUMS").read_bytes(),
        "binary checksums do not match",
    )


def replace_binaries(source, target):
    verify(source)
    for name in ARTIFACTS:
        atomic(
            target / name, (source / name).read_bytes(), 0o600 if name == "SHA256SUMS" else 0o700
        )
    verify(target)


def unique_settings(pairs):
    settings = dict(pairs)
    require(len(settings) == len(pairs), "duplicate runtime setting")
    return settings


def version(directory):
    output = subprocess.check_output(
        [directory / BOT, "version"], timeout=10, env={"PATH": "/usr/bin:/bin"}
    )
    result = json.loads(output)
    require(
        result["modified"] is False
        and result["sqlite_schema"] == SCHEMA
        and re.fullmatch("[0-9a-f]{40}", result["revision"]),
        "unsupported binary",
    )
    return result["revision"]


def check_db(db, idle=False):
    require(
        db.execute("PRAGMA user_version").fetchone() == (SCHEMA,),
        "schema change requires separate maintenance",
    )
    require(
        db.execute("PRAGMA integrity_check").fetchall() == [("ok",)]
        and db.execute("PRAGMA foreign_key_check").fetchone() is None,
        "invalid SQLite database",
    )
    if idle:
        for query in (
            "SELECT 1 FROM outgoing_messages WHERE status IN ('pending','delivering','retry_wait')",
            "SELECT 1 FROM agent_runs WHERE status='started'",
            "SELECT 1 FROM conversation_jobs WHERE state NOT IN ('completed','expired','failed','cancelled')",
            "SELECT 1 FROM capability_executions WHERE state='running'",
        ):
            require(db.execute(query).fetchone() is None, "work in progress, retry later")


def sealed(path):
    for suffix in ("-wal", "-journal"):
        sidecar = Path(str(path) + suffix)
        require(
            not sidecar.is_symlink() and (not sidecar.exists() or sidecar.stat().st_size == 0),
            "database has outstanding transactions",
        )


def snapshot(path, dest):
    # An online SQLite backup includes committed WAL pages. Never copy the
    # files of a live database directly or replay a backup over newer receipts.
    require(not dest.exists() and not dest.is_symlink(), "backup already exists")
    with closing(sqlite3.connect(path.as_uri() + "?mode=ro", uri=True)) as src:
        check_db(src, idle=True)
        with closing(sqlite3.connect(dest)) as copy:
            src.backup(copy, pages=512, sleep=0.1)
            check_db(copy, idle=True)
            require(
                copy.execute("PRAGMA journal_mode=DELETE").fetchone() == ("delete",),
                "could not seal backup",
            )
    sealed(dest)
    owned(dest)


def check_stopped(path):
    sealed(path)
    with closing(sqlite3.connect(path.as_uri() + "?mode=ro&immutable=1", uri=True)) as db:
        check_db(db, idle=True)


def wait_for(check, timeout, message):
    end = time.monotonic() + timeout
    while not check():
        require(time.monotonic() < end, message)
        time.sleep(1)


class Mac:
    def __init__(self, root, timeout):
        self.root = root
        self.domain = "gui/" + str(os.getuid())
        self.timeout = timeout
        self.plists = Path.home() / "Library/LaunchAgents"
        self.labels = {BOT: "dev.life-ustc.bot", RENDERER: "dev.life-ustc.renderd"}

    def preflight(self):
        require(sys.platform == "darwin" and os.getuid() != 0, "run as the logged-in Mac user")
        for name, label in self.labels.items():
            plist = self.plists / (label + ".plist")
            owned(plist)
            deployed = self.root / "agents" / plist.name
            owned(deployed)
            require(plist.read_bytes() == deployed.read_bytes(), "launch agent drift")
            agent = plistlib.loads(plist.read_bytes())
            require(
                agent["Label"] == label
                and agent["ProgramArguments"]
                == [
                    "/usr/bin/python3",
                    "-I",
                    str(self.root / "ops/run.py"),
                    "bot" if name == BOT else RENDERER,
                ],
                "unexpected service launcher",
            )
            require(not self.loaded(name, "system"), "legacy system service is loaded")
            require(
                self.loaded(name) and self.processes(name) == [str(self.root / "bin" / name)],
                "expected exactly one running service",
            )
        for helper in ("qq-status", "run.py"):
            owned(self.root / "ops" / helper)
        require(self.ready(), "current QQ or renderer health check failed")

    def processes(self, name):
        lines = subprocess.check_output(["/bin/ps", "-axo", "comm="], text=True)
        return [line.strip() for line in lines.splitlines() if Path(line.strip()).name == name]

    def loaded(self, name, domain=None):
        result = subprocess.run(
            ["/bin/launchctl", "print", (domain or self.domain) + "/" + self.labels[name]],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            timeout=10,
            check=False,
        )
        return result.returncode == 0

    def stop(self, name):
        if self.loaded(name):
            subprocess.run(
                ["/bin/launchctl", "bootout", self.domain + "/" + self.labels[name]],
                check=True,
                timeout=45,
            )
        wait_for(
            lambda: not self.loaded(name) and not self.processes(name), 45, "service did not stop"
        )

    def start(self, name):
        if not self.loaded(name):
            require(not self.processes(name), "another service is still running")
            subprocess.run(
                [
                    "/bin/launchctl",
                    "bootstrap",
                    self.domain,
                    self.plists / (self.labels[name] + ".plist"),
                ],
                check=True,
                timeout=30,
            )

    def ready(self):
        try:
            result = subprocess.run(
                [self.root / "ops/qq-status", "--json"],
                capture_output=True,
                timeout=15,
                check=False,
            )
            if result.returncode != 0:
                return False
            status = json.loads(result.stdout)
            return status.get("connections") == 1 and all(
                status.get(k) is True
                for k in (
                    "online",
                    "bot",
                    "renderer",
                    "webhook",
                    "official",
                    "connected",
                    "reverse",
                )
            )
        except (subprocess.TimeoutExpired, ValueError):
            return False

    def start_and_check(self, endpoint):
        self.start(RENDERER)
        opener = build_opener(ProxyHandler({}))

        def render_ready():
            try:
                with opener.open(endpoint, timeout=2) as response:
                    return response.status == 200
            except OSError:
                return False

        wait_for(render_ready, self.timeout, "renderer did not start")
        self.start(BOT)
        wait_for(self.ready, self.timeout, "QQ channels did not recover")
        self.preflight()


def validate(root):
    require(root.is_absolute() and root.resolve() == root, "invalid service root")
    owned(root, True)
    for name in ("bin", "tmp", "agents", "data", "ops", "backups"):
        owned(root / name, True)
    for name in ("runtime.json", "data/active", "data/life-ustc-bot.db"):
        owned(root / name)
    marker = root / "tmp/deploy.pending"
    require(
        not marker.exists() and not marker.is_symlink(),
        "unfinished release, inspect recovery point",
    )
    verify(root / "bin")
    raw = (root / "runtime.json").read_bytes()
    cfg = json.loads(raw, object_pairs_hook=unique_settings)
    require(
        isinstance(cfg, dict)
        and all(
            re.fullmatch("[A-Z_][A-Z0-9_]*", key) and isinstance(value, str) and "\0" not in value
            for key, value in cfg.items()
        ),
        "invalid runtime settings",
    )
    require(cfg["BOT_DB_PATH"] == str(root / "data/life-ustc-bot.db"), "wrong active database")
    require(cfg["BOT_BUILD_VERSION"] == version(root / "bin"), "runtime version mismatch")
    url = urlsplit(cfg["BOT_RENDER_ENDPOINT"])
    require(
        url.scheme == "http"
        and url.hostname == "127.0.0.1"
        and url.port
        and url.netloc == "127.0.0.1:" + str(url.port)
        and url.path == "/render",
        "expected local renderer",
    )
    return raw, cfg, "http://" + url.netloc + "/healthz"


def build_environment(stage, root):
    # Go ignores go.mod at the OS temporary root. Keep scratch inside
    # the disposable stage but distinct from the source directory.
    scratch = stage / "compiler-tmp"
    scratch.mkdir(mode=0o700)
    return dict(
        os.environ,
        GOWORK="off",
        GOTOOLCHAIN="local",
        CGO_ENABLED="1",
        GOCACHE=str(stage / "go-build"),
        GOPROXY="off",
        TMPDIR=str(scratch),
        CARGO_TARGET_DIR=str(stage / "rust-target"),
        PATH="/opt/homebrew/bin:/usr/local/bin:"
        + str(root.parent / "toolchain/bin")
        + ":/usr/bin:/bin:/usr/sbin:/sbin",
    )


def build(stage, root, revision):
    require(stage.parent == root / "tmp" and stage.resolve() == stage, "unexpected stage")
    owned(stage, True)
    directory = stage / "release"
    directory.mkdir(mode=0o700)
    env = build_environment(stage, root)
    subprocess.run(
        [
            "go",
            "build",
            "-mod=vendor",
            "-trimpath",
            "-buildvcs=false",
            "-ldflags=-s -w -X main.builtRevision=" + revision + " -X main.builtModified=false",
            "-o",
            directory / BOT,
            "./cmd/life-ustc-bot",
        ],
        cwd=stage,
        env=env,
        check=True,
    )
    subprocess.run(
        [
            "cargo",
            "build",
            "--quiet",
            "--locked",
            "--offline",
            "--release",
            "--manifest-path",
            "renderd/Cargo.toml",
        ],
        cwd=stage,
        env=env,
        check=True,
    )
    shutil.copyfile(stage / "rust-target/release/renderd", directory / RENDERER)
    for name in (BOT, RENDERER):
        (directory / name).chmod(0o700)
        require(
            b"Mach-O 64-bit executable arm64"
            in subprocess.check_output(["/usr/bin/file", "-b", directory / name]),
            "unexpected architecture",
        )
    atomic(directory / "SHA256SUMS", manifest(directory), 0o600)
    return directory


def activate(root, candidate, revision, host):
    original, cfg, endpoint = validate(root)
    host.preflight()
    verify(candidate)
    require(version(candidate) == revision, "candidate revision mismatch")
    db = Path(cfg["BOT_DB_PATH"])
    cfg["BOT_BUILD_VERSION"] = revision
    next_config = (json.dumps(cfg, ensure_ascii=False, indent=2) + "\n").encode()
    live = root / "bin"
    pending = root / "tmp/deploy.pending"
    label = datetime.now(timezone.utc).strftime("deploy-%Y%m%dT%H%M%SZ-") + revision[:12]
    backup = root / "backups" / label
    # A deferred deployment must not leave a partial backup or a second
    # copy of every binary. Publish the recovery point only once verified.
    with tempfile.TemporaryDirectory(dir=root / "backups") as work:
        prepared = Path(work) / "prepared"
        (prepared / "bin").mkdir(mode=0o700, parents=True)
        replace_binaries(live, prepared / "bin")
        snapshot(db, prepared / db.name)
        prepared.rename(backup)
    previous = backup / "bin"
    print("Verified rollback point", label, flush=True)
    atomic(pending, (label + "\n").encode(), 0o600)
    replacing = False
    try:
        host.stop(BOT)
        check_stopped(db)
        owned(root / "data/active")
        require((root / "runtime.json").read_bytes() == original, "configuration changed")
        host.stop(RENDERER)
        replacing = True
        replace_binaries(candidate, live)
        atomic(root / "runtime.json", next_config, 0o600)
        require(version(live) == revision, "installed revision mismatch")
        host.start_and_check(endpoint)
    except BaseException:
        # Never overwrite a live database. The new process may already have
        # committed delivery receipts, even if its health check failed.
        if replacing:
            host.stop(BOT)
            host.stop(RENDERER)
            replace_binaries(previous, live)
            atomic(root / "runtime.json", original, 0o600)
        owned(root / "data/active")
        host.start_and_check(endpoint)
        pending.unlink()
        print("Previous release is healthy", file=sys.stderr)
        raise
    pending.unlink()
    print("Verified running revision", revision)


def interrupted(_signal, _frame):
    raise ReleaseError("release interrupted")


def main():
    os.umask(0o077)
    root, revision, timeout = Path(sys.argv[1]), sys.argv[2], int(sys.argv[3])
    require(re.fullmatch("[0-9a-f]{40}", revision) and 1 <= timeout <= 3600, "invalid arguments")
    host = Mac(root, timeout)
    stage = Path(__file__).resolve().parents[1]
    validate(root)
    with lock(root / "tmp/deploy.lock"):
        host.preflight()
        candidate = build(stage, root, revision)
        for sig in (signal.SIGHUP, signal.SIGTERM):
            signal.signal(sig, interrupted)
        with lock(root / "tmp/backup.lock"):
            activate(root, candidate, revision, host)


if __name__ == "__main__":
    try:
        main()
    except Exception as error:  # noqa: BLE001 - report no private configuration values
        # Keep environment values, runtime.json and service output off CI logs.
        message = str(error) if isinstance(error, ReleaseError) else type(error).__name__
        sys.exit("deploy-mac: " + message)
