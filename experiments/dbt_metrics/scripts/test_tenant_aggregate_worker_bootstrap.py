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
needs_psycopg2 = unittest.skipIf(psycopg2 is None, "psycopg2 is not installed")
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
        self.assertEqual((current.bootstrap, current.bootstrap_replay), (64, 256))
        self.assertEqual((current.floor, current.stale_shrink, current.threads), (4, 2, 1))
        self.assertEqual((current.replay_budget, current.dirty_flood), (30, 64))

    def test_environment_overrides_and_validation(self):
        env = {"HEALTH_DBT_BATCH_DAYS": "8", "HEALTH_DBT_BOOTSTRAP_BATCH_DAYS": "100", "HEALTH_DBT_REPLAY_BATCH": "5",
               "HEALTH_DBT_BOOTSTRAP_REPLAY_BATCH": "200", "HEALTH_DBT_BOOTSTRAP_MIN_BATCH_DAYS": "10",
               "HEALTH_DBT_BOOTSTRAP_STALE_SHRINK": "3", "HEALTH_DBT_THREADS": "2",
               "HEALTH_DBT_REPLAY_BUDGET_SECONDS": "90", "HEALTH_DBT_DIRTY_FLOOD_DAYS": "200"}
        with mock.patch.dict(os.environ, env, clear=True):
            current = worker.limits_from_environment()
        self.assertEqual((current.steady, current.bootstrap, current.replay, current.bootstrap_replay),
                         (8, 100, 5, 200))
        self.assertEqual((current.floor, current.stale_shrink, current.threads), (10, 3, 2))
        self.assertEqual((current.replay_budget, current.dirty_flood), (90, 200))
        # The largest replay build is never below the steady one (the rehearsal sets it to 1).
        with mock.patch.dict(os.environ, {"HEALTH_DBT_BOOTSTRAP_REPLAY_BATCH": "1"}, clear=True):
            self.assertEqual(worker.limits_from_environment().bootstrap_replay, 16)
        # Receipts per replay build may exceed a year of dates.
        with mock.patch.dict(os.environ, {"HEALTH_DBT_BOOTSTRAP_REPLAY_BATCH": "1024"}, clear=True):
            self.assertEqual(worker.limits_from_environment().bootstrap_replay, 1024)
        for name, value, category in (("HEALTH_DBT_BATCH_DAYS", "0", "batch_size"),
                                      ("HEALTH_DBT_BATCH_DAYS", "367", "batch_size"),
                                      ("HEALTH_DBT_BOOTSTRAP_BATCH_DAYS", "x", "configuration"),
                                      ("HEALTH_DBT_THREADS", "0", "configuration"),
                                      ("HEALTH_DBT_THREADS", "9", "configuration"),
                                      ("HEALTH_DBT_REPLAY_BUDGET_SECONDS", "0", "configuration"),
                                      ("HEALTH_DBT_REPLAY_BUDGET_SECONDS", "601", "configuration"),
                                      ("HEALTH_DBT_REPLAY_BUDGET_SECONDS", "1.5", "configuration"),
                                      ("HEALTH_DBT_DIRTY_FLOOD_DAYS", "0", "configuration"),
                                      ("HEALTH_DBT_BOOTSTRAP_REPLAY_BATCH", "4097", "configuration"),
                                      ("HEALTH_DBT_BOOTSTRAP_MIN_BATCH_DAYS", "65", "configuration")):
            with self.subTest(name=name, value=value), mock.patch.dict(os.environ, {name: value}, clear=True):
                with self.assertRaises(worker.WorkerError) as raised:
                    worker.limits_from_environment()
                self.assertEqual(str(raised.exception), category)

    def test_the_floor_follows_a_small_bootstrap_size(self):
        with mock.patch.dict(os.environ, {"HEALTH_DBT_BOOTSTRAP_BATCH_DAYS": "2"}, clear=True):
            self.assertEqual(worker.limits_from_environment().floor, 2)
        # Compose passes an unset floor as an empty value: the default still applies.
        with mock.patch.dict(os.environ, {"HEALTH_DBT_BOOTSTRAP_BATCH_DAYS": "2",
                                          "HEALTH_DBT_BOOTSTRAP_MIN_BATCH_DAYS": ""}, clear=True):
            self.assertEqual(worker.limits_from_environment().floor, 2)

    def test_empty_values_mean_unset(self):
        names = ("HEALTH_DBT_BATCH_DAYS", "HEALTH_DBT_BOOTSTRAP_BATCH_DAYS", "HEALTH_DBT_BOOTSTRAP_MIN_BATCH_DAYS",
                 "HEALTH_DBT_BOOTSTRAP_STALE_SHRINK", "HEALTH_DBT_REPLAY_BATCH", "HEALTH_DBT_BOOTSTRAP_REPLAY_BATCH",
                 "HEALTH_DBT_THREADS", "HEALTH_DBT_REPLAY_BUDGET_SECONDS", "HEALTH_DBT_DIRTY_FLOOD_DAYS")
        with mock.patch.dict(os.environ, dict.fromkeys(names, ""), clear=True):
            current = worker.limits_from_environment()
        self.assertEqual((current.steady, current.replay, current.bootstrap, current.bootstrap_replay),
                         (16, 16, 64, 256))
        self.assertEqual((current.replay_budget, current.dirty_flood), (30, 64))
        self.assertEqual((current.floor, current.stale_shrink, current.threads), (4, 2, 1))

    def test_compose_leaves_the_new_limits_to_the_worker(self):
        # An explicit Compose default would override the worker's own (the floor follows
        # the bootstrap size), so an unset variable must reach the worker empty.
        compose = (Path(__file__).resolve().parents[3] / "compose.dbt-worker.yml").read_text()
        for name in ("HEALTH_DBT_BOOTSTRAP_BATCH_DAYS", "HEALTH_DBT_BOOTSTRAP_MIN_BATCH_DAYS",
                     "HEALTH_DBT_BOOTSTRAP_STALE_SHRINK", "HEALTH_DBT_REPLAY_BATCH",
                     "HEALTH_DBT_BOOTSTRAP_REPLAY_BATCH", "HEALTH_DBT_THREADS", "HEALTH_DBT_REPLAY_BUDGET_SECONDS",
                     "HEALTH_DBT_DIRTY_FLOOD_DAYS"):
            with self.subTest(name=name):
                self.assertIn(f"{name}: ${{{name}:-}}\n", compose)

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


def pg_error(base, code, message):
    """A psycopg2 error as the server reports it (pgcode and pgerror are read-only on real ones)."""
    cls = type("Fake" + base.__name__, (base,), {"pgcode": code, "pgerror": f"ERROR:  {message}\n"})
    return cls(message)


@needs_psycopg2
class DatabaseSizeFailureTest(hard.TestCase):
    def test_only_confirmed_resource_errors_count(self):
        errors = psycopg2.errors
        cases = (
            (pg_error(errors.QueryCanceled, "57014", "canceling statement due to statement timeout"),
             "statement_timeout"),
            (pg_error(errors.OutOfMemory, "53200", "out of memory"), "resources"),
            (pg_error(errors.DiskFull, "53100", "could not resize shared memory segment: No space left on device"),
             "resources"),
            (pg_error(errors.InsufficientResources, "53000", "insufficient resources"), "resources"),
            (pg_error(errors.ConfigurationLimitExceeded, "53400", "temporary file size exceeds temp_file_limit (1kB)"),
             "resources"),
            (pg_error(errors.ConfigurationLimitExceeded, "53400", "too many range table entries"), None),
            (pg_error(errors.QueryCanceled, "57014", "canceling statement due to user request"), None),
            (pg_error(errors.LockNotAvailable, "55P03", "canceling statement due to lock timeout"), None),
            (pg_error(errors.UndefinedTable, "42P01", 'relation "x" does not exist'), None),
            (psycopg2.OperationalError("server closed the connection unexpectedly"), None),
            (worker.WorkerError("canceling statement due to statement timeout"), None),
        )
        for error, expected in cases:
            with self.subTest(error=str(error)):
                self.assertEqual(worker.database_size_failure(error), expected)

    def test_a_stop_is_never_a_size_failure(self):
        self.addCleanup(worker.STOP.clear)
        worker.STOP.set()
        error = pg_error(psycopg2.errors.QueryCanceled, "57014", "canceling statement due to statement timeout")
        self.assertIsNone(worker.database_size_failure(error))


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
        # dirty: a bool (one dirty date or none) or the number of dirty dates
        self.backfill, self.dirty, self.selected, self.row = backfill, int(dirty), None, None
        self.depth_limit = None

    def execute(self, sql, params=None):
        text = " ".join(sql.split())
        if text.startswith("select value::jsonb from settings"):
            self.row = ({"version": 1, "generation": 7},)
        elif "from hdbt_state where singleton" in text and "shadow_enabled,initialized" in text:
            self.row = (True, True, worker.FORMULA, 1, True, 7)
        elif text.startswith("select exists(select from hdbt_backfill), (select count(*) from"):
            self.depth_limit = params[0]
            self.row = (self.backfill, min(self.dirty, params[0]))
        elif text.startswith("select date from ("):
            self.selected = params
            self.row = None
        self.rows = []

    def fetchone(self):
        return self.row

    def fetchall(self):
        return []


class CaptureLimitTest(hard.TestCase):
    def capture(self, backfill, dirty, bootstrap, flood=None):
        worker.cycle_reset()
        cur = FakeCursor(backfill, dirty)
        self.assertEqual(worker.capture(cur, 16, str(uuid.uuid4()), bootstrap, flood), "idle")
        return cur.selected, dict(worker.CYCLE)

    def test_a_dirty_flood_takes_the_bootstrap_size_and_a_sync_keeps_the_steady_batch(self):
        for backfill, dirty, bootstrap, expected, flagged, flood in (
            (False, 3, 64, 16, False, False),     # a normal sync
            (True, 3, 64, 16, False, False),      # a sync during a bootstrap still wins with the small batch
            (False, 64, 64, 16, False, False),    # at the threshold: not yet a flood
            (False, 65, 64, 64, True, True),      # an import or a dedup: more than 64 dirty dates
            (True, 500, 64, 64, True, True),
            (False, 500, 16, 16, True, True),     # shrunk to the steady size: still planner-sized, so it can shrink on
            (False, 500, 8, 8, True, True),       # a shrunk planner keeps a flood below the steady batch
            (False, 500, None, 16, False, True),  # no planner: the old single limit
        ):
            with self.subTest(backfill=backfill, dirty=dirty, bootstrap=bootstrap):
                selected, cycle = self.capture(backfill, dirty, bootstrap, flood=64)
                # Only the size changes: the same query takes dirty dates first, then backfill.
                self.assertEqual(selected, (expected,) * 3)
                self.assertEqual(cycle.get("bootstrap_limit", False), flagged)
                self.assertEqual(cycle["batch_limit"], expected)
                self.assertEqual(cycle["dirty_flood"], flood)
        # The depth query stops counting just past the threshold.
        cur = FakeCursor(False, 10_000)
        worker.capture(cur, 16, str(uuid.uuid4()), 64, 64)
        self.assertEqual(cur.depth_limit, 65)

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
    """The replay caps of a poll; test_tenant_aggregate_worker_replay.py covers the loop."""

    def test_without_limits_one_steady_build(self):
        caps = []
        with mock.patch.object(worker, "replay_decisions", lambda conn, config, schema, cap: caps.append(cap)), \
                mock.patch.object(worker, "replay_probe") as probe:
            worker.DecisionReplay().run(None, {}, "s", 4)
        self.assertEqual(caps, [4])
        probe.assert_not_called()

    @needs_pg
    def test_probe_reads_dirty_backfill_and_a_bounded_backlog(self):
        conn = psycopg2.connect(**hard.admin_config())
        self.addCleanup(conn.close)
        cur = conn.cursor()
        cur.execute("create temp table hdbt_dirty(date text); create temp table hdbt_backfill(date text);"
                    " create temp table hdbt_decision_queue(blocked_reason text)")
        conn.commit()
        self.assertEqual(worker.replay_probe(conn, 4), (False, False, 0))
        cur.execute("insert into hdbt_decision_queue select null from generate_series(1,10)"
                    " union all select 'unsupported_formula'")
        conn.commit()
        self.assertEqual(worker.replay_probe(conn, 4), (False, False, 5))  # counts stop at ceiling+1
        self.assertEqual(worker.replay_probe(conn, 64), (False, False, 10))  # blocked receipts never count
        cur.execute("insert into hdbt_dirty values ('2026-01-01'); insert into hdbt_backfill values ('x')")
        conn.commit()
        self.assertEqual(worker.replay_probe(conn, 64), (True, True, 10))


def run_once(planner, publish, build, bootstrap_flag=True, config=None, decisions=None,
             control=None, staging=None):
    """once() with the database steps replaced; returns (status or error category, capture sizes).

    `control` makes the control connection (default: a mock). `staging(cur, limit)` runs
    after the fake capture has chosen its limit, where the real one stages the batch."""
    sizes = []

    def capture(cur, batch, attempt, bootstrap_batch=None, flood=None):
        limit = bootstrap_batch if bootstrap_flag and bootstrap_batch else batch
        sizes.append(limit)
        worker.CYCLE.update(batch_limit=limit, backfill_pending=True)
        if bootstrap_flag and bootstrap_batch:
            worker.CYCLE["bootstrap_limit"] = True
        if staging is not None:
            staging(cur, limit)
        return 1, "epoch", [f"2026-01-{n % 28 + 1:02d}" for n in range(limit)]

    if decisions is None:
        decisions = mock.Mock()
        decisions.run.return_value = None
    real_connect = psycopg2.connect if psycopg2 else None

    def connect(*args, **kwargs):
        # Only the control connection is replaced; cleanup (reaper, status) keeps real ones.
        if kwargs.get("application_name") == "health-dbt-worker":
            return control() if control else mock.MagicMock()
        return real_connect(*args, **kwargs)

    patches = (
        mock.patch.object(worker.psycopg2, "connect", create=True, side_effect=connect),
        mock.patch.object(worker, "authorize"),
        mock.patch.object(worker, "capture", capture),
        mock.patch.object(worker, "build", build),
        mock.patch.object(worker, "publish", side_effect=publish),
        mock.patch.object(worker, "write_status_by"),
    )
    with contextlib.ExitStack() as stack, contextlib.redirect_stdout(io.StringIO()):
        for patch in patches:
            stack.enter_context(patch)
        try:
            return worker.once("s", "t", config or {}, 4, decisions, planner=planner), sizes
        except worker.WorkerError as error:
            return str(error), sizes
        except psycopg2.Error:
            return "database_error", sizes


class OncePlannerTest(hard.TestCase):
    def test_repeated_stale_publications_shrink_a_bootstrap_batch(self):
        planner = worker.BootstrapPlanner(limits())
        outcomes = iter(["stale", "stale", "building", "stale", "building"])
        results = [run_once(planner, lambda *a: next(outcomes), mock.Mock())[0] for _ in range(5)]
        self.assertEqual(results, ["stale", "stale", "building", "stale", "building"])
        self.assertEqual(planner.size, 8)  # two stale in a row halve it once; the later lone stale does not

    def test_a_published_dirty_batch_ends_the_stale_streak(self):
        planner = worker.BootstrapPlanner(limits())
        for flag, outcome in ((True, "stale"), (False, "building"), (True, "stale")):
            self.assertEqual(run_once(planner, lambda *a, o=outcome: o, mock.Mock(), bootstrap_flag=flag)[0], outcome)
        self.assertEqual(planner.size, 16)  # bootstrap stale, dirty published, bootstrap stale: no streak
        run_once(planner, lambda *a: "stale", mock.Mock())
        self.assertEqual(planner.size, 8)  # the second bootstrap stale in a row shrinks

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
        run_once(planner, lambda *a: "building", mock.Mock(), decisions=decisions)
        self.assertEqual(decisions.run.call_args.args[3:], (3, planner.limits))  # steady replay cap, its limits

    def test_a_drained_inventory_resets_the_size(self):
        planner = worker.BootstrapPlanner(limits())
        planner.size = 4

        flood = [True]

        def capture(cur, batch, attempt, bootstrap_batch=None, flood_days=None):
            worker.CYCLE["backfill_pending"] = False
            worker.CYCLE["dirty_flood"] = flood[0]
            return "idle"

        decisions = mock.Mock()
        decisions.run.return_value = None
        with mock.patch.object(worker.psycopg2, "connect", create=True), mock.patch.object(worker, "authorize"), \
                mock.patch.object(worker, "capture", capture):
            # A dirty flood keeps the shrunk size: its batches are planner-sized too.
            self.assertEqual(worker.once("s", "t", {}, 4, decisions, planner=planner), "idle")
            self.assertEqual(planner.size, 4)
            flood[0] = False
            self.assertEqual(worker.once("s", "t", {}, 4, decisions, planner=planner), "idle")
        self.assertEqual(planner.size, 16)


class ShutdownDuringReplayProbeTest(hard.TestCase):
    """A stop that lands while the catch-up probe runs starts no replay transaction."""

    def once_idle(self, conn, probe=None):
        calls = []
        decisions = worker.DecisionReplay()

        def capture(cur, batch, attempt, bootstrap_batch=None, flood=None):
            worker.CYCLE["backfill_pending"] = True
            return "idle"

        patches = [mock.patch.object(worker.psycopg2, "connect", create=True, return_value=conn),
                   mock.patch.object(worker, "authorize"), mock.patch.object(worker, "capture", capture),
                   mock.patch.object(worker, "replay_decisions", lambda *a: calls.append(a))]
        if probe is not None:
            patches.append(mock.patch.object(worker, "replay_probe", probe))
        self.addCleanup(worker.STOP.clear)
        with contextlib.ExitStack() as stack:
            for patch in patches:
                stack.enter_context(patch)
            try:
                result = worker.once("s", "t", {}, 4, decisions, planner=worker.BootstrapPlanner(
                    limits(bootstrap_replay=64)))
            except psycopg2.Error as error:
                result = error
        return result, calls

    @needs_psycopg2
    def test_cancelled_probe_propagates_and_replays_nothing(self):
        conn = mock.MagicMock()
        cursor = conn.cursor.return_value.__enter__.return_value

        def execute(sql, params=None):
            if "hdbt_dirty" in sql:  # the probe's first query: the shutdown cancel lands here
                worker.STOP.set()
                raise pg_error(psycopg2.errors.QueryCanceled, "57014", "canceling statement due to user request")
            cursor.fetchone.return_value = (True,)

        cursor.execute.side_effect = execute
        result, calls = self.once_idle(conn)
        self.assertIsInstance(result, psycopg2.errors.QueryCanceled)
        self.assertEqual(calls, [])

    @needs_psycopg2
    def test_a_probe_error_without_a_stop_still_uses_the_steady_cap(self):
        conn = mock.MagicMock()
        cursor = conn.cursor.return_value.__enter__.return_value
        cursor.execute.side_effect = pg_error(psycopg2.errors.UndefinedTable, "42P01", "missing")
        self.assertIsNone(worker.replay_probe(conn, 64))
        caps = []
        with mock.patch.object(worker, "replay_decisions", lambda conn, config, schema, cap: caps.append(cap)):
            worker.DecisionReplay().run(conn, {}, "s", 4, limits(bootstrap_replay=64))
        self.assertEqual(caps, [4])

    def test_stop_between_probe_and_replay(self):
        def probe(conn, ceiling):
            worker.STOP.set()
            return (False, False, 64)

        result, calls = self.once_idle(mock.MagicMock(), probe)
        self.assertEqual((result, calls), ("stopped", []))

    @needs_pg
    @needs_psycopg2
    def test_real_cancel_during_the_probe(self):
        conn = psycopg2.connect(**hard.admin_config())
        self.addCleanup(conn.close)
        with conn, conn.cursor() as cur:
            # The probe's first query sleeps until the cancel arrives.
            cur.execute("create temp table hdbt_backfill(date text); create temp table hdbt_decision_queue"
                        "(blocked_reason text); create temp view hdbt_dirty as select 'x'::text as date"
                        " where pg_sleep(30)::text is not null")
            pid = conn.get_backend_pid()
        admin = psycopg2.connect(**hard.admin_config())
        self.addCleanup(admin.close)
        admin.autocommit = True

        def cancel_when_sleeping():
            with admin.cursor() as cur:
                hard.wait_until(lambda: cur.execute("select coalesce(max(query),'') from pg_stat_activity"
                                                        " where pid=%s and state='active'", (pid,))
                                or "hdbt_dirty" in cur.fetchone()[0])
            worker.STOP.set()  # what cancel_on_shutdown does on a signal
            conn.cancel()

        thread = threading.Thread(target=cancel_when_sleeping, daemon=True)
        thread.start()
        result, calls = self.once_idle(conn)
        thread.join(10)
        self.assertIsInstance(result, psycopg2.errors.QueryCanceled)
        self.assertEqual(calls, [])


@needs_pg
class ControlConnectionSizeFailureTest(hard.TestCase):
    """A bootstrap batch whose capture or publication SQL is too large shrinks like a dbt failure."""

    def control(self):
        return psycopg2.connect(**hard.admin_config())

    @staticmethod
    def too_big(cur, size):
        if size > 32:
            cur.execute("set local statement_timeout='100ms'; select pg_sleep(5)")

    def test_capture_statement_timeout_at_64_succeeds_at_32(self):
        planner = worker.BootstrapPlanner(limits(bootstrap=64, floor=4))
        outcomes = [run_once(planner, lambda *a: "building", mock.Mock(), control=self.control,
                             staging=self.too_big) for _ in range(3)]
        self.assertEqual(outcomes, [("database_error", [64]), ("building", [32]), ("building", [32])])
        self.assertEqual(planner.size, 32)

    def test_publish_statement_timeout_at_64_succeeds_at_32(self):
        planner = worker.BootstrapPlanner(limits(bootstrap=64, floor=4))

        def publish(cur, generation, epoch, dates):
            self.too_big(cur, len(dates))
            return "building"

        outcomes = [run_once(planner, publish, mock.Mock(), control=self.control) for _ in range(3)]
        self.assertEqual(outcomes, [("database_error", [64]), ("building", [32]), ("building", [32])])
        self.assertEqual(planner.size, 32)

    def test_lock_timeout_and_steady_batches_do_not_shrink(self):
        holder = psycopg2.connect(**hard.admin_config())
        self.addCleanup(holder.close)
        table = f"size_lock_{uuid.uuid4().hex[:8]}"
        with holder.cursor() as cur:
            cur.execute(f"create table public.{table}(x int)")
            holder.commit()
            cur.execute(f"lock table public.{table}")  # held until the end of the test
        self.addCleanup(lambda: (holder.rollback(), holder.cursor().execute(f"drop table public.{table}"),
                                 holder.commit()))

        def locked(cur, size):
            cur.execute(f"set local lock_timeout='100ms'; lock table public.{table}")

        planner = worker.BootstrapPlanner(limits(bootstrap=64, floor=4))
        self.assertEqual(run_once(planner, lambda *a: "building", mock.Mock(), control=self.control,
                                  staging=locked), ("database_error", [64]))
        self.assertEqual(planner.size, 64)
        # A statement timeout of a steady (dirty) batch is not a bootstrap size failure.
        self.assertEqual(run_once(planner, lambda *a: "building", mock.Mock(), control=self.control,
                                  staging=lambda cur, size: self.too_big(cur, 64), bootstrap_flag=False)[0],
                         "database_error")
        self.assertEqual(planner.size, 64)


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
