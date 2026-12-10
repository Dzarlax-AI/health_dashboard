#!/usr/bin/env python3
"""Checks for the worker's dbt session timeouts, shutdown escalation and debounce.

Pure cases need nothing. The database cases need a disposable PostgreSQL named
by HEALTH_WORKER_TEST_DSN, whose role can create roles, and skip without it. The
dbt cases also need `dbt` on PATH. CI runs everything (see the dbt-worker job).
"""

import contextlib
import io
import json
import os
from pathlib import Path
import shutil
import signal
import stat
import subprocess
import sys
import tempfile
import threading
import time
import types
import unittest
from unittest import mock
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parent))
try:
    import psycopg2
    from psycopg2.extensions import parse_dsn
except ImportError:
    psycopg2 = None
    stub = types.ModuleType("psycopg2")
    stub.Error = Exception
    stub.extensions = types.ModuleType("psycopg2.extensions")
    stub.extensions.parse_dsn = lambda dsn: {}
    sys.modules["psycopg2"] = stub
    sys.modules["psycopg2.extensions"] = stub.extensions

import tenant_aggregate_worker as worker  # noqa: E402

DSN = os.getenv("HEALTH_WORKER_TEST_DSN")
needs_pg = unittest.skipUnless(DSN and psycopg2, "HEALTH_WORKER_TEST_DSN and psycopg2 required")
needs_dbt = unittest.skipUnless(shutil.which("dbt"), "dbt required")
PROJECT = Path(worker.PROJECT)


def admin_config():
    config = parse_dsn(DSN)
    config["port"] = int(config.get("port", "5432"))
    return config


class Tenant:
    """A disposable password-authenticated tenant login, as the worker uses."""

    def __init__(self):
        self.admin = admin_config()
        self.user = "health_t_" + uuid.uuid4().hex
        self.password = uuid.uuid4().hex
        with psycopg2.connect(**self.admin) as conn, conn.cursor() as cur:
            cur.execute(f"create role {self.user} login password %s", (self.password,))
        self.config = dict(self.admin, user=self.user, password=self.password)

    def connect(self, application):
        return psycopg2.connect(**self.config, application_name=application)

    def count(self, prefix):
        with psycopg2.connect(**self.admin) as conn, conn.cursor() as cur:
            cur.execute("select count(*) from pg_stat_activity where usename=%s and application_name like %s",
                        (self.user, prefix + "%"))
            return cur.fetchone()[0]

    def drop(self):
        with psycopg2.connect(**self.admin) as conn:
            conn.autocommit = True
            with conn.cursor() as cur:
                cur.execute("select pg_terminate_backend(pid) from pg_stat_activity where usename=%s", (self.user,))
                cur.execute(f"drop role {self.user}")


LINUX_TREE = worker.child_subreaper()
needs_subreaper = unittest.skipUnless(LINUX_TREE, "Linux child subreaper required")


def fake_dbt(directory, body):
    path = Path(directory, "dbt")
    path.write_text(f"#!{sys.executable}\n{body}")
    path.chmod(path.stat().st_mode | stat.S_IXUSR)
    return path


def receipt_snippet():
    """Python source a fake dbt runs to write a valid aggregate receipt."""
    return """
import json
a = sys.argv[1:]
target = a[a.index("--target-path") + 1]
os.makedirs(target, exist_ok=True)
names = ("hourly_metrics", "daily_metrics", "step_hour_state", "retained_metric_points")
results = [{"unique_id": "model.p." + n, "status": "success"} for n in names]
results.append({"unique_id": "test.p.check", "status": "pass"})
json.dump({"results": results}, open(target + "/run_results.json", "w"))
"""


def gone(pid):
    """True once `pid` is gone (reaping it here if it is this process's zombie)."""
    with contextlib.suppress(ChildProcessError):
        os.waitpid(pid, os.WNOHANG)
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return True
    if LINUX_TREE:
        with contextlib.suppress(OSError):
            return Path(f"/proc/{pid}/stat").read_text().rsplit(")", 1)[1].split()[0] == "Z"
    return False


def kill_leftover(pid):
    with contextlib.suppress(ProcessLookupError, PermissionError):
        os.killpg(pid, signal.SIGKILL)
    with contextlib.suppress(ProcessLookupError):
        os.kill(pid, signal.SIGKILL)
    with contextlib.suppress(ChildProcessError):
        os.waitpid(pid, 0)


class FakeTree:
    """Stands in for OwnedTree when only build()'s decisions are under test."""

    def __init__(self, returncode=1, drains=True, stop=True, finish=None):
        self.code, self.drains, self.stop_result, self.finish_error = returncode, drains, stop, finish
        self.finished = False

    def __call__(self, proc, preexisting=frozenset()):
        return self

    @staticmethod
    def children_before():
        return frozenset()

    def exited(self):
        return True

    def returncode(self):
        return self.code

    def settle(self, deadline):
        return self.drains

    def stop(self, graces, deadline):
        if isinstance(self.stop_result, BaseException):
            raise self.stop_result
        return self.stop_result

    def finish(self, keep_leader=False):
        self.finished, self.kept_leader = True, keep_leader
        if self.finish_error is not None:
            raise self.finish_error


def settle_threads(before, timeout=5):
    """Join threads main() started (its shutdown canceller), so none sets STOP later."""
    for thread in set(threading.enumerate()) - before:
        thread.join(timeout)


def wait_until(check, timeout=60):
    deadline = time.monotonic() + timeout
    while not check():
        if time.monotonic() > deadline:
            raise AssertionError("condition timed out")
        time.sleep(0.1)


class SilentProxy:
    """TCP proxy to PostgreSQL that forwards the handshake, then swallows every
    server reply from the first simple query on: the peer acknowledges at the TCP
    level and never answers, which no libpq timeout bounds."""

    def __init__(self, host, port, trigger=None):
        import socket

        self.target, self.trigger, self.accepted = (host, port), trigger, 0
        self.listener = socket.create_server(("127.0.0.1", 0))
        self.port = self.listener.getsockname()[1]
        self.sockets = [self.listener]
        threading.Thread(target=self.accept, daemon=True).start()

    def accept(self):
        import socket

        while True:
            try:
                client, _ = self.listener.accept()
            except OSError:
                return
            server = socket.create_connection(self.target)
            self.accepted += 1
            self.sockets += [client, server]
            frozen = threading.Event()
            threading.Thread(target=self.upstream, args=(client, server, frozen, self.trigger),
                             daemon=True).start()
            threading.Thread(target=self.downstream, args=(server, client, frozen), daemon=True).start()

    @staticmethod
    def upstream(client, server, frozen, trigger=None):
        buffer, startup = b"", True
        while True:
            try:
                data = client.recv(65536)
            except OSError:
                return
            if not data:
                return
            buffer += data
            while True:  # walk message boundaries to spot the first 'Q'
                if startup:
                    if len(buffer) < 8:
                        break
                    size = int.from_bytes(buffer[:4], "big")
                    code = int.from_bytes(buffer[4:8], "big")
                    if len(buffer) < size:
                        break
                    buffer, startup = buffer[size:], code == 80877103  # SSLRequest: startup follows
                else:
                    if len(buffer) < 5:
                        break
                    size = int.from_bytes(buffer[1:5], "big") + 1
                    if len(buffer) < size:
                        break
                    if buffer[:1] == b"Q" and (trigger is None or trigger in buffer[:size]):
                        frozen.set()
                    buffer = buffer[size:]
            with contextlib.suppress(OSError):
                server.sendall(data)

    @staticmethod
    def downstream(server, client, frozen):
        while True:
            try:
                data = server.recv(65536)
            except OSError:
                return
            if not data:
                return
            if not frozen.is_set():
                with contextlib.suppress(OSError):
                    client.sendall(data)

    def close(self):
        import socket

        for sock in self.sockets:
            # shutdown() first: on Linux close() alone neither sends FIN nor wakes a
            # thread blocked in recv() on the same socket.
            with contextlib.suppress(OSError):
                sock.shutdown(socket.SHUT_RDWR)
            with contextlib.suppress(OSError):
                sock.close()


class TestCase(unittest.TestCase):
    """Every case starts and ends without an unverified run left by another."""

    def setUp(self):
        worker.unverified = worker.stop_requested_at = None
        self.addCleanup(setattr, worker, "unverified", None)
        self.addCleanup(setattr, worker, "stop_requested_at", None)


class DebounceTest(TestCase):
    def poll(self, debounce, marks, step=10.0):
        """Poll every `step` seconds; return the times at which a run would start."""
        runs, now = [], 0.0
        for mark in marks:
            if debounce.ready(mark, now):
                runs.append(now)
            now += step
        return runs

    def test_burst_inside_quiet_window_is_one_run(self):
        # Five notifications 4 s apart (inside the 5 s window), then silence.
        self.assertEqual(self.poll(worker.Debounce(5, 30), [1, 2, 3, 4, 5, 5, 5], step=4.0), [24.0])

    def test_steady_state_without_dirty_never_waits(self):
        self.assertEqual(self.poll(worker.Debounce(5, 30), [None] * 5), [0.0, 10.0, 20.0, 30.0, 40.0])

    def test_first_run_after_idle_waits_quiet_window_only(self):
        runs = self.poll(worker.Debounce(5, 30), [None, None, 7, 7, 7, 7, 7, 7, None], step=1.0)
        self.assertEqual(runs, [0.0, 1.0, 7.0, 8.0])  # pending seen at 2 s, runs after 5 s quiet

    def test_continuous_stream_runs_at_the_cap(self):
        debounce = worker.Debounce(5, 30)
        runs, now = [], 0.0
        for mark in range(1, 100):  # a new generation every second
            if debounce.ready(mark, now):
                runs.append(now)
                debounce.published()  # each run publishes; the stream goes on
            now += 1.0
        self.assertEqual(runs[0], 30.0)
        self.assertTrue(all(b - a == 31.0 for a, b in zip(runs, runs[1:])), runs)

    def test_disabled_and_cap_not_below_quiet(self):
        self.assertEqual(self.poll(worker.Debounce(0, 30), [1, 2, 3]), [0.0, 10.0, 20.0])
        self.assertEqual(worker.Debounce(30, 5).cap, 30)

    def test_wake_is_the_remaining_delay(self):
        debounce = worker.Debounce(5, 30)
        self.assertFalse(debounce.ready(1, 0.0))
        self.assertEqual(debounce.wake, 5.0)
        self.assertFalse(debounce.ready(2, 3.0))  # window restarts
        self.assertEqual(debounce.wake, 5.0)
        # Near the cap the cap, not the quiet window, bounds the sleep.
        for tick in range(4, 28):
            debounce.ready(tick, float(tick))
        self.assertFalse(debounce.ready(99, 28.0))
        self.assertEqual(debounce.wake, 2.0)

    def test_cadence_after_an_idle_poll(self):
        debounce, idle = worker.Debounce(5, 30), 10.0
        now = 0.0
        self.assertTrue(debounce.ready(None, now))  # idle poll; an update lands just after it
        now += worker.next_delay("idle", 0, debounce, idle)
        self.assertEqual(now, 10.0)
        self.assertFalse(debounce.ready(1, now))  # first sight of the update
        now += worker.next_delay("debouncing", 0, debounce, idle)
        self.assertEqual(now, 15.0)  # sleeps the remaining 5 s, not another 10
        self.assertTrue(debounce.ready(1, now))
        self.assertEqual(worker.next_delay("building", 0, debounce, idle), 0)  # bootstrap: no inter-poll sleep
        self.assertEqual(worker.next_delay("debouncing", 2, debounce, idle), 20)

    def test_environment_validation(self):
        for name, call in (
            ("HEALTH_DBT_DEBOUNCE_QUIET_SECONDS", worker.debounce_from_environment),
            ("HEALTH_DBT_IDLE_POLL_SECONDS", worker.idle_poll_seconds),
        ):
            with mock.patch.dict(os.environ, {name: "abc"}), self.assertRaises(worker.WorkerError):
                call()
        with mock.patch.dict(os.environ, {"HEALTH_DBT_STATEMENT_TIMEOUT": "0"}):
            with self.assertRaises(worker.WorkerError):
                worker.dbt_session_options("s", "a")

    def test_defaults_match_the_freshness_target(self):
        with mock.patch.dict(os.environ, clear=True):
            debounce = worker.debounce_from_environment()
            self.assertEqual(worker.idle_poll_seconds(), 5.0)
            self.assertEqual(worker.shutdown_graces(), (8.0, 4.0, 45.0))
        self.assertEqual((debounce.quiet, debounce.cap), (5.0, 30.0))

    @needs_pg
    def test_dirty_notifications_through_the_real_mark_query(self):
        with psycopg2.connect(**admin_config()) as conn, conn.cursor() as cur:
            cur.execute("create temp table hdbt_state(singleton bool, shadow_enabled bool, initialized bool,"
                        " formula_id text, ready bool)")
            cur.execute("create temp table hdbt_dirty(date text primary key, generation bigint)")
            cur.execute("create temp table hdbt_backfill(date text)")
            cur.execute("insert into hdbt_state values(true,true,true,%s,true)", (worker.FORMULA,))
            debounce, runs, now = worker.Debounce(5, 30), 0, 0.0
            for tick in range(20):  # four notifications 1 s apart, then quiet
                if tick < 4:
                    cur.execute("insert into hdbt_dirty values(%s,%s) on conflict(date) do update"
                                " set generation=excluded.generation", (f"2026-01-0{tick + 1}", tick + 1))
                mark = worker.steady_dirty_mark(cur)
                if debounce.ready(mark, now) and mark is not None:  # None: nothing to run
                    runs += 1
                    debounce.published()
                    cur.execute("delete from hdbt_dirty")
                now += 1.0
            self.assertEqual(runs, 1)
            # Bootstrap (backfill pending) is never delayed.
            cur.execute("insert into hdbt_dirty values('2026-02-01',99); insert into hdbt_backfill values('x')")
            self.assertIsNone(worker.steady_dirty_mark(cur))


class OnceTest(TestCase):
    """Drive once() with its collaborators replaced."""

    def run_once(self, debounce, decisions, publish, clock):
        conn = mock.MagicMock()
        patches = (
            mock.patch.object(worker.psycopg2, "connect", create=True, return_value=conn),
            mock.patch.object(worker, "authorize"),
            mock.patch.object(worker, "steady_dirty_mark", return_value=7),
            mock.patch.object(worker, "capture", return_value=(1, "epoch", ["2026-01-01"])),
            mock.patch.object(worker, "build"),
            mock.patch.object(worker, "publish", side_effect=publish),
            mock.patch.object(worker.time, "monotonic", side_effect=lambda: clock[0]),
        )
        with contextlib.ExitStack() as stack:
            for patch in patches:
                stack.enter_context(patch)
            return worker.once("s", "t", {}, 1, decisions, debounce=debounce)

    def test_stale_publication_neither_waits_again_nor_starves_decisions(self):
        debounce, decisions, clock = worker.Debounce(5, 30), mock.Mock(), [0.0]
        decisions.run.return_value = None
        outcomes = iter(["stale", "published"])
        statuses = []
        for now in (0.0, 6.0, 6.5):
            clock[0] = now
            statuses.append(self.run_once(debounce, decisions, lambda *a: next(outcomes), clock))
        self.assertEqual(statuses, ["debouncing", "stale", "published"])
        self.assertEqual(decisions.run.call_count, 2)  # after the stale attempt and after publishing
        # A published run ends the waited state: new dirty dates wait again.
        clock[0] = 7.0
        self.assertEqual(self.run_once(debounce, decisions, lambda *a: "published", clock), "debouncing")

    def test_surviving_backend_propagates_through_decision_replay(self):
        replay = worker.DecisionReplay()
        with mock.patch.object(worker, "replay_decisions", side_effect=worker.WorkerError(worker.SURVIVED)):
            with self.assertRaises(worker.WorkerError):
                replay.run(None, {}, "s", 1)
        with mock.patch.object(worker, "replay_decisions", side_effect=RuntimeError):
            self.assertEqual(replay.run(None, {}, "s", 1), "decision_retry")


class MainTest(TestCase):
    def run_main(self, error):
        def fake_once(*args, **kwargs):
            worker.STOP.set()  # a SIGTERM arrived while the build was being stopped
            raise error

        saved = signal.getsignal(signal.SIGTERM), signal.getsignal(signal.SIGINT)
        threads = set(threading.enumerate())
        out = io.StringIO()
        try:
            with mock.patch.dict(os.environ, {"HEALTH_DBT_WORKER_ENABLED": "true"}), mock.patch.object(
                worker, "once", fake_once
            ), mock.patch.object(worker, "configuration", return_value=("s", "t", {}, 1)), mock.patch.object(
                sys, "argv", ["worker"]
            ), contextlib.redirect_stdout(out):
                code = worker.main()
        finally:
            settle_threads(threads)  # main()'s canceller may still be setting STOP
            worker.STOP.clear()
            signal.set_wakeup_fd(-1)
            signal.signal(signal.SIGTERM, saved[0])
            signal.signal(signal.SIGINT, saved[1])
        return code, out.getvalue()

    def test_unverified_cleanup_at_shutdown_is_logged_and_nonzero(self):
        code, out = self.run_main(worker.WorkerError(worker.SURVIVED))
        self.assertEqual(code, 1)
        self.assertEqual(json.loads(out)["status"], worker.SURVIVED)

    def test_ordinary_interrupt_at_shutdown_stays_a_clean_stop(self):
        self.assertEqual(self.run_main(worker.WorkerError("build_interrupted")), (0, ""))


class BuildCleanupTest(TestCase):
    CONFIG = {"user": "health_t_" + "0" * 32, "password": "p"}

    def build(self, **patches):
        with mock.patch.dict(os.environ, {"HEALTH_DBT_PARSE_CACHE_DIR": ""}):
            return worker.build(self.CONFIG, "s", [], str(uuid.uuid4()))

    def test_bad_or_oversized_graces_fail_before_dbt_starts(self):
        for env in ({"HEALTH_DBT_SIGINT_GRACE_SECONDS": "x"},
                    {"HEALTH_DBT_SIGINT_GRACE_SECONDS": "30", "HEALTH_DBT_SIGTERM_GRACE_SECONDS": "10"},
                    {"HEALTH_DBT_SHUTDOWN_DEADLINE_SECONDS": "51"},
                    {"HEALTH_DBT_SHUTDOWN_DEADLINE_SECONDS": "9"},
                    {"HEALTH_DBT_SHUTDOWN_DEADLINE_SECONDS": "20"},  # 8 + 4 + reserves > 20
                    {"HEALTH_DBT_SHUTDOWN_DEADLINE_SECONDS": "x"}):
            with mock.patch.dict(os.environ, env), mock.patch.object(worker.subprocess, "Popen") as popen:
                with self.assertRaises(worker.WorkerError) as raised:
                    self.build()
                self.assertEqual(str(raised.exception), "configuration")
                popen.assert_not_called()
        with mock.patch.dict(os.environ, {"HEALTH_DBT_SIGINT_GRACE_SECONDS": "20",
                                          "HEALTH_DBT_SIGTERM_GRACE_SECONDS": "10"}):
            self.assertEqual(worker.shutdown_graces(), (20.0, 10.0, 45.0))
        with mock.patch.dict(os.environ, {"HEALTH_DBT_SHUTDOWN_DEADLINE_SECONDS": "50"}):
            self.assertEqual(worker.shutdown_graces(), (8.0, 4.0, 50.0))

    def run_build(self, tree, remaining):
        worker.unverified = None  # each call stands alone unless a case says otherwise
        with mock.patch.object(worker.subprocess, "Popen"), mock.patch.object(
            worker, "OwnedTree", tree
        ), mock.patch.object(worker, "reap_backends", return_value=remaining) as reap:
            try:
                self.build()
            except worker.WorkerError as error:
                return str(error), reap
            return None, reap

    def test_survivor_category_replaces_the_failure(self):
        for clean, remaining in ((True, 2), (True, None), (False, 0)):
            with self.subTest(clean=clean, remaining=remaining):
                tree = FakeTree(stop=clean)
                self.assertEqual(self.run_build(tree, remaining)[0], worker.SURVIVED)
                self.assertTrue(tree.finished)
        self.assertEqual(self.run_build(FakeTree(stop=True), 0)[0], "dbt_build")

    def test_signalling_error_is_unverified_cleanup(self):
        # The reaper still runs, and a zero backend count cannot vouch for the processes.
        for error in (OSError("boom"), PermissionError(), RuntimeError()):
            with self.subTest(error=type(error).__name__):
                tree = FakeTree(stop=error)
                category, reap = self.run_build(tree, 0)
                self.assertEqual(category, worker.SURVIVED)
                reap.assert_called_once()
                self.assertTrue(tree.finished)

    def test_success_is_accepted_only_after_the_tree_drains(self):
        # Exit 0 and a drained tree: no cleanup at all (the receipt check comes next).
        with self.assertRaises(FileNotFoundError):  # no run_results.json from the mock
            with mock.patch.object(worker.subprocess, "Popen"), mock.patch.object(
                worker, "OwnedTree", FakeTree(returncode=0)
            ), mock.patch.object(worker, "reap_backends") as reap:
                self.build()
        reap.assert_not_called()
        # Exit 0 with a lingering child: cleaned, and the build fails.
        category, reap = self.run_build(FakeTree(returncode=0, drains=False, stop=True), 0)
        self.assertEqual(category, "dbt_build")
        reap.assert_called_once()
        category, _ = self.run_build(FakeTree(returncode=0, drains=False, stop=False), 0)
        self.assertEqual(category, worker.SURVIVED)

    def test_exiting_leader_with_a_signal_ignoring_child_is_cleaned(self):
        with tempfile.TemporaryDirectory() as temp:
            marker = Path(temp, "child.pid")
            fake = Path(temp, "dbt")
            fake.write_text(f"""#!{sys.executable}
import os, signal, subprocess, sys, time
child = subprocess.Popen([sys.executable, "-c", "import os,signal,time;"
    "signal.signal(signal.SIGINT,signal.SIG_IGN);signal.signal(signal.SIGTERM,signal.SIG_IGN);"
    "open({str(marker)!r},'w').write(str(os.getpid()));time.sleep(300)"])
while not os.path.exists({str(marker)!r}):
    time.sleep(0.05)
sys.exit(3)  # the leader fails and exits while its child lives on
""")
            fake.chmod(fake.stat().st_mode | stat.S_IXUSR)
            env = {"PATH": f"{temp}:{os.environ['PATH']}", "HEALTH_DBT_SIGINT_GRACE_SECONDS": "0.5",
                   "HEALTH_DBT_SIGTERM_GRACE_SECONDS": "0.5", "HEALTH_DBT_PARSE_CACHE_DIR": ""}
            with mock.patch.dict(os.environ, env), mock.patch.object(worker, "reap_backends", return_value=0):
                with self.assertRaises(worker.WorkerError) as raised:
                    worker.build(self.CONFIG, "s", [], str(uuid.uuid4()))
            self.assertEqual(str(raised.exception), "dbt_build")
            child = int(marker.read_text())
            time.sleep(0.2)
            with self.assertRaises(ProcessLookupError):
                os.kill(child, 0)


    def test_unverified_run_blocks_the_next_build_until_verified_gone(self):
        tree = FakeTree(stop=False)
        self.assertEqual(self.run_build(tree, 0)[0], worker.SURVIVED)
        self.assertTrue(tree.kept_leader)  # its group id stays pinned for the retry
        self.assertIs(worker.unverified[0], tree)
        first_tag = worker.unverified[2]
        # Next daemon poll: still alive, so dbt must not start; the old tag is reaped again.
        with mock.patch.object(worker.subprocess, "Popen") as popen, mock.patch.object(
            worker, "reap_backends", return_value=0
        ) as reap, self.assertRaises(worker.WorkerError) as raised:
            self.build()
        self.assertEqual(str(raised.exception), worker.SURVIVED)
        popen.assert_not_called()
        self.assertEqual(reap.call_args.args[1], first_tag)
        # Once the old run is verified gone, the next build starts and the old leader is reaped.
        tree.stop_result = True
        with mock.patch.object(worker.subprocess, "Popen") as popen, mock.patch.object(
            worker, "OwnedTree", FakeTree(stop=True)
        ), mock.patch.object(worker, "reap_backends", return_value=0), self.assertRaises(worker.WorkerError):
            self.build()  # the new FakeTree then fails as dbt_build
        popen.assert_called_once()
        self.assertFalse(tree.kept_leader)
        self.assertIsNone(worker.unverified)

    def test_unverified_run_stops_a_poll_before_capture(self):
        worker.unverified = (FakeTree(stop=False), self.CONFIG, worker.RUN_APPLICATION + "old")
        conn = mock.MagicMock()
        with mock.patch.object(worker.psycopg2, "connect", create=True, return_value=conn), mock.patch.object(
            worker, "authorize"
        ), mock.patch.object(worker, "capture") as capture, mock.patch.object(
            worker, "reap_backends", return_value=0
        ), mock.patch.object(worker, "write_status_by", return_value=True), contextlib.redirect_stdout(io.StringIO()):
            with self.assertRaises(worker.WorkerError) as raised:
                worker.once("s", "t", self.CONFIG, 1, mock.Mock())
        self.assertEqual(str(raised.exception), worker.SURVIVED)
        capture.assert_not_called()

    def stopping_tree(self):
        tree = FakeTree()

        def drain(graces, deadline):
            worker.request_stop()  # SIGTERM lands while the old run drains successfully
            return True

        tree.stop = drain
        self.addCleanup(worker.STOP.clear)
        return tree

    def test_stop_during_a_successful_quarantine_retry_starts_nothing_in_a_poll(self):
        worker.unverified = (self.stopping_tree(), self.CONFIG, worker.RUN_APPLICATION + "old")
        conn = mock.MagicMock()
        with mock.patch.object(worker.psycopg2, "connect", create=True, return_value=conn), mock.patch.object(
            worker, "authorize"
        ), mock.patch.object(worker, "steady_dirty_mark", return_value=None), mock.patch.object(
            worker, "capture"
        ) as capture, mock.patch.object(worker, "reap_backends", return_value=0), mock.patch.object(
            worker.subprocess, "Popen"
        ) as popen:
            self.assertEqual(worker.once("s", "t", self.CONFIG, 1, mock.Mock()), "stopped")
        capture.assert_not_called()
        popen.assert_not_called()
        self.assertIsNone(worker.unverified)

    def test_stop_during_a_successful_quarantine_retry_starts_nothing_in_a_build(self):
        worker.unverified = (self.stopping_tree(), self.CONFIG, worker.RUN_APPLICATION + "old")
        with mock.patch.object(worker.subprocess, "Popen") as popen, mock.patch.object(
            worker, "reap_backends", return_value=0
        ), self.assertRaises(worker.WorkerError) as raised:
            self.build()
        self.assertEqual(str(raised.exception), "build_interrupted")
        popen.assert_not_called()

    def test_stop_before_launch_starts_no_process(self):
        # The stop lands after build()'s first STOP check, while it prepares the launch:
        # only the guard right before Popen can catch it.
        self.addCleanup(worker.STOP.clear)

        def children_before():
            worker.request_stop()
            return frozenset()

        with mock.patch.object(worker.OwnedTree, "children_before", side_effect=children_before) as hook, \
                mock.patch.object(worker.subprocess, "Popen") as popen, \
                self.assertRaises(worker.WorkerError) as raised:
            self.build()
        hook.assert_called_once()
        self.assertEqual(str(raised.exception), "build_interrupted")
        popen.assert_not_called()

    def test_status_write_after_an_expired_stop_deadline_is_skipped(self):
        clock = [1000.0]
        worker.stop_requested_at = 1000.0 - 46  # SIGTERM 46 s ago: the 45 s deadline has passed
        with mock.patch.object(worker.time, "monotonic", side_effect=lambda: clock[0]):
            self.assertEqual(worker.stop_budget(45.0), 0.0)
            for raise_it in (
                lambda: worker.finish_tree(FakeTree(finish=OSError()), keep_leader=False),
                lambda: worker.clear_unverified((8.0, 4.0), worker.stop_budget(45.0)),
            ):
                worker.unverified = (FakeTree(stop=False), None, None)  # drain-only retry fails
                with self.assertRaises(worker.WorkerError) as raised:
                    raise_it()
                self.assertLessEqual(raised.exception.deadline, 1000.0 - 1)
                with mock.patch.object(worker, "bounded") as bounded:
                    self.assertFalse(worker.write_status_by({}, "s", raised.exception.deadline, worker.SURVIVED))
                bounded.assert_not_called()
            # Before any stop, the same failure keeps its normal status window.
            worker.stop_requested_at = None
            with self.assertRaises(worker.WorkerError) as raised:
                worker.finish_tree(FakeTree(finish=OSError()), keep_leader=False)
            self.assertEqual(raised.exception.deadline, 1000.0 + worker.STATUS_RESERVE)

    def test_cleanup_after_a_stop_gets_only_the_rest_of_the_deadline(self):
        self.assertEqual(worker.stop_budget(45.0), 45.0)
        worker.stop_requested_at = time.monotonic() - 40
        self.assertLessEqual(worker.stop_budget(45.0), 5.0)
        worker.stop_requested_at = time.monotonic() - 60
        self.assertEqual(worker.stop_budget(45.0), 0.0)

    def test_finalization_failure_is_unverified_cleanup(self):
        self.assertEqual(self.run_build(FakeTree(stop=True, finish=OSError()), 0)[0], worker.SURVIVED)
        self.assertEqual(self.run_build(FakeTree(stop=False, finish=OSError()), 0)[0], worker.SURVIVED)

    def test_a_scan_proves_an_empty_tree_only_if_no_process_was_created_meanwhile(self):
        tree = worker.OwnedTree(mock.Mock(pid=4242))
        tree.linux = True
        zombie_only = {5000: ("Z", os.getpid(), 4242)}  # a scan that missed a fork-and-exit
        with mock.patch.object(worker, "proc_table", return_value=zombie_only), mock.patch.object(
            worker, "last_pid", side_effect=iter(range(100, 10000))
        ), mock.patch.object(worker.os, "waitpid") as waitpid:
            self.assertTrue(tree.live())  # never a quiet scan: not certified
        waitpid.assert_not_called()
        with mock.patch.object(worker, "proc_table", return_value=zombie_only), mock.patch.object(
            worker, "last_pid", return_value=100
        ), mock.patch.object(worker.os, "waitpid") as waitpid:
            self.assertFalse(tree.live())
        waitpid.assert_called_once_with(5000, os.WNOHANG)
        table = mock.Mock(return_value=zombie_only)
        with mock.patch.object(worker, "proc_table", table), mock.patch.object(
            worker, "last_pid", return_value=None
        ), mock.patch.object(worker.os, "waitpid"):
            self.assertFalse(tree.live())
        self.assertEqual(table.call_count, 2)  # without the counter: two empty scans

    @needs_subreaper
    def test_linux_descendant_adopted_during_sigkill_is_killed(self):
        # The escaped grandchild's parent ignores SIGINT and SIGTERM, so it is alive
        # (and the grandchild not yet a direct child) when SIGKILL is first sent.
        with tempfile.TemporaryDirectory() as temp:
            marker = Path(temp, "escaped.pid")
            parent = Path(temp, "parent.py")
            parent.write_text(f"""import os, signal, subprocess, sys, time
signal.signal(signal.SIGINT, signal.SIG_IGN)
signal.signal(signal.SIGTERM, signal.SIG_IGN)
subprocess.Popen([sys.executable, "-c", "import os,signal,time;os.setsid();"
    "signal.signal(signal.SIGINT,signal.SIG_IGN);signal.signal(signal.SIGTERM,signal.SIG_IGN);"
    "open({str(marker)!r},'w').write(str(os.getpid()));time.sleep(300)"])
time.sleep(300)
""")
            fake_dbt(temp, f"""import os, subprocess, sys, time
subprocess.Popen([sys.executable, {str(parent)!r}])
while not os.path.exists({str(marker)!r}):
    time.sleep(0.05)
sys.exit(3)
""")
            env = {"PATH": f"{temp}:{os.environ['PATH']}", "HEALTH_DBT_SIGINT_GRACE_SECONDS": "0.5",
                   "HEALTH_DBT_SIGTERM_GRACE_SECONDS": "0.5", "HEALTH_DBT_PARSE_CACHE_DIR": ""}
            with mock.patch.dict(os.environ, env), mock.patch.object(worker, "reap_backends", return_value=0):
                with self.assertRaises(worker.WorkerError) as raised:
                    worker.build(self.CONFIG, "s", [], str(uuid.uuid4()))
            escaped = int(marker.read_text())
            if not gone(escaped):
                kill_leftover(escaped)
                self.fail("adopted descendant survived SIGKILL")
            self.assertEqual(str(raised.exception), "dbt_build")

    def test_exit_zero_with_valid_receipt_and_lingering_child_fails(self):
        with tempfile.TemporaryDirectory() as temp:
            marker = Path(temp, "child.pid")
            fake_dbt(temp, f"""import os, subprocess, sys, time
{receipt_snippet()}
subprocess.Popen([sys.executable, "-c", "import os,signal,time;"
    "signal.signal(signal.SIGINT,signal.SIG_IGN);"
    "open({str(marker)!r},'w').write(str(os.getpid()));time.sleep(300)"])
while not os.path.exists({str(marker)!r}):
    time.sleep(0.05)
""")
            env = {"PATH": f"{temp}:{os.environ['PATH']}", "HEALTH_DBT_SIGINT_GRACE_SECONDS": "0.5",
                   "HEALTH_DBT_SIGTERM_GRACE_SECONDS": "0.5", "HEALTH_DBT_PARSE_CACHE_DIR": ""}
            with mock.patch.dict(os.environ, env), mock.patch.object(worker, "reap_backends",
                                                                     return_value=0) as reap:
                with self.assertRaises(worker.WorkerError) as raised:
                    worker.build(self.CONFIG, "s", [], str(uuid.uuid4()))
            self.assertEqual(str(raised.exception), "dbt_build")
            reap.assert_called_once()
            child = int(marker.read_text())
            wait_until(lambda: gone(child), timeout=5)

    def test_exit_zero_after_children_finish_is_accepted(self):
        with tempfile.TemporaryDirectory() as temp:
            fake_dbt(temp, f"""import os, subprocess, sys
{receipt_snippet()}
subprocess.run([sys.executable, "-c", "pass"])
""")
            env = {"PATH": f"{temp}:{os.environ['PATH']}", "HEALTH_DBT_PARSE_CACHE_DIR": ""}
            with mock.patch.dict(os.environ, env), mock.patch.object(worker, "reap_backends") as reap:
                worker.build(self.CONFIG, "s", [], str(uuid.uuid4()))
            reap.assert_not_called()

    @needs_subreaper
    def test_linux_process_that_left_the_group_is_still_owned_and_killed(self):
        # A grandchild that starts its own session (escaping killpg), ignores
        # SIGINT/SIGTERM and is orphaned when the leader exits. With the subreaper it
        # comes back to the worker as a direct child and is SIGKILLed by PID.
        with tempfile.TemporaryDirectory() as temp:
            marker = Path(temp, "escaped.pid")
            fake_dbt(temp, f"""import os, subprocess, sys, time
subprocess.Popen([sys.executable, "-c", "import os,signal,time;os.setsid();"
    "signal.signal(signal.SIGINT,signal.SIG_IGN);signal.signal(signal.SIGTERM,signal.SIG_IGN);"
    "open({str(marker)!r},'w').write(str(os.getpid()));time.sleep(300)"])
while not os.path.exists({str(marker)!r}):
    time.sleep(0.05)
sys.exit(3)
""")
            env = {"PATH": f"{temp}:{os.environ['PATH']}", "HEALTH_DBT_SIGINT_GRACE_SECONDS": "0.5",
                   "HEALTH_DBT_SIGTERM_GRACE_SECONDS": "0.5", "HEALTH_DBT_PARSE_CACHE_DIR": ""}
            with mock.patch.dict(os.environ, env), mock.patch.object(worker, "reap_backends", return_value=0):
                with self.assertRaises(worker.WorkerError) as raised:
                    worker.build(self.CONFIG, "s", [], str(uuid.uuid4()))
            self.assertEqual(str(raised.exception), "dbt_build")
            escaped = int(marker.read_text())
            # Killed and already reaped by the worker: not even a zombie is left.
            self.assertFalse(Path(f"/proc/{escaped}").exists())

    @needs_subreaper
    def test_linux_leader_stays_unreaped_until_the_tree_drains(self):
        # The leader's PID is the group id. It must stay allocated (a zombie) while a
        # group member lives, so killpg can never reach a reused id.
        proc = subprocess.Popen([sys.executable, "-c", "import subprocess,sys;"
                                 "subprocess.Popen([sys.executable,'-c','import time;time.sleep(300)'])"],
                                start_new_session=True, stderr=subprocess.DEVNULL)
        self.addCleanup(kill_leftover, proc.pid)
        tree = worker.OwnedTree(proc)
        wait_until(tree.exited, timeout=10)
        self.assertEqual(tree.returncode(), 0)
        self.assertTrue(tree.live())  # the child of the exited leader
        self.assertIsNotNone(os.waitid(os.P_PID, proc.pid, os.WEXITED | os.WNOHANG | os.WNOWAIT))
        self.assertTrue(tree.stop((0.2, 0.2), time.monotonic() + 5))
        self.assertIsNone(proc.returncode)  # still unreaped after the drain
        tree.finish()
        self.assertEqual(proc.returncode, 0)


class ShutdownTest(TestCase):
    """SIGTERM while signalling fails: through main(), once() and build()."""

    def run_shutdown(self, failures):
        with tempfile.TemporaryDirectory() as temp:
            marker = Path(temp, "dbt.pid")
            fake_dbt(temp, f"""import os, time
open({str(marker)!r}, "w").write(str(os.getpid()))
time.sleep(300)
""")
            conn = mock.MagicMock()
            conn.closed = False
            leader = []

            def sigterm_once_running():
                wait_until(marker.exists, timeout=30)
                leader.append(int(marker.read_text()))
                os.kill(os.getpid(), signal.SIGTERM)  # the real handler sets STOP

            saved = signal.getsignal(signal.SIGTERM), signal.getsignal(signal.SIGINT)
            threads = set(threading.enumerate())
            out = io.StringIO()
            env = {"HEALTH_DBT_WORKER_ENABLED": "true", "PATH": f"{temp}:{os.environ['PATH']}",
                   "HEALTH_DBT_PARSE_CACHE_DIR": ""}
            patches = (
                mock.patch.dict(os.environ, env),
                mock.patch.object(sys, "argv", ["worker"]),
                mock.patch.object(worker, "configuration",
                                  return_value=("s", "t", {"user": "u", "password": "p"}, 1)),
                mock.patch.object(worker.psycopg2, "connect", create=True, return_value=conn),
                mock.patch.object(worker, "authorize"),
                mock.patch.object(worker, "steady_dirty_mark", return_value=None),
                mock.patch.object(worker, "capture", return_value=(1, "epoch", ["2026-01-01"])),
                mock.patch.object(worker, "reap_backends", return_value=0),
                mock.patch.object(worker, "write_status_by", return_value=True),
                *failures,
                contextlib.redirect_stdout(out),
            )
            try:
                threading.Thread(target=sigterm_once_running, daemon=True).start()
                with contextlib.ExitStack() as stack:
                    for patch in patches:
                        stack.enter_context(patch)
                    code = worker.main()
            finally:
                settle_threads(threads)  # main()'s canceller may still be setting STOP
                worker.STOP.clear()
                signal.set_wakeup_fd(-1)
                signal.signal(signal.SIGTERM, saved[0])
                signal.signal(signal.SIGINT, saved[1])
                for pid in leader:
                    kill_leftover(pid)
            return code, [json.loads(line) for line in out.getvalue().splitlines()]

    def test_signalling_failure_during_shutdown_exits_nonzero(self):
        code, lines = self.run_shutdown((mock.patch.object(worker.OwnedTree, "stop", side_effect=OSError("EPERM")),))
        self.assertEqual(code, 1)
        self.assertEqual(lines[0], {"event": worker.SURVIVED, "processes_drained": False,
                                    "backends_left": 0, "signalling_error": "OSError"})
        self.assertEqual(lines[-1]["status"], worker.SURVIVED)

    def test_signalling_and_finalization_failures_during_shutdown_exit_nonzero(self):
        # The process scan fails in stop() and again in finalization: still SURVIVED,
        # with both errors in the diagnostic, and exit 1.
        failures = [mock.patch.object(worker.OwnedTree, "live", side_effect=OSError("scan"))]
        if not LINUX_TREE:  # finalization scans only on Linux: make finish itself fail
            failures.append(mock.patch.object(worker.OwnedTree, "finish", side_effect=OSError("scan")))
        code, lines = self.run_shutdown(tuple(failures))
        self.assertEqual(code, 1)
        self.assertEqual(lines[0], {"event": worker.SURVIVED, "processes_drained": False, "backends_left": 0,
                                    "signalling_error": "OSError", "finalization_error": "OSError"})
        self.assertEqual(lines[-1]["status"], worker.SURVIVED)

    def test_diagnostic_precedes_a_bounded_status_write(self):
        conn, order = mock.MagicMock(), []
        conn.closed = False
        cur = conn.cursor.return_value.__enter__.return_value
        cur.execute.side_effect = lambda sql, *a: order.append(("control", sql))
        error = worker.WorkerError(worker.SURVIVED)
        error.deadline, error.detail = time.monotonic() + 1.0, {"backends_left": None}
        out = io.StringIO()

        def write(text):
            if text.strip():
                order.append(("log", json.loads(text)))
            return len(text)

        out.write = write
        status = mock.Mock(side_effect=lambda *a: order.append(("status", a)) or True)
        with mock.patch.object(worker.psycopg2, "connect", create=True, return_value=conn), mock.patch.object(
            worker, "authorize"
        ), mock.patch.object(worker, "steady_dirty_mark", return_value=None), mock.patch.object(
            worker, "capture", return_value=(1, "epoch", ["2026-01-01"])
        ), mock.patch.object(worker, "build", side_effect=error), mock.patch.object(
            worker, "write_status_by", status
        ), contextlib.redirect_stdout(out):
            with self.assertRaises(worker.WorkerError):
                worker.once("s", "t", {"user": "u"}, 1, mock.Mock())
        self.assertEqual([item[0] for item in order if item[0] != "control"], ["log", "status"])
        self.assertEqual(next(x[1] for x in order if x[0] == "log"),
                         {"event": worker.SURVIVED, "backends_left": None})
        # Through the bounded writer with the cleanup deadline, never the control connection.
        self.assertEqual(status.call_args.args, ({"user": "u"}, "s", error.deadline, worker.SURVIVED))
        self.assertFalse(any(x[0] == "control" and "last_status" in x[1] for x in order))

    def test_status_writer_gives_up_at_once_without_time(self):
        started = time.monotonic()
        self.assertFalse(worker.write_status_by({}, "s", time.monotonic() + 1, worker.SURVIVED))
        self.assertLess(time.monotonic() - started, 0.1)

    def test_bounded_abandons_a_call_at_the_deadline(self):
        release = threading.Event()
        self.addCleanup(release.set)
        started = time.monotonic()
        self.assertEqual(worker.bounded(time.monotonic() + 0.3, release.wait), (False, None))
        self.assertLess(time.monotonic() - started, 0.6)
        self.assertEqual(worker.bounded(time.monotonic() + 1, lambda: 7), (True, 7))
        with self.assertRaises(KeyError):
            worker.bounded(time.monotonic() + 1, {}.__getitem__, "x")

    def test_cleanup_respects_one_deadline(self):
        # A stuck tree and an unreachable database still finish within the budget.
        tree = mock.Mock()
        tree.stop.side_effect = lambda graces, deadline: time.sleep(max(0, deadline - time.monotonic())) or False
        started = time.monotonic()
        with self.assertRaises(worker.WorkerError) as raised:
            worker.cleanup(tree, {"host": "127.0.0.1", "port": 1, "user": "u", "password": "p", "dbname": "d"},
                           "x", (8, 4), 12.0)
        elapsed = time.monotonic() - started
        self.assertLess(elapsed, 12.0 - worker.STATUS_RESERVE + 0.5)
        self.assertGreater(raised.exception.deadline - time.monotonic(), worker.STATUS_RESERVE - 0.6)
        self.assertEqual(raised.exception.detail["processes_drained"], False)

    def test_reaper_without_enough_time_reports_unknown_at_once(self):
        started = time.monotonic()
        self.assertIsNone(worker.reap_backends({}, "x", time.monotonic() + 1))
        self.assertLess(time.monotonic() - started, 0.1)


class QuarantineStopTest(TestCase):
    """SIGTERM while a quarantined run waits for its retry."""

    CONFIG = {"user": "health_t_" + "0" * 32, "password": "p"}

    def run_main(self, polls, delay=10):
        calls = []

        def fake_once(*args, **kwargs):
            calls.append(1)
            return polls[len(calls) - 1]()

        def sigterm_in_backoff():
            wait_until(lambda: "dbt_backend_survived" in out.getvalue(), timeout=30)
            time.sleep(0.2)  # main() is now inside STOP.wait(backoff)
            os.kill(os.getpid(), signal.SIGTERM)

        saved = signal.getsignal(signal.SIGTERM), signal.getsignal(signal.SIGINT)
        threads = set(threading.enumerate())
        out = io.StringIO()
        try:
            threading.Thread(target=sigterm_in_backoff, daemon=True).start()
            with mock.patch.dict(os.environ, {"HEALTH_DBT_WORKER_ENABLED": "true"}), mock.patch.object(
                worker, "once", fake_once
            ), mock.patch.object(worker, "configuration", return_value=("s", "t", self.CONFIG, 1)), mock.patch.object(
                sys, "argv", ["worker"]
            ), mock.patch.object(worker, "next_delay", return_value=delay), mock.patch.object(
                worker, "reap_backends", return_value=0
            ), contextlib.redirect_stdout(out):
                code = worker.main()
        finally:
            settle_threads(threads)  # main()'s canceller may still be setting STOP
            worker.STOP.clear()
            signal.set_wakeup_fd(-1)
            signal.signal(signal.SIGTERM, saved[0])
            signal.signal(signal.SIGINT, saved[1])
        return code, [json.loads(line) for line in out.getvalue().splitlines()], len(calls)

    def survive(self, tree):
        def poll():
            worker.unverified = (tree, self.CONFIG, worker.RUN_APPLICATION + "old")
            raise worker.WorkerError(worker.SURVIVED)
        return poll

    def test_sigterm_during_backoff_with_a_survivor_exits_nonzero(self):
        tree = FakeTree(stop=False)
        code, lines, calls = self.run_main([self.survive(tree)])
        self.assertEqual((code, calls), (1, 1))
        self.assertEqual(lines[-2]["event"], worker.SURVIVED)
        self.assertEqual(lines[-1]["status"], worker.SURVIVED)

    def test_sigterm_during_backoff_exits_cleanly_once_the_survivor_is_gone(self):
        tree = FakeTree(stop=False)

        def poll():
            self.survive(tree)()

        code, _, _ = self.run_main([poll])
        self.assertEqual(code, 1)
        tree.stop_result = True  # the same situation, but the last retry verifies it gone
        code, _, _ = self.run_main([self.survive(tree)])
        self.assertEqual(code, 0)
        self.assertIsNone(worker.unverified)

    def test_failed_poll_during_stop_still_checks_the_quarantine(self):
        # The next poll fails for another reason before reaching the quarantine check.
        tree = FakeTree(stop=False)

        def failing_after_stop():
            wait_until(worker.STOP.is_set, timeout=30)
            raise RuntimeError("connect failed")

        code, lines, calls = self.run_main([self.survive(tree), failing_after_stop], delay=0.05)
        self.assertEqual(code, 1)
        self.assertEqual(lines[-1]["status"], worker.SURVIVED)

    def test_the_status_window_left_by_cleanup_is_enough_to_write(self):
        tree = mock.Mock()
        tree.stop.side_effect = lambda graces, deadline: time.sleep(max(0, deadline - time.monotonic())) or False

        def slow_reaper(config, application, deadline):
            time.sleep(max(0, deadline - time.monotonic()))
            return None

        with mock.patch.object(worker, "reap_backends", slow_reaper), self.assertRaises(worker.WorkerError) as raised:
            worker.cleanup(tree, {}, "x", (0.5, 0.5), 11.0)  # the smallest valid deadline
        error = raised.exception
        with mock.patch.object(worker, "bounded", return_value=(True, None)) as bounded:
            worker.write_status_by({}, "s", error.deadline, worker.SURVIVED)
        bounded.assert_called_once()  # attempted, not skipped
        finalization = FakeTree(finish=OSError())
        with self.assertRaises(worker.WorkerError) as raised:
            worker.finish_tree(finalization, keep_leader=False)
        self.assertGreaterEqual(raised.exception.deadline - time.monotonic(), worker.STATUS_MIN)

    def test_one_outstanding_call_per_key(self):
        release, started = threading.Event(), []
        self.addCleanup(release.set)

        def blocked():
            started.append(1)
            release.wait()
            return "late"

        for _ in range(4):  # four consecutive deadlines against the same blocked call
            self.assertEqual(worker.bounded(time.monotonic() + 0.1, blocked, key=("reap", "a")), (False, None))
        self.assertEqual(len(started), 1)
        self.assertEqual(worker.bounded(time.monotonic() + 0.1, blocked, key=("reap", "b")), (False, None))
        self.assertEqual(len(started), 2)  # another attempt has its own slot
        release.set()
        wait_until(lambda: ("reap", "a") not in worker._inflight and ("reap", "b") not in worker._inflight,
                   timeout=5)
        # The finished call's late result is never reused: a fresh call runs.
        self.assertEqual(worker.bounded(time.monotonic() + 1, lambda: "fresh", key=("reap", "a")), (True, "fresh"))


def fake_session():
    """A MagicMock connection that looks open and idle, as a reusable session does."""
    conn = mock.MagicMock()
    conn.closed = 0
    conn.info.transaction_status = psycopg2.extensions.TRANSACTION_STATUS_IDLE
    return conn


class ControlConnectionTest(TestCase):
    """The daemon keeps one control session across polls and reconnects only after errors."""

    def polls(self, captures, control, config=None, sessions=None):
        sessions = sessions if sessions is not None else []

        def connect(**kwargs):
            sessions.append(fake_session())
            return sessions[-1]

        decisions = mock.Mock()
        decisions.run.return_value = None
        results = []
        with mock.patch.object(worker.psycopg2, "connect", create=True, side_effect=connect) as opened, \
                mock.patch.object(worker, "authorize"), mock.patch.object(worker, "capture", side_effect=captures), \
                contextlib.redirect_stdout(io.StringIO()):
            for _ in captures:
                try:
                    results.append(worker.once("s", "t", config or {"user": "u"}, 1, decisions, control=control))
                except Exception as error:
                    results.append(type(error).__name__)
        return results, opened.call_count, sessions

    def test_idle_polls_share_one_session(self):
        control = worker.ControlConnection()
        results, opened, sessions = self.polls(["idle"] * 4, control)
        self.assertEqual((results, opened), (["idle"] * 4, 1))
        session = sessions[0]
        session.close.assert_not_called()
        # Every poll ends with DISCARD ALL in autocommit (advisory lock and settings reset).
        executed = [c.args[0] for c in session.cursor.return_value.__enter__.return_value.execute.call_args_list]
        self.assertEqual(executed.count("discard all"), 4)
        self.assertEqual(executed.count("select 1"), 3)  # a liveness check before each reuse
        control.discard()
        session.close.assert_called_once()

    def test_a_failed_poll_discards_the_session(self):
        control = worker.ControlConnection()
        results, opened, sessions = self.polls(
            ["idle", psycopg2.OperationalError("server closed the connection"), "idle"], control)
        self.assertEqual(results, ["idle", "OperationalError", "idle"])
        self.assertEqual(opened, 2)
        sessions[0].close.assert_called_once()
        sessions[1].close.assert_not_called()

    def test_a_worker_error_discards_the_session_too(self):
        control = worker.ControlConnection()
        _, opened, sessions = self.polls([worker.WorkerError("journal_regressed"), "idle"], control)
        self.assertEqual(opened, 2)
        sessions[0].close.assert_called_once()

    def test_a_session_dropped_while_idle_is_replaced_without_a_failed_poll(self):
        control = worker.ControlConnection()
        sessions = []
        self.polls(["idle"], control, sessions=sessions)
        cursor = sessions[0].cursor.return_value.__enter__.return_value
        cursor.execute.side_effect = psycopg2.OperationalError("terminating connection")
        results, opened, _ = self.polls(["idle"], control, sessions=sessions)
        self.assertEqual((results, opened), (["idle"], 1))
        self.assertEqual(len(sessions), 2)
        sessions[0].close.assert_called_once()

    def test_a_session_left_in_a_transaction_is_not_reused(self):
        control = worker.ControlConnection()
        sessions = []
        self.polls(["idle"], control, sessions=sessions)
        sessions[0].info.transaction_status = psycopg2.extensions.TRANSACTION_STATUS_INERROR
        self.polls(["idle"], control, sessions=sessions)
        self.assertEqual(len(sessions), 2)
        sessions[0].close.assert_called_once()

    def test_a_changed_dsn_gets_a_new_session(self):
        control = worker.ControlConnection()
        sessions = []
        self.polls(["idle"], control, config={"user": "u", "password": "a"}, sessions=sessions)
        self.polls(["idle"], control, config={"user": "u", "password": "b"}, sessions=sessions)
        self.assertEqual(len(sessions), 2)
        sessions[0].close.assert_called_once()

    def test_a_stop_discards_instead_of_resetting(self):
        control = worker.ControlConnection()
        self.addCleanup(worker.STOP.clear)
        session = fake_session()

        def stopping(*args, **kwargs):
            worker.request_stop()  # SIGTERM lands during the poll, which still returns normally
            return "idle"

        decisions = mock.Mock()
        decisions.run.return_value = None
        with mock.patch.object(worker.psycopg2, "connect", create=True, return_value=session) as opened, \
                mock.patch.object(worker, "authorize"), mock.patch.object(worker, "capture", stopping):
            self.assertEqual(worker.once("s", "t", {"user": "u"}, 1, decisions, control=control), "idle")
            executed = [c.args[0] for c in session.cursor.return_value.__enter__.return_value.execute.call_args_list]
            self.assertNotIn("discard all", executed)
            session.close.assert_called_once()
            self.assertIsNone(control.conn)
            # A stop during the wait between polls opens no session at all.
            self.assertEqual(worker.once("s", "t", {"user": "u"}, 1, decisions, control=control), "stopped")
            self.assertEqual(opened.call_count, 1)

    def test_the_session_bounds_unacknowledged_writes(self):
        with mock.patch.object(worker.psycopg2, "connect", create=True, return_value=fake_session()) as connect:
            worker.ControlConnection().open({"user": "u"})
        options = connect.call_args.kwargs
        self.assertEqual((options["keepalives"], options["tcp_user_timeout"]), (1, 30000))
        self.assertEqual(options["application_name"], "health-dbt-worker")

    def test_without_a_control_connection_each_poll_closes_its_own(self):
        results, opened, sessions = self.polls(["idle", "idle"], None)
        self.assertEqual((results, opened), (["idle", "idle"], 2))
        for session in sessions:
            session.close.assert_called_once()

    def test_main_reuses_one_control_connection_and_closes_it_on_exit(self):
        seen = []

        def fake_once(*args, control=None, **kwargs):
            seen.append(control)
            if len(seen) == 3:
                worker.STOP.set()
            return "idle"

        saved = signal.getsignal(signal.SIGTERM), signal.getsignal(signal.SIGINT)
        threads = set(threading.enumerate())
        try:
            with mock.patch.dict(os.environ, {"HEALTH_DBT_WORKER_ENABLED": "true"}), \
                    mock.patch.object(worker, "once", fake_once), \
                    mock.patch.object(worker, "configuration", return_value=("s", "t", {}, 1)), \
                    mock.patch.object(worker.ControlConnection, "discard") as discard, \
                    mock.patch.object(sys, "argv", ["worker"]), contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(worker.main(), 0)
        finally:
            settle_threads(threads)
            worker.STOP.clear()
            signal.set_wakeup_fd(-1)
            signal.signal(signal.SIGTERM, saved[0])
            signal.signal(signal.SIGINT, saved[1])
        self.assertEqual(len(seen), 3)
        self.assertIsInstance(seen[0], worker.ControlConnection)
        self.assertTrue(all(c is seen[0] for c in seen))
        discard.assert_called_once()


@needs_pg
class ControlConnectionDatabaseTest(TestCase):
    """Against a real server: one backend across polls, nothing carried from poll to poll."""

    def setUp(self):
        super().setUp()
        self.tenant = Tenant()
        self.addCleanup(self.tenant.drop)

    def admin(self, sql, *params):
        with psycopg2.connect(**self.tenant.admin) as conn, conn.cursor() as cur:
            cur.execute(sql, params)
            return cur.fetchall()

    def lock_holders(self):
        return self.admin("select count(*) from pg_locks where locktype='advisory' and pid in"
                          " (select pid from pg_stat_activity where usename=%s)", self.tenant.user)[0][0]

    def test_polls_share_a_backend_and_release_the_lock_and_settings(self):
        control = worker.ControlConnection()
        self.addCleanup(control.discard)
        seen = []

        def capture(cur, batch, attempt, bootstrap_batch=None, flood=None):
            # Each poll must start like a fresh session: connect-time search_path and timeouts.
            cur.execute("select pg_backend_pid(), current_setting('search_path'), current_setting('lock_timeout'),"
                        " current_setting('statement_timeout'), current_setting('transaction_isolation')")
            seen.append(cur.fetchone())
            cur.execute("set search_path to pg_catalog,public")  # session-level, like authorize()
            cur.execute("set session statement_timeout='1s'")
            return "idle"

        decisions = mock.Mock()
        decisions.run.return_value = None
        with mock.patch.object(worker, "authorize"), mock.patch.object(worker, "capture", capture):
            for _ in range(3):
                self.assertEqual(worker.once("s", "t", self.tenant.config, 1, decisions, control=control), "idle")
                self.assertEqual(self.lock_holders(), 0)  # the tenant lock never outlives a poll
                self.assertEqual(self.tenant.count("health-dbt-worker"), 1)
        self.assertEqual(len({row[0] for row in seen}), 1)
        self.assertEqual({row[1:] for row in seen}, {("pg_catalog", "5s", "10min", "read committed")})

        # A session the server ends while idle is replaced at the next poll, which succeeds.
        self.admin("select pg_terminate_backend(pid) from pg_stat_activity where usename=%s"
                   " and application_name='health-dbt-worker'", self.tenant.user)
        with mock.patch.object(worker, "authorize"), mock.patch.object(worker, "capture", capture):
            self.assertEqual(worker.once("s", "t", self.tenant.config, 1, decisions, control=control), "idle")
        self.assertNotEqual(seen[-1][0], seen[0][0])
        control.discard()
        self.assertEqual(self.tenant.count("health-dbt-worker"), 0)

    def test_a_second_worker_still_gets_the_lock_between_polls(self):
        control = worker.ControlConnection()
        self.addCleanup(control.discard)
        decisions = mock.Mock()
        decisions.run.return_value = None
        with mock.patch.object(worker, "authorize"), mock.patch.object(worker, "capture", return_value="idle"):
            self.assertEqual(worker.once("s", "t", self.tenant.config, 1, decisions, control=control), "idle")
            # The daemon is idle between polls: a one-shot run (the installer) gets the lock.
            self.assertEqual(worker.once("s", "t", self.tenant.config, 1, decisions), "idle")


@needs_pg
class DatabaseTest(TestCase):
    def setUp(self):
        super().setUp()
        self.tenant, self.other = Tenant(), Tenant()
        self.addCleanup(self.tenant.drop)
        self.addCleanup(self.other.drop)
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)

    def script(self, name, body):
        path = Path(self.temp.name, name)
        path.write_text(f"#!{sys.executable}\n{body}")
        path.chmod(path.stat().st_mode | stat.S_IXUSR)
        return path

    def connect_snippet(self):
        c = self.tenant.config
        # The credential reaches the client the way it reaches real dbt: through the environment.
        return (f"psycopg2.connect(host={c['host']!r}, port={c['port']}, user={c['user']!r}, "
                f"dbname={c['dbname']!r}, password=os.environ['DBT_ENV_SECRET_TENANT_PASSWORD'])")

    def build_env(self, **extra):
        env = {"PATH": f"{self.temp.name}:{os.environ['PATH']}", "HEALTH_DBT_PARSE_CACHE_DIR": ""}
        env.update(extra)
        return mock.patch.dict(os.environ, env)

    def test_stuck_dbt_is_escalated_and_only_its_run_is_reaped(self):
        self.script("dbt", f"""import os, signal
import psycopg2
signal.signal(signal.SIGINT, signal.SIG_IGN)
signal.signal(signal.SIGTERM, signal.SIG_IGN)
conn = {self.connect_snippet()}  # libpq takes application_name from PGOPTIONS
conn.cursor().execute("select pg_sleep(300)")
""")
        attempt = str(uuid.uuid4())
        application = worker.RUN_APPLICATION + attempt
        # Negative controls: same role under another run tag, and another tenant.
        same_role = self.tenant.connect(worker.RUN_APPLICATION + str(uuid.uuid4()))
        other_tenant = self.other.connect(application)
        self.addCleanup(same_role.close)
        self.addCleanup(other_tenant.close)
        real_reap, seen = worker.reap_backends, []

        def reap(*args, **kwargs):
            # SIGKILL does not stop a backend that is mid-query, so it must still be there.
            seen.append(self.tenant.count(application))
            return real_reap(*args, **kwargs)

        def interrupt_once_connected():
            wait_until(lambda: self.tenant.count(application) > 0)
            worker.STOP.set()

        worker.STOP.clear()
        threading.Thread(target=interrupt_once_connected, daemon=True).start()
        started = time.monotonic()
        try:
            with self.build_env(HEALTH_DBT_SIGINT_GRACE_SECONDS="1", HEALTH_DBT_SIGTERM_GRACE_SECONDS="1"):
                with mock.patch.object(worker, "reap_backends", reap):
                    with self.assertRaises(worker.WorkerError) as raised:
                        worker.build(self.tenant.config, "probe_schema", [], attempt)
        finally:
            worker.STOP.clear()
        self.assertEqual(str(raised.exception), "build_interrupted")
        self.assertGreaterEqual(time.monotonic() - started, 2)  # both graces were honoured
        self.assertEqual(seen, [1])
        self.assertEqual(self.tenant.count(application), 0)
        for kept in (same_role, other_tenant):  # untouched
            kept.cursor().execute("select 1")
        self.assertEqual(self.tenant.count(worker.RUN_APPLICATION), 1)
        self.assertEqual(self.other.count(application), 1)

    def test_leader_exits_while_child_holds_a_backend(self):
        marker = Path(self.temp.name, "child.pid")
        self.script("dbt", f"""import os, subprocess, sys, time
child = subprocess.Popen([sys.executable, "-c", '''
import os, signal
import psycopg2
signal.signal(signal.SIGINT, signal.SIG_IGN)
signal.signal(signal.SIGTERM, signal.SIG_IGN)
conn = {self.connect_snippet()}
open({str(marker)!r}, "w").write(str(os.getpid()))
conn.cursor().execute("select pg_sleep(300)")
'''])
while not os.path.exists({str(marker)!r}):
    time.sleep(0.05)
sys.exit(3)
""")
        attempt = str(uuid.uuid4())
        with self.build_env(HEALTH_DBT_SIGINT_GRACE_SECONDS="0.5", HEALTH_DBT_SIGTERM_GRACE_SECONDS="0.5"):
            with self.assertRaises(worker.WorkerError) as raised:
                worker.build(self.tenant.config, "probe_schema", [], attempt)
        self.assertEqual(str(raised.exception), "dbt_build")
        child = int(marker.read_text())
        with self.assertRaises(ProcessLookupError):
            os.kill(child, 0)
        self.assertEqual(self.tenant.count(worker.RUN_APPLICATION + attempt), 0)

    @needs_dbt
    def test_build_wires_timeouts_and_run_tag_into_the_dbt_connection(self):
        # Replace only the dbt executable: build() still writes the profile, the
        # environment and PGOPTIONS. The stand-in runs a probe macro with them.
        real, out = shutil.which("dbt"), Path(self.temp.name, "probe.txt")
        self.script("dbt", f"""import json, os, subprocess, sys
a = sys.argv[1:]
val = lambda flag: a[a.index(flag) + 1]
cmd = [{real!r}, "run-operation", "hdbt_session_probe"]
for flag in ("--profiles-dir", "--project-dir", "--target-path", "--log-path", "--vars"):
    cmd += [flag, val(flag)]
done = subprocess.run(cmd, capture_output=True, text=True)
open({str(out)!r}, "w").write(done.stdout + done.stderr)
if done.returncode:
    sys.exit(done.returncode)
os.makedirs(val("--target-path"), exist_ok=True)
names = ("hourly_metrics", "daily_metrics", "step_hour_state", "retained_metric_points")
results = [{{"unique_id": "model.p." + n, "status": "success"}} for n in names]
results.append({{"unique_id": "test.p.check", "status": "pass"}})
json.dump({{"results": results}}, open(val("--target-path") + "/run_results.json", "w"))
""")
        attempt = str(uuid.uuid4())
        keep = self.other.connect(worker.RUN_APPLICATION + attempt)  # another tenant's connection
        self.addCleanup(keep.close)
        with self.build_env():
            worker.build(self.tenant.config, "probe_schema", [], attempt)
        line = next(l for l in out.read_text().splitlines() if "HDBT_PROBE " in l)
        seen = json.loads(line.split("HDBT_PROBE ", 1)[1])
        self.assertEqual(seen["statement_timeout"], "20min")
        self.assertEqual(seen["lock_timeout"], "30s")
        self.assertEqual(seen["application_name"], worker.RUN_APPLICATION + attempt)
        self.assertEqual(seen["search_path"], "probe_schema,pg_catalog")
        keep.cursor().execute("select 1")

    @needs_dbt
    def test_slow_statement_is_cancelled_by_statement_timeout(self):
        profile = worker.dbt_profile(self.tenant.config, "probe_schema")
        Path(self.temp.name, "profiles.yml").write_text(
            json.dumps({"health_dbt_metrics_pilot": {"target": "tenant", "outputs": {"tenant": profile}}}))
        env = {k: os.environ[k] for k in ("PATH", "LANG", "TMPDIR") if k in os.environ}
        with mock.patch.dict(os.environ, {"HEALTH_DBT_STATEMENT_TIMEOUT": "1500ms"}):
            options = worker.dbt_session_options("probe_schema", worker.RUN_APPLICATION + "slow")
        env.update(HOME=self.temp.name, DBT_SEND_ANONYMOUS_USAGE_STATS="false", PGOPTIONS=options,
                   DBT_ENV_SECRET_TENANT_PASSWORD=self.tenant.password,
                   HEALTH_DBT_RUN_AFFECTED_DATES="[]", HEALTH_DBT_RUN_ATTEMPT=str(uuid.uuid4()))
        variables = dict(tenant_aggregate_worker=True, hdbt_decision_worker=False,
                         semantic_source_schema="probe_schema", verified_step_withdrawals=True)
        started = time.monotonic()
        done = subprocess.run(
            ["dbt", "run-operation", "hdbt_slow_probe", "--args", '{"seconds": 60}',
             "--profiles-dir", self.temp.name, "--project-dir", str(PROJECT),
             "--target-path", self.temp.name + "/target", "--log-path", self.temp.name + "/logs",
             "--vars", json.dumps(variables)],
            env=env, capture_output=True, text=True, timeout=300)
        self.assertNotEqual(done.returncode, 0)
        self.assertIn("statement timeout", done.stdout + done.stderr)
        self.assertLess(time.monotonic() - started, 50)
        self.assertEqual(self.tenant.count(worker.RUN_APPLICATION), 0)

    def proxy(self, trigger=None):
        proxy = SilentProxy(self.tenant.config["host"], self.tenant.config["port"], trigger=trigger)
        # Cleanups run last-in first-out: close the proxy, then let the abandoned calls
        # (now failing on a closed socket) release their keys before the next case.
        self.addCleanup(wait_until, lambda: not worker._inflight, 15)
        self.addCleanup(proxy.close)
        return proxy, dict(self.tenant.config, host="127.0.0.1", port=proxy.port)

    def silent(self):
        return self.proxy()[1]

    def test_reaper_is_abandoned_at_its_deadline_by_a_silent_peer(self):
        config = self.silent()
        started = time.monotonic()
        self.assertIsNone(worker.reap_backends(config, worker.RUN_APPLICATION + "x", time.monotonic() + 4))
        self.assertLess(time.monotonic() - started, 4.5)

    def test_status_write_is_abandoned_at_its_deadline_by_a_silent_peer(self):
        config = self.silent()
        started = time.monotonic()
        self.assertFalse(worker.write_status_by(config, "probe_schema", time.monotonic() + 3, worker.SURVIVED))
        self.assertLess(time.monotonic() - started, 3.5)

    def test_status_writer_reaches_a_real_database(self):
        schema = "hdbt_status_" + uuid.uuid4().hex[:12]
        with psycopg2.connect(**admin_config()) as conn, conn.cursor() as cur:
            cur.execute(f"create schema {schema} authorization {self.tenant.user}")
        conn.close()
        self.addCleanup(self.drop_schema, schema)
        conn = self.tenant.connect("setup")
        with conn, conn.cursor() as cur:
            cur.execute(f"create table {schema}.hdbt_state(singleton bool, shadow_enabled bool, "
                        "heartbeat_at timestamptz, last_status text)")
            cur.execute(f"insert into {schema}.hdbt_state values(true,true,null,'idle')")
        conn.close()
        self.assertTrue(worker.write_status_by(self.tenant.config, schema, time.monotonic() + 5, worker.SURVIVED))
        conn = self.tenant.connect("check")
        with conn, conn.cursor() as cur:
            cur.execute(f"select last_status from {schema}.hdbt_state")
            self.assertEqual(cur.fetchone()[0], worker.SURVIVED)
        conn.close()

    def status_table(self):
        schema = "hdbt_status_" + uuid.uuid4().hex[:12]
        conn = psycopg2.connect(**admin_config())
        with conn, conn.cursor() as cur:
            cur.execute(f"create schema {schema} authorization {self.tenant.user}")
        conn.close()
        self.addCleanup(self.drop_schema, schema)
        conn = self.tenant.connect("setup")
        with conn, conn.cursor() as cur:
            cur.execute(f"create table {schema}.hdbt_state(singleton bool, shadow_enabled bool, "
                        "heartbeat_at timestamptz, last_status text)")
            cur.execute(f"insert into {schema}.hdbt_state values(true,true,null,'idle')")
        conn.close()
        return schema

    def test_lost_status_reply_leaves_no_row_lock(self):
        schema = self.status_table()
        _, config = self.proxy(trigger=b"update hdbt_state")
        self.assertFalse(worker.write_status_by(config, schema, time.monotonic() + 3, worker.SURVIVED))
        conn = self.tenant.connect("publisher")
        self.addCleanup(conn.close)
        with conn, conn.cursor() as cur:
            cur.execute("set local lock_timeout = '1s'")
            cur.execute(f"select last_status from {schema}.hdbt_state for update")
            self.assertEqual(cur.fetchone()[0], worker.SURVIVED)  # committed, and not locked

    def test_consecutive_reaper_deadlines_keep_one_connection(self):
        proxy, config = self.proxy()
        application = worker.RUN_APPLICATION + str(uuid.uuid4())
        for _ in range(3):
            self.assertIsNone(worker.reap_backends(config, application, time.monotonic() + 3.1))
        self.assertEqual(proxy.accepted, 1)

    def drop_schema(self, schema):
        conn = psycopg2.connect(**admin_config())
        with conn, conn.cursor() as cur:
            cur.execute(f"drop schema if exists {schema} cascade")
        conn.close()

    def test_reaper_reports_unknown_when_database_is_unreachable(self):
        self.assertIsNone(worker.reap_backends(dict(self.tenant.config, port=1), "x", time.monotonic() + 3))

    def test_reaper_ignores_another_roles_backend_with_the_tag(self):
        # Another role's backend with this run's tag is never ours, so it is not matched.
        application = worker.RUN_APPLICATION + str(uuid.uuid4())
        keep = self.other.connect(application)
        self.addCleanup(keep.close)
        started = time.monotonic()
        self.assertEqual(worker.reap_backends(self.tenant.config, application, time.monotonic() + 6), 0)
        self.assertLess(time.monotonic() - started, 6)
        keep.cursor().execute("select 1")

    def test_exit_zero_with_receipt_and_lingering_backend_child_is_cleaned(self):
        marker = Path(self.temp.name, "child.pid")
        self.script("dbt", f"""import os, subprocess, sys, time
{receipt_snippet()}
subprocess.Popen([sys.executable, "-c", '''
import os, signal
import psycopg2
signal.signal(signal.SIGINT, signal.SIG_IGN)
signal.signal(signal.SIGTERM, signal.SIG_IGN)
conn = {self.connect_snippet()}
open({str(marker)!r}, "w").write(str(os.getpid()))
conn.cursor().execute("select pg_sleep(300)")
'''])
while not os.path.exists({str(marker)!r}):
    time.sleep(0.05)
""")
        attempt = str(uuid.uuid4())
        application = worker.RUN_APPLICATION + attempt
        with self.build_env(HEALTH_DBT_SIGINT_GRACE_SECONDS="0.5", HEALTH_DBT_SIGTERM_GRACE_SECONDS="0.5"):
            with self.assertRaises(worker.WorkerError) as raised:
                worker.build(self.tenant.config, "probe_schema", [], attempt)
        self.assertEqual(str(raised.exception), "dbt_build")
        wait_until(lambda: gone(int(marker.read_text())), timeout=5)
        self.assertEqual(self.tenant.count(application), 0)


if __name__ == "__main__":
    unittest.main()
