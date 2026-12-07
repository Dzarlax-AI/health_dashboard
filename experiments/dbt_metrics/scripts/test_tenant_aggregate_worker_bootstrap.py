#!/usr/bin/env python3
"""Checks for the worker's bootstrap batches, replay caps, dbt threads and size-failure handling.

Pure cases need nothing. The database cases need a disposable PostgreSQL named by
HEALTH_WORKER_TEST_DSN (skipped without it), as test_tenant_aggregate_worker_hardening.py.
The oversized-batch scenario drives the real build() (a fake `dbt` that holds real
PostgreSQL sessions), the real cleanup and once() with its database steps replaced.
"""

import contextlib
import io
import json
import os
from pathlib import Path
import sys
import tempfile
import threading
import unittest
from unittest import mock
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parent))
import test_tenant_aggregate_worker_hardening as hard  # noqa: E402

worker = hard.worker
psycopg2 = hard.psycopg2
needs_pg = hard.needs_pg


def limits(**changes):
    values = dict(steady=4, replay=4, bootstrap=16, bootstrap_replay=16, floor=4, stale_shrink=2, threads=1)
    values.update(changes)
    return worker.Limits(**values)


class LimitsTest(hard.TestCase):
    def test_defaults_keep_the_steady_state_batches(self):
        with mock.patch.dict(os.environ, clear=True):
            current = worker.limits_from_environment()
        self.assertEqual((current.steady, current.replay), (16, 16))
        self.assertEqual((current.bootstrap, current.bootstrap_replay), (64, 128))
        self.assertEqual((current.floor, current.stale_shrink, current.threads), (4, 2, 1))

    def test_environment_overrides_and_validation(self):
        env = {"HEALTH_DBT_BATCH_DAYS": "8", "HEALTH_DBT_BOOTSTRAP_BATCH_DAYS": "100", "HEALTH_DBT_REPLAY_BATCH": "5",
               "HEALTH_DBT_BOOTSTRAP_REPLAY_BATCH": "200", "HEALTH_DBT_BOOTSTRAP_MIN_BATCH_DAYS": "10",
               "HEALTH_DBT_BOOTSTRAP_STALE_SHRINK": "3", "HEALTH_DBT_THREADS": "2"}
        with mock.patch.dict(os.environ, env, clear=True):
            current = worker.limits_from_environment()
        self.assertEqual((current.steady, current.bootstrap, current.replay, current.bootstrap_replay),
                         (8, 100, 5, 200))
        self.assertEqual((current.floor, current.stale_shrink, current.threads), (10, 3, 2))
        for name, value, category in (("HEALTH_DBT_BATCH_DAYS", "0", "batch_size"),
                                      ("HEALTH_DBT_BATCH_DAYS", "367", "batch_size"),
                                      ("HEALTH_DBT_BOOTSTRAP_BATCH_DAYS", "x", "configuration"),
                                      ("HEALTH_DBT_THREADS", "0", "configuration"),
                                      ("HEALTH_DBT_THREADS", "9", "configuration"),
                                      ("HEALTH_DBT_BOOTSTRAP_MIN_BATCH_DAYS", "65", "configuration")):
            with self.subTest(name=name, value=value), mock.patch.dict(os.environ, {name: value}, clear=True):
                with self.assertRaises(worker.WorkerError) as raised:
                    worker.limits_from_environment()
                self.assertEqual(str(raised.exception), category)

    def test_the_floor_follows_a_small_bootstrap_size(self):
        with mock.patch.dict(os.environ, {"HEALTH_DBT_BOOTSTRAP_BATCH_DAYS": "2"}, clear=True):
            self.assertEqual(worker.limits_from_environment().floor, 2)

    def test_dbt_profile_uses_the_configured_threads(self):
        with mock.patch.dict(os.environ, {"HEALTH_DBT_THREADS": "3"}):
            self.assertEqual(worker.dbt_profile({}, "s")["threads"], 3)
        with mock.patch.dict(os.environ, clear=True):
            self.assertEqual(worker.dbt_profile({}, "s")["threads"], 1)

    def test_no_sleep_between_polls_while_work_remains(self):
        debounce = worker.Debounce(5, 30)
        self.assertEqual(worker.next_delay("building", 0, debounce, 5.0), 0)
        self.assertEqual(worker.next_delay("stale", 0, debounce, 5.0), 1.0)
        self.assertEqual(worker.next_delay("idle", 0, debounce, 5.0), 5.0)
        self.assertEqual(worker.next_delay("building", 1, debounce, 5.0), 10)  # a failure still backs off


class PlannerTest(hard.TestCase):
    def shrink(self, planner, how, *args):
        with contextlib.redirect_stdout(io.StringIO()) as out:
            getattr(planner, how)(*args)
        return [json.loads(line) for line in out.getvalue().splitlines()]

    def test_repeated_stale_halves_down_to_the_floor_only(self):
        planner = worker.BootstrapPlanner(limits(bootstrap=64, floor=10))
        self.assertEqual(self.shrink(planner, "stale_attempt"), [])  # one stale is not repeated
        self.assertEqual(planner.size, 64)
        events = self.shrink(planner, "stale_attempt")
        self.assertEqual(events, [{"event": "bootstrap_batch_shrunk", "from": 64, "to": 32, "reason": "stale"}])
        sizes = []
        for _ in range(8):
            self.shrink(planner, "stale_attempt")
            sizes.append(planner.size)
        self.assertEqual(sizes, [32, 16, 16, 10, 10, 10, 10, 10])  # bounded below by the floor

    def test_a_published_batch_ends_the_stale_streak(self):
        planner = worker.BootstrapPlanner(limits())
        self.shrink(planner, "stale_attempt")
        planner.published()
        self.shrink(planner, "stale_attempt")
        self.assertEqual(planner.size, 16)

    def test_confirmed_size_failure_shrinks_at_once_and_reset_restores(self):
        planner = worker.BootstrapPlanner(limits())
        events = self.shrink(planner, "size_failure", "statement_timeout")
        self.assertEqual((planner.size, events[0]["reason"]), (8, "statement_timeout"))
        planner.reset()
        self.assertEqual(planner.size, 16)


class SizeFailureReasonTest(hard.TestCase):
    def reason(self, message, status="error"):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp, "run_results.json")
            path.write_text(json.dumps({"results": [{"unique_id": "model.p.daily_metrics", "status": status,
                                                       "message": message}]}))
            return worker.size_failure_reason(path)

    def test_only_size_errors_count(self):
        self.assertEqual(self.reason("Database Error in model x\n  canceling statement due to statement timeout"),
                         "statement_timeout")
        self.assertEqual(self.reason("Database Error\n  out of memory\n  DETAIL: Failed on request of size 8"),
                         "resources")
        self.assertEqual(self.reason("could not resize shared memory segment: No space left on device"), "resources")
        for message in ("canceling statement due to lock timeout", "permission denied for table x",
                        "connection to server was lost", "syntax error at or near", "", None):
            with self.subTest(message=message):
                self.assertIsNone(self.reason(message))
        self.assertIsNone(self.reason("canceling statement due to statement timeout", status="success"))

    def test_missing_or_broken_results_are_not_a_size_failure(self):
        self.assertIsNone(worker.size_failure_reason("/nonexistent/run_results.json"))
        with tempfile.TemporaryDirectory() as temp:
            Path(temp, "r.json").write_text("{")
            self.assertIsNone(worker.size_failure_reason(Path(temp, "r.json")))


class FakeCursor:
    """Answers the few statements capture() runs before it picks the date batch."""

    def __init__(self, backfill, dirty):
        self.backfill, self.dirty, self.selected, self.row = backfill, dirty, None, None

    def execute(self, sql, params=None):
        text = " ".join(sql.split())
        if text.startswith("select value::jsonb from settings"):
            self.row = ({"version": 1, "generation": 7},)
        elif "from hdbt_state where singleton" in text and "shadow_enabled,initialized" in text:
            self.row = (True, True, worker.FORMULA, 1, True, 7)
        elif text.startswith("select exists(select from hdbt_backfill), exists(select from hdbt_dirty)"):
            self.row = (self.backfill, self.dirty)
        elif text.startswith("select date from ("):
            self.selected = params
            self.row = None
        self.rows = []

    def fetchone(self):
        return self.row

    def fetchall(self):
        return []


class CaptureLimitTest(hard.TestCase):
    def capture(self, backfill, dirty, bootstrap):
        worker.cycle_reset()
        cur = FakeCursor(backfill, dirty)
        self.assertEqual(worker.capture(cur, 16, str(uuid.uuid4()), bootstrap), "idle")
        return cur.selected, dict(worker.CYCLE)

    def test_dirty_dates_keep_the_steady_batch(self):
        for backfill, dirty, bootstrap, expected, flagged in (
            (True, False, 64, 64, True),   # a bootstrap with nothing else waiting
            (True, True, 64, 16, False),   # dirty dates win and never wait behind a large batch
            (False, True, 64, 16, False),
            (True, False, None, 16, False),  # no planner: the old single limit
            (True, False, 8, 8, True),     # a shrunken bootstrap may go below the steady size
        ):
            with self.subTest(backfill=backfill, dirty=dirty, bootstrap=bootstrap):
                selected, cycle = self.capture(backfill, dirty, bootstrap)
                self.assertEqual(selected, (expected,) * 3)
                self.assertEqual(cycle.get("bootstrap_limit", False), flagged)
                self.assertEqual(cycle["batch_limit"], expected)
                self.assertEqual(cycle["backfill_pending"], backfill)


class ReplayCapTest(hard.TestCase):
    def test_a_failed_large_replay_returns_to_the_steady_cap(self):
        replay = worker.DecisionReplay()
        caps = []

        def fake(conn, config, schema, cap):
            caps.append(cap)
            if len(caps) == 1:
                raise RuntimeError("timeout")
            return "published"

        with mock.patch.object(worker, "replay_decisions", fake), contextlib.redirect_stdout(io.StringIO()) as out:
            self.assertEqual(replay.run(None, {}, "s", 4, 64), "decision_retry")
            self.assertGreater(replay.retry_after, 0)
            replay.retry_after = 0.0  # the 10 s cooldown has passed
            self.assertEqual(replay.run(None, {}, "s", 4, 64), "published")
        self.assertEqual(caps, [64, 4])
        self.assertIn("replay_cap_reset", out.getvalue())

    def test_without_a_catch_up_cap_the_steady_cap_is_used(self):
        caps = []
        with mock.patch.object(worker, "replay_decisions", lambda conn, config, schema, cap: caps.append(cap)):
            worker.DecisionReplay().run(None, {}, "s", 4)
            worker.DecisionReplay().run(None, {}, "s", 4, 4)  # not larger: steady
            worker.DecisionReplay().run(None, {}, "s", 4, 32)
        self.assertEqual(caps, [4, 4, 32])

    @needs_pg
    def test_catch_up_cap_only_without_dirty_dates(self):
        planner = worker.BootstrapPlanner(limits(bootstrap_replay=64))
        conn = psycopg2.connect(**hard.admin_config())
        self.addCleanup(conn.close)
        if True:
            cur = conn.cursor()
            cur.execute("create temp table hdbt_dirty(date text); create temp table hdbt_backfill(date text);"
                        " create temp table hdbt_decision_queue(blocked_reason text)")
            self.assertIsNone(worker.catch_up_replay_cap(conn, 4, None))
            self.assertIsNone(worker.catch_up_replay_cap(conn, 4, planner))  # nothing to catch up
            cur.execute("insert into hdbt_decision_queue values (null),(null),(null),(null)")
            self.assertIsNone(worker.catch_up_replay_cap(conn, 4, planner))  # backlog not deeper than the cap
            cur.execute("insert into hdbt_decision_queue values (null),('unsupported_formula')")
            self.assertEqual(worker.catch_up_replay_cap(conn, 4, planner), 64)  # deep backlog
            cur.execute("insert into hdbt_dirty values ('2026-01-01')")
            self.assertIsNone(worker.catch_up_replay_cap(conn, 4, planner))  # a dirty date keeps the small cap
            cur.execute("delete from hdbt_dirty; delete from hdbt_decision_queue; insert into hdbt_backfill values ('x')")
            self.assertEqual(worker.catch_up_replay_cap(conn, 4, planner), 64)  # bootstrap in progress
            self.assertIsNone(worker.catch_up_replay_cap(conn, 4, worker.BootstrapPlanner(limits(bootstrap_replay=4))))


def run_once(planner, publish, build, bootstrap_flag=True, config=None, decisions=None, catch_up=None):
    """once() with the database steps replaced; returns (status or error category, capture sizes)."""
    conn = mock.MagicMock()
    sizes = []

    def capture(cur, batch, attempt, bootstrap_batch=None):
        limit = bootstrap_batch if bootstrap_flag and bootstrap_batch else batch
        sizes.append(limit)
        worker.CYCLE.update(batch_limit=limit, backfill_pending=True)
        if bootstrap_flag and bootstrap_batch:
            worker.CYCLE["bootstrap_limit"] = True
        return 1, "epoch", [f"2026-01-{n % 28 + 1:02d}" for n in range(limit)]

    if decisions is None:
        decisions = mock.Mock()
        decisions.run.return_value = None
    real_connect = psycopg2.connect if psycopg2 else None

    def connect(*args, **kwargs):
        # Only the control connection is replaced; cleanup (reaper, status) keeps real ones.
        if kwargs.get("application_name") == "health-dbt-worker":
            return conn
        return real_connect(*args, **kwargs)

    patches = (
        mock.patch.object(worker.psycopg2, "connect", create=True, side_effect=connect),
        mock.patch.object(worker, "authorize"),
        mock.patch.object(worker, "capture", capture),
        mock.patch.object(worker, "build", build),
        mock.patch.object(worker, "publish", side_effect=publish),
        mock.patch.object(worker, "catch_up_replay_cap", return_value=catch_up),
        mock.patch.object(worker, "write_status_by"),
    )
    with contextlib.ExitStack() as stack, contextlib.redirect_stdout(io.StringIO()):
        for patch in patches:
            stack.enter_context(patch)
        try:
            return worker.once("s", "t", config or {}, 4, decisions, planner=planner), sizes
        except worker.WorkerError as error:
            return str(error), sizes


class OncePlannerTest(hard.TestCase):
    def test_repeated_stale_publications_shrink_a_bootstrap_batch(self):
        planner = worker.BootstrapPlanner(limits())
        outcomes = iter(["stale", "stale", "building", "stale", "building"])
        results = [run_once(planner, lambda *a: next(outcomes), mock.Mock())[0] for _ in range(5)]
        self.assertEqual(results, ["stale", "stale", "building", "stale", "building"])
        self.assertEqual(planner.size, 8)  # two stale in a row halve it once; the later lone stale does not

    def test_steady_batches_never_feed_the_planner(self):
        planner = worker.BootstrapPlanner(limits())
        for _ in range(4):
            run_once(planner, lambda *a: "stale", mock.Mock(), bootstrap_flag=False)
        self.assertEqual(planner.size, 16)
        error = worker.WorkerError("build_interrupted")
        error.size_failure = "build_deadline"
        run_once(planner, lambda *a: "building", mock.Mock(side_effect=error), bootstrap_flag=False)
        self.assertEqual(planner.size, 16)

    def test_only_a_tagged_failure_shrinks(self):
        planner = worker.BootstrapPlanner(limits())
        for error in (worker.WorkerError("dbt_build"), worker.WorkerError("tenant_acl"),
                      worker.WorkerError("incomplete_batch"), worker.WorkerError(worker.SURVIVED)):
            self.assertEqual(run_once(planner, lambda *a: "building", mock.Mock(side_effect=error))[0], str(error))
        self.assertEqual(planner.size, 16)
        tagged = worker.WorkerError("dbt_build")
        tagged.size_failure = "statement_timeout"
        self.assertEqual(run_once(planner, lambda *a: "building", mock.Mock(side_effect=tagged))[0], "dbt_build")
        self.assertEqual(planner.size, 8)
        # Unverified cleanup replaces the tagged error with SURVIVED (a fresh error without the tag).
        survived = worker.WorkerError(worker.SURVIVED)
        survived.deadline, survived.detail = 0, {}
        run_once(planner, lambda *a: "building", mock.Mock(side_effect=survived))
        self.assertEqual(planner.size, 8)

    def test_replay_uses_its_own_caps_not_the_aggregate_batch(self):
        planner = worker.BootstrapPlanner(limits(replay=3))
        decisions = mock.Mock()
        decisions.run.return_value = None
        run_once(planner, lambda *a: "building", mock.Mock(), decisions=decisions, catch_up=99)
        self.assertEqual(decisions.run.call_args.args[3:], (3, 99))  # steady replay cap, catch-up cap
        decisions.reset_mock()
        run_once(planner, lambda *a: "building", mock.Mock(), decisions=decisions, catch_up=None)
        self.assertEqual(decisions.run.call_args.args[3:], (3, None))

    def test_a_drained_inventory_resets_the_size(self):
        planner = worker.BootstrapPlanner(limits())
        planner.size = 4

        def capture(cur, batch, attempt, bootstrap_batch=None):
            worker.CYCLE["backfill_pending"] = False
            return "idle"

        decisions = mock.Mock()
        decisions.run.return_value = None
        with mock.patch.object(worker.psycopg2, "connect", create=True), mock.patch.object(worker, "authorize"), \
                mock.patch.object(worker, "capture", capture), mock.patch.object(worker, "catch_up_replay_cap",
                                                                                 return_value=None):
            self.assertEqual(worker.once("s", "t", {}, 4, decisions, planner=planner), "idle")
        self.assertEqual(planner.size, 16)


@needs_pg
class OversizedBatchTest(hard.TestCase):
    """A fake dbt that holds several real PostgreSQL sessions, as dbt threads would."""

    SESSIONS = 3

    def setUp(self):
        super().setUp()
        self.tenant = hard.Tenant()
        self.addCleanup(self.tenant.drop)
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)

    def script(self, name, body):
        path = Path(self.temp.name, name)
        path.write_text(f"#!{sys.executable}\n{body}")
        path.chmod(path.stat().st_mode | hard.stat.S_IXUSR)
        return path

    def connect_snippet(self):
        c = self.tenant.config
        return (f"psycopg2.connect(host={c['host']!r}, port={c['port']}, user={c['user']!r}, "
                f"dbname={c['dbname']!r}, password=os.environ['DBT_ENV_SECRET_TENANT_PASSWORD'])")

    def build_env(self, **extra):
        env = {"PATH": f"{self.temp.name}:{os.environ['PATH']}", "HEALTH_DBT_PARSE_CACHE_DIR": ""}
        env.update(extra)
        return mock.patch.dict(os.environ, env)

    def fake_dbt(self, hang_above):
        self.script("dbt", f"""import json, os, sys, threading, time
import psycopg2
{hard.receipt_snippet()}
dates = json.loads(os.environ["HEALTH_DBT_RUN_AFFECTED_DATES"])
conns = [{self.connect_snippet()} for _ in range({self.SESSIONS})]  # libpq takes application_name from PGOPTIONS
if len(dates) > {hang_above}:
    for conn in conns:
        threading.Thread(target=lambda c=conn: c.cursor().execute("select pg_sleep(300)"), daemon=True).start()
    time.sleep(300)
for conn in conns:
    conn.cursor().execute("select 1")
""")

    def env(self):
        return self.build_env(HEALTH_DBT_SIGINT_GRACE_SECONDS="1", HEALTH_DBT_SIGTERM_GRACE_SECONDS="1")

    def drive(self, planner, rounds, deadline=2):
        outcomes, sessions = [], []
        worker.STOP.clear()
        with self.env(), mock.patch.object(worker, "BUILD_DEADLINE_SECONDS", deadline):
            for _ in range(rounds):
                result, sizes = run_once(planner, lambda *a: "building", worker.build, config=self.tenant.config)
                outcomes.append((result, sizes[-1]))
                # Before the next capture every dbt session of the failed run must be gone.
                sessions.append(self.tenant.count(worker.RUN_APPLICATION))
        return outcomes, sessions

    def test_oversized_batch_times_out_is_drained_and_bootstrap_completes_smaller(self):
        self.fake_dbt(hang_above=8)
        planner = worker.BootstrapPlanner(limits(bootstrap=16, floor=4))
        outcomes, sessions = self.drive(planner, 3)
        # 16 dates: deadline, cleaned up, shrunk. 8 dates: builds and publishes, twice.
        self.assertEqual(outcomes, [("build_interrupted", 16), ("building", 8), ("building", 8)])
        self.assertEqual(sessions, [0, 0, 0])
        self.assertEqual(planner.size, 8)

    def test_unverified_cleanup_does_not_shrink(self):
        self.fake_dbt(hang_above=8)
        planner = worker.BootstrapPlanner(limits(bootstrap=16, floor=4))
        with mock.patch.object(worker, "reap_backends", return_value=2):
            outcomes, _ = self.drive(planner, 1)
        self.assertEqual(outcomes, [(worker.SURVIVED, 16)])
        self.assertEqual(planner.size, 16)
        # Release the leftover sessions of the unverified run.
        with hard.psycopg2.connect(**self.tenant.admin) as conn, conn.cursor() as cur:
            cur.execute("select pg_terminate_backend(pid) from pg_stat_activity where usename=%s", (self.tenant.user,))

    def test_statement_timeout_in_dbt_results_shrinks_but_lock_timeout_does_not(self):
        for message, expected in (("canceling statement due to statement timeout", 8),
                                  ("canceling statement due to lock timeout", 16)):
            with self.subTest(message=message):
                self.script("dbt", f"""import json, os, sys
a = sys.argv[1:]
target = a[a.index("--target-path") + 1]
os.makedirs(target, exist_ok=True)
json.dump({{"results": [{{"unique_id": "model.p.hourly_metrics", "status": "error", "message": {message!r}}}]}},
          open(target + "/run_results.json", "w"))
sys.exit(1)
""")
                planner = worker.BootstrapPlanner(limits(bootstrap=16, floor=4))
                outcomes, sessions = self.drive(planner, 1)
                self.assertEqual(outcomes, [("dbt_build", 16)])
                self.assertEqual(planner.size, expected)

    def test_stop_drains_every_session_before_the_next_capture(self):
        self.fake_dbt(hang_above=0)
        application = worker.RUN_APPLICATION
        seen = []

        def stop_once_connected():
            hard.wait_until(lambda: self.tenant.count(application) >= self.SESSIONS)
            seen.append(self.tenant.count(application))
            worker.STOP.set()

        worker.STOP.clear()
        threading.Thread(target=stop_once_connected, daemon=True).start()
        planner = worker.BootstrapPlanner(limits())
        try:
            with self.env(), mock.patch.object(worker, "BUILD_DEADLINE_SECONDS", 60):
                result, _ = run_once(planner, lambda *a: "building", worker.build,
                                                       config=self.tenant.config)
        finally:
            worker.STOP.clear()
        self.assertEqual(seen, [self.SESSIONS])  # all sessions were open at the stop
        self.assertEqual(result, "build_interrupted")
        self.assertEqual(self.tenant.count(application), 0)
        self.assertEqual(planner.size, 16)  # a stop is not a size failure


if __name__ == "__main__":
    unittest.main()
