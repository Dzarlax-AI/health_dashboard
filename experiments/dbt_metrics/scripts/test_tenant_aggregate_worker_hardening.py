#!/usr/bin/env python3
"""Checks for the worker's dbt session timeouts, shutdown escalation and debounce.

Debounce arithmetic needs nothing. The other checks need a disposable
PostgreSQL named by HEALTH_WORKER_TEST_DSN (a role that may read pg_stat_activity
and terminate its own sessions) and are skipped without it; the dbt check also
needs `dbt` on PATH.
"""

import json
import os
from pathlib import Path
import shutil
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
PROJECT = Path(worker.PROJECT)


def pg_config():
    config = parse_dsn(DSN)
    config["port"] = int(config.get("port", "5432"))
    return config


def run_backends(prefix=worker.RUN_APPLICATION):
    with psycopg2.connect(**pg_config()) as conn, conn.cursor() as cur:
        cur.execute("select count(*) from pg_stat_activity where application_name like %s", (prefix + "%",))
        return cur.fetchone()[0]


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
        debounce = worker.Debounce(5, 30)
        # Five notifications 4 s apart (inside the 5 s window), then silence.
        marks = [1, 2, 3, 4, 5, 5, 5]
        self.assertEqual(self.poll(debounce, marks, step=4.0), [24.0])

    def test_steady_state_without_dirty_never_waits(self):
        debounce = worker.Debounce(5, 30)
        self.assertEqual(self.poll(debounce, [None] * 5), [0.0, 10.0, 20.0, 30.0, 40.0])

    def test_first_run_after_idle_waits_quiet_window_only(self):
        debounce = worker.Debounce(5, 30)
        runs = self.poll(debounce, [None, None, 7, 7, 7, 7, 7, 7, None], step=1.0)
        self.assertEqual(runs, [0.0, 1.0, 7.0, 8.0])  # pending seen at 2 s, runs after 5 s quiet

    def test_continuous_stream_runs_at_the_cap(self):
        debounce = worker.Debounce(5, 30)
        runs = self.poll(debounce, list(range(1, 100)), step=1.0)  # a new generation every second
        self.assertEqual(runs[0], 30.0)
        self.assertTrue(all(b - a == 31.0 for a, b in zip(runs, runs[1:])), runs)

    def test_disabled_and_cap_not_below_quiet(self):
        self.assertEqual(self.poll(worker.Debounce(0, 30), [1, 2, 3]), [0.0, 10.0, 20.0])
        self.assertEqual(worker.Debounce(30, 5).cap, 30)

    def test_environment_validation(self):
        with mock.patch.dict(os.environ, {"HEALTH_DBT_DEBOUNCE_QUIET_SECONDS": "abc"}):
            with self.assertRaises(worker.WorkerError):
                worker.debounce_from_environment()
        with mock.patch.dict(os.environ, {"HEALTH_DBT_STATEMENT_TIMEOUT": "0"}):
            with self.assertRaises(worker.WorkerError):
                worker.dbt_session_options("s", "a")

    def test_defaults_match_the_freshness_target(self):
        with mock.patch.dict(os.environ, clear=True):
            debounce = worker.debounce_from_environment()
        self.assertEqual((debounce.quiet, debounce.cap), (5.0, 30.0))

    def test_surviving_backend_becomes_the_failure_category(self):
        proc = mock.Mock(pid=1, returncode=1)
        proc.poll.return_value = 1
        for remaining in (2, None):
            with self.subTest(remaining=remaining), mock.patch.object(
                worker.subprocess, "Popen", return_value=proc
            ), mock.patch.object(worker, "reap_backends", return_value=remaining), mock.patch.dict(
                os.environ, {"HEALTH_DBT_PARSE_CACHE_DIR": ""}
            ):
                with self.assertRaises(worker.WorkerError) as raised:
                    worker.build({"user": "u", "password": "p"}, "s", [], str(uuid.uuid4()))
            self.assertEqual(str(raised.exception), "dbt_backend_survived")
        with mock.patch.object(worker.subprocess, "Popen", return_value=proc), mock.patch.object(
            worker, "reap_backends", return_value=0
        ), mock.patch.dict(os.environ, {"HEALTH_DBT_PARSE_CACHE_DIR": ""}):
            with self.assertRaises(worker.WorkerError) as raised:
                worker.build({"user": "u", "password": "p"}, "s", [], str(uuid.uuid4()))
        self.assertEqual(str(raised.exception), "dbt_build")

    @needs_pg
    def test_dirty_notifications_through_the_real_mark_query(self):
        with psycopg2.connect(**pg_config()) as conn, conn.cursor() as cur:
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
                    cur.execute("delete from hdbt_dirty")
                now += 1.0
            self.assertEqual(runs, 1)
            # Bootstrap (backfill pending) is never delayed.
            cur.execute("insert into hdbt_dirty values('2026-02-01',99); insert into hdbt_backfill values('x')")
            self.assertIsNone(worker.steady_dirty_mark(cur))


@needs_pg
class DbtSessionTest(unittest.TestCase):
    def dbt(self, *args, **extra):
        with tempfile.TemporaryDirectory() as temp:
            config = pg_config()
            profile = worker.dbt_profile(dict(config, password="x"), "probe_schema")
            Path(temp, "profiles.yml").write_text(
                json.dumps({"health_dbt_metrics_pilot": {"target": "tenant", "outputs": {"tenant": profile}}})
            )
            env = {k: os.environ[k] for k in ("PATH", "LANG", "TMPDIR") if k in os.environ}
            env.update(
                HOME=temp,
                DBT_SEND_ANONYMOUS_USAGE_STATS="false",
                DBT_ENV_SECRET_TENANT_PASSWORD=config.get("password", "x"),
                HEALTH_DBT_RUN_AFFECTED_DATES="[]",
                HEALTH_DBT_RUN_ATTEMPT=str(uuid.uuid4()),
                PGOPTIONS=worker.dbt_session_options("probe_schema", worker.RUN_APPLICATION + "probe"),
            )
            env.update(extra)
            variables = dict(tenant_aggregate_worker=True, hdbt_decision_worker=False,
                             semantic_source_schema="probe_schema", verified_step_withdrawals=True)
            return subprocess.run(
                ["dbt", "run-operation", *args, "--profiles-dir", temp, "--project-dir", str(PROJECT),
                 "--target-path", temp + "/target", "--log-path", temp + "/logs",
                 "--vars", json.dumps(variables)],
                env=env, capture_output=True, text=True, timeout=300,
            )

    @unittest.skipUnless(shutil.which("dbt"), "dbt required")
    def test_timeouts_apply_inside_the_dbt_connection(self):
        done = self.dbt("hdbt_session_probe")
        self.assertEqual(done.returncode, 0, done.stdout + done.stderr)
        line = next(l for l in done.stdout.splitlines() if "HDBT_PROBE " in l)
        seen = json.loads(line.split("HDBT_PROBE ", 1)[1])
        self.assertEqual(seen["statement_timeout"], "20min")
        self.assertEqual(seen["lock_timeout"], "30s")
        self.assertEqual(seen["application_name"], worker.RUN_APPLICATION + "probe")
        self.assertEqual(seen["search_path"], "probe_schema,pg_catalog")

    @unittest.skipUnless(shutil.which("dbt"), "dbt required")
    def test_slow_statement_is_cancelled_by_statement_timeout(self):
        started = time.monotonic()
        done = self.dbt("hdbt_slow_probe", "--args", '{"seconds": 60}', HEALTH_DBT_STATEMENT_TIMEOUT="1500ms",
                        PGOPTIONS=worker.dbt_session_options("probe_schema", worker.RUN_APPLICATION + "slow")
                        .replace("20min", "1500ms"))
        self.assertNotEqual(done.returncode, 0)
        self.assertIn("statement timeout", done.stdout + done.stderr)
        self.assertLess(time.monotonic() - started, 50)
        self.assertEqual(run_backends(), 0)


FAKE_DBT = """#!{python}
import signal, sys, time
import psycopg2
signal.signal(signal.SIGINT, signal.SIG_IGN)
signal.signal(signal.SIGTERM, signal.SIG_IGN)
conn = psycopg2.connect({dsn!r})  # libpq takes application_name from PGOPTIONS
conn.cursor().execute("select pg_sleep(300)")
"""


@needs_pg
class ShutdownEscalationTest(unittest.TestCase):
    def test_stuck_dbt_is_escalated_and_leaves_no_backend(self):
        with tempfile.TemporaryDirectory() as temp:
            fake = Path(temp, "dbt")
            fake.write_text(FAKE_DBT.format(python=sys.executable, dsn=DSN))
            fake.chmod(fake.stat().st_mode | stat.S_IXUSR)
            config = pg_config()
            attempt = str(uuid.uuid4())
            application = worker.RUN_APPLICATION + attempt
            real_reap, survivors = worker.reap_backends, []

            def reap(*args, **kwargs):
                # SIGKILL does not stop a backend that is mid-query, so the
                # run's backend must still be there when the reaper starts.
                survivors.append(run_backends(application))
                return real_reap(*args, **kwargs)

            def interrupt_once_connected():
                deadline = time.monotonic() + 60
                while run_backends(application) == 0 and time.monotonic() < deadline:
                    time.sleep(0.1)
                worker.STOP.set()

            env = {"PATH": f"{temp}:{os.environ['PATH']}", "HEALTH_DBT_SIGINT_GRACE_SECONDS": "1",
                   "HEALTH_DBT_SIGTERM_GRACE_SECONDS": "1", "HEALTH_DBT_PARSE_CACHE_DIR": ""}
            worker.STOP.clear()
            threading.Thread(target=interrupt_once_connected, daemon=True).start()
            started = time.monotonic()
            try:
                with mock.patch.dict(os.environ, env), mock.patch.object(worker, "reap_backends", reap):
                    with self.assertRaises(worker.WorkerError) as raised:
                        worker.build(dict(config, password="unused"), "probe_schema", [], attempt)
            finally:
                worker.STOP.clear()
            self.assertEqual(str(raised.exception), "build_interrupted")
            self.assertGreaterEqual(time.monotonic() - started, 2)  # both graces were honoured
            self.assertEqual(survivors, [1])
            self.assertEqual(run_backends(application), 0)

    def test_reaper_reports_unknown_when_database_is_unreachable(self):
        self.assertIsNone(worker.reap_backends(dict(pg_config(), port=1), "x", patience=0.1))


if __name__ == "__main__":
    unittest.main()
