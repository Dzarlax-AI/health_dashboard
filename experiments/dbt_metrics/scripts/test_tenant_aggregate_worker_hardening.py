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


def wait_until(check, timeout=60):
    deadline = time.monotonic() + timeout
    while not check():
        if time.monotonic() > deadline:
            raise AssertionError("condition timed out")
        time.sleep(0.1)


class DebounceTest(unittest.TestCase):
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
        self.assertEqual(worker.next_delay("building", 0, debounce, idle), 1)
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
            self.assertEqual(worker.idle_poll_seconds(), 10.0)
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


class OnceTest(unittest.TestCase):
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


class MainTest(unittest.TestCase):
    def run_main(self, error):
        def fake_once(*args, **kwargs):
            worker.STOP.set()  # a SIGTERM arrived while the build was being stopped
            raise error

        saved = signal.getsignal(signal.SIGTERM), signal.getsignal(signal.SIGINT)
        out = io.StringIO()
        try:
            with mock.patch.dict(os.environ, {"HEALTH_DBT_WORKER_ENABLED": "true"}), mock.patch.object(
                worker, "once", fake_once
            ), mock.patch.object(worker, "configuration", return_value=("s", "t", {}, 1)), mock.patch.object(
                sys, "argv", ["worker"]
            ), contextlib.redirect_stdout(out):
                code = worker.main()
        finally:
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


class BuildCleanupTest(unittest.TestCase):
    CONFIG = {"user": "health_t_" + "0" * 32, "password": "p"}

    def build(self, **patches):
        with mock.patch.dict(os.environ, {"HEALTH_DBT_PARSE_CACHE_DIR": ""}):
            return worker.build(self.CONFIG, "s", [], str(uuid.uuid4()))

    def test_bad_or_oversized_graces_fail_before_dbt_starts(self):
        for env in ({"HEALTH_DBT_SIGINT_GRACE_SECONDS": "x"},
                    {"HEALTH_DBT_SIGINT_GRACE_SECONDS": "25", "HEALTH_DBT_SIGTERM_GRACE_SECONDS": "10"}):
            with mock.patch.dict(os.environ, env), mock.patch.object(worker.subprocess, "Popen") as popen:
                with self.assertRaises(worker.WorkerError) as raised:
                    self.build()
                self.assertEqual(str(raised.exception), "configuration")
                popen.assert_not_called()
        with mock.patch.dict(os.environ, {"HEALTH_DBT_SIGINT_GRACE_SECONDS": "20",
                                          "HEALTH_DBT_SIGTERM_GRACE_SECONDS": "10"}):
            self.assertEqual(worker.shutdown_graces(), (20.0, 10.0))

    def test_survivor_category_replaces_the_failure(self):
        proc = mock.Mock(pid=1, returncode=1)
        proc.poll.return_value = 1
        for clean, remaining in ((True, 2), (True, None), (False, 0)):
            with self.subTest(clean=clean, remaining=remaining), mock.patch.object(
                worker.subprocess, "Popen", return_value=proc
            ), mock.patch.object(worker, "stop_group", return_value=clean), mock.patch.object(
                worker, "reap_backends", return_value=remaining
            ):
                with self.assertRaises(worker.WorkerError) as raised:
                    self.build()
            self.assertEqual(str(raised.exception), worker.SURVIVED)
        with mock.patch.object(worker.subprocess, "Popen", return_value=proc), mock.patch.object(
            worker, "stop_group", return_value=True
        ), mock.patch.object(worker, "reap_backends", return_value=0):
            with self.assertRaises(worker.WorkerError) as raised:
                self.build()
        self.assertEqual(str(raised.exception), "dbt_build")

    def test_database_cleanup_runs_even_if_signalling_fails(self):
        proc = mock.Mock(pid=1, returncode=1)
        proc.poll.return_value = 1
        with mock.patch.object(worker.subprocess, "Popen", return_value=proc), mock.patch.object(
            worker, "stop_group", side_effect=OSError("boom")
        ), mock.patch.object(worker, "reap_backends", return_value=0) as reap:
            with self.assertRaises(OSError):
                self.build()
        reap.assert_called_once()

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


@needs_pg
class DatabaseTest(unittest.TestCase):
    def setUp(self):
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

    def test_reaper_reports_unknown_when_database_is_unreachable(self):
        self.assertIsNone(worker.reap_backends(dict(self.tenant.config, port=1), "x", patience=0.1))


if __name__ == "__main__":
    unittest.main()
