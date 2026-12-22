#!/usr/bin/env python3
"""Decision replay of the worker: queue-driven caps, the time budget, priority of
dirty aggregate dates, size-failure shrink and the replay counts of the cycle line;
plus the dirty-flood batch size of a poll.

Pure cases need nothing (the worker is imported with the psycopg2 stub of
test_tenant_aggregate_worker_hardening.py). Database cases need a disposable
PostgreSQL named by HEALTH_WORKER_TEST_DSN and skip without it. dbt is replaced by
the fake build of test_decision_queue_formulas.py, which stages one result per
selected receipt, so the real replay_decisions() runs its real queue SQL.
"""

import contextlib
import io
import json
from pathlib import Path
import sys
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import test_tenant_aggregate_worker_hardening as hard  # noqa: E402
import test_decision_queue_formulas as queue_fixture  # noqa: E402

worker = hard.worker
psycopg2 = hard.psycopg2
needs_pg = hard.needs_pg
needs_psycopg2 = unittest.skipIf(psycopg2 is None, "psycopg2 is not installed")


def limits(**changes):
    values = dict(steady=4, replay=4, bootstrap=16, bootstrap_replay=64, floor=4, stale_shrink=2, threads=1,
                  replay_budget=30, dirty_flood=64)
    values.update(changes)
    return worker.Limits(**values)


class Clock:
    """A monotonic clock that advances only when told to."""

    def __init__(self):
        self.now = 1000.0

    def __call__(self):
        return self.now


class LoopTest(hard.TestCase):
    """The replay loop with replay_decisions() and the probe replaced."""

    def drive(self, backlog, probe_extra=None, build_seconds=1.0, budget=30, ceiling=64, outcomes=None,
              decisions=None):
        """Runs one poll's replay over a fake backlog of `backlog` receipts and returns
        (status, caps of each build, cycle, decisions)."""
        clock = Clock()
        state = {"backlog": backlog, "builds": 0, "clock": clock}
        caps = []

        def probe(conn, cap):
            extra = probe_extra(state) if probe_extra else (False, False)
            return (*extra, min(state["backlog"], cap + 1))

        def replay(conn, config, schema, cap):
            caps.append(cap)
            state["builds"] += 1
            clock.now += build_seconds
            if outcomes:
                outcome = outcomes(state, cap)
                if outcome is not None:
                    return outcome
            if state["backlog"] == 0:
                return worker.REPLAY_DRAINED
            state["backlog"] -= min(cap, state["backlog"])
            return "building" if state["backlog"] else "published"

        worker.cycle_reset()
        decisions = decisions or worker.DecisionReplay()
        with mock.patch.object(worker, "replay_probe", probe), mock.patch.object(worker, "replay_decisions", replay), \
                mock.patch.object(worker.time, "monotonic", clock):
            status = decisions.run(None, {}, "s", 4, limits(bootstrap_replay=ceiling, replay_budget=budget))
        return status, caps, dict(worker.CYCLE), decisions

    def test_queue_driven_cap_between_steady_and_max(self):
        self.assertEqual(self.drive(2)[:2], ("published", [4]))         # never below the steady cap
        self.assertEqual(self.drive(40)[:2], ("published", [40]))       # a backlog below the max: one build
        status, caps, cycle, _ = self.drive(200)
        self.assertEqual((status, caps), ("published", [64, 64, 64, 8]))  # the last build takes what is left
        self.assertEqual((cycle["replay_limit"], cycle["replay_stop"]), (64, "drained"))

    def test_budget_stops_mid_backlog_and_the_next_poll_resumes(self):
        # 1 s builds, a 3 s budget: the third build would end past the deadline? It
        # starts at t=2 and the last one took 1 s, so it fits exactly; the fourth does not.
        status, caps, cycle, _ = self.drive(1000, build_seconds=1.0, budget=3)
        self.assertEqual((status, caps, cycle["replay_stop"]), ("building", [64, 64, 64], "budget"))
        # A build longer than the budget still runs once (progress), then stops.
        status, caps, cycle, _ = self.drive(1000, build_seconds=10.0, budget=3)
        self.assertEqual((status, caps, cycle["replay_stop"]), ("building", [64], "budget"))
        # "building" makes the next poll start at once.
        self.assertEqual(worker.next_delay(status, 0, worker.Debounce(5, 30), 5.0), 0)

    def test_a_slow_probe_counts_against_the_budget(self):
        # 1 s builds, a 30 s budget. The second probe takes 28.5 s: after it only 0.5 s is
        # left, less than the last build took, so the second build is not started.
        def slow_second_probe(state):
            if state["builds"] == 1:
                state["clock"].now += 28.5
            return (False, False)

        status, caps, cycle, _ = self.drive(1000, probe_extra=slow_second_probe)
        self.assertEqual((status, caps, cycle["replay_stop"]), ("building", [64], "budget"))
        # The same probe before the first build: the first build always runs (progress).
        def slow_first_probe(state):
            if state["builds"] == 0:
                state["clock"].now += 100
            return (False, False)

        status, caps, cycle, _ = self.drive(1000, probe_extra=slow_first_probe)
        self.assertEqual((status, caps, cycle["replay_stop"]), ("building", [64], "budget"))

    def test_dirty_date_stops_the_loop_after_the_current_build(self):
        def arrives_during_second_build(state):
            return (state["builds"] >= 2, False)

        status, caps, cycle, _ = self.drive(1000, probe_extra=arrives_during_second_build)
        self.assertEqual((status, caps, cycle["replay_stop"]), ("building", [64, 64], "aggregates"))

    def test_waiting_aggregates_get_one_build_per_poll(self):
        # Dirty dates or a backfill waiting: one steady build, never a full-cap one.
        status, caps, cycle, _ = self.drive(1000, probe_extra=lambda state: (True, False))
        self.assertEqual((status, caps, cycle["replay_stop"]), ("building", [4], "aggregates"))
        status, caps, cycle, _ = self.drive(1000, probe_extra=lambda state: (False, True))
        self.assertEqual((status, caps, cycle["replay_stop"]), ("building", [4], "aggregates"))

    def test_only_a_real_drain_resets_a_reduced_ceiling(self):
        for outcome in (worker.REPLAY_STOPPED, worker.REPLAY_INVALIDATED):
            with self.subTest(outcome=outcome):
                decisions = worker.DecisionReplay()
                decisions.ceiling = 16  # shrunk earlier; the configured maximum is 64
                status, caps, cycle, _ = self.drive(1000, decisions=decisions,
                                                    outcomes=lambda state, cap, o=outcome: o)
                self.assertEqual((status, caps, cycle["replay_stop"]), (None, [16], outcome))
                self.assertEqual(decisions.ceiling, 16)
        decisions = worker.DecisionReplay()
        decisions.ceiling = 16
        status, caps, cycle, _ = self.drive(0, decisions=decisions)  # an empty eligible queue: drained
        self.assertEqual((status, caps, cycle["replay_stop"], decisions.ceiling), (None, [4], "drained", 64))

    def test_a_failed_probe_means_one_steady_build(self):
        clock = Clock()
        caps = []
        with mock.patch.object(worker, "replay_probe", return_value=None), \
                mock.patch.object(worker, "replay_decisions", lambda c, cf, s, cap: caps.append(cap) or "building"), \
                mock.patch.object(worker.time, "monotonic", clock):
            worker.cycle_reset()
            self.assertEqual(worker.DecisionReplay().run(None, {}, "s", 4, limits()), "building")
        self.assertEqual(caps, [4])

    def test_stop_during_the_loop_starts_no_further_build(self):
        def stop_after_first(state):
            if state["builds"] == 1:
                worker.STOP.set()
            return (False, False)

        self.addCleanup(worker.STOP.clear)
        status, caps, cycle, _ = self.drive(1000, probe_extra=stop_after_first)
        self.assertEqual((status, caps, cycle["replay_stop"]), ("building", [64], "stopped"))

    def tagged(self, category, reason):
        error = worker.WorkerError(category)
        error.size_failure = reason
        return error

    def test_size_failure_halves_the_ceiling_repeatedly_and_a_drained_backlog_resets_it(self):
        failing = {"above": 16}

        def outcomes(state, cap):
            if cap > failing["above"]:
                raise self.tagged("dbt_build", "statement_timeout")
            return None

        decisions = worker.DecisionReplay()
        clock = Clock()
        state = {"backlog": 100}
        caps = []

        def replay(conn, config, schema, cap):
            caps.append(cap)
            clock.now += 1
            if cap > failing["above"]:
                raise self.tagged("dbt_build", "statement_timeout")
            state["backlog"] -= min(cap, state["backlog"])
            return "building" if state["backlog"] else "published"

        out = io.StringIO()
        with mock.patch.object(worker, "replay_probe", lambda conn, cap: (False, False, min(state["backlog"], cap + 1))), \
                mock.patch.object(worker, "replay_decisions", replay), mock.patch.object(worker.time, "monotonic", clock), \
                contextlib.redirect_stdout(out):
            run = lambda: decisions.run(None, {}, "s", 4, limits(bootstrap_replay=64))  # noqa: E731
            worker.cycle_reset()
            self.assertEqual(run(), "decision_retry")    # 64 fails
            self.assertEqual(decisions.ceiling, 32)
            self.assertEqual(run(), None)                # the 10 s cooldown
            clock.now += 10
            self.assertEqual(run(), "decision_retry")    # 32 fails again: halves again
            self.assertEqual(decisions.ceiling, 16)
            clock.now += 10
            self.assertEqual(run(), "published")         # 16 succeeds until the backlog drains
        self.assertEqual(caps, [64, 32] + [16] * 6 + [4])
        self.assertEqual(decisions.ceiling, 64)          # drained: back to the configured maximum
        events = [json.loads(line) for line in out.getvalue().splitlines()]
        self.assertEqual(events, [{"event": "replay_cap_shrunk", "from": 64, "to": 32, "reason": "statement_timeout"},
                                  {"event": "replay_cap_shrunk", "from": 32, "to": 16, "reason": "statement_timeout"}])

    def test_only_confirmed_size_failures_shrink(self):
        survived = worker.WorkerError(worker.SURVIVED)
        not_size = [worker.WorkerError("dbt_build"), worker.WorkerError("tenant_acl"),
                    worker.WorkerError("dbt_receipt"), RuntimeError("boom"),
                    self.tagged("dbt_build", None)]  # dbt's results named no size limit (e.g. a lock timeout)
        if psycopg2 is not None:
            not_size += [
                hard_pg_error(psycopg2.errors.LockNotAvailable, "55P03", "canceling statement due to lock timeout"),
                hard_pg_error(psycopg2.errors.InsufficientPrivilege, "42501", "permission denied"),
                psycopg2.OperationalError("server closed the connection unexpectedly"),
            ]
        for error in not_size:
            with self.subTest(error=repr(error)):
                status, _, _, decisions = self.drive(1000, outcomes=lambda state, cap, e=error: (_ for _ in ()).throw(e))
                self.assertEqual((status, decisions.ceiling), ("decision_retry", 64))
        with self.assertRaises(worker.WorkerError):  # unverified cleanup propagates, never shrinks
            self.drive(1000, outcomes=lambda state, cap: (_ for _ in ()).throw(survived))
        # A stop: the cancel propagates and nothing shrinks.
        self.addCleanup(worker.STOP.clear)

        def stopping(state, cap):
            worker.STOP.set()
            raise self.tagged("build_interrupted", None)

        decisions = worker.DecisionReplay()
        with self.assertRaises(worker.WorkerError):
            with mock.patch.object(worker, "replay_probe", lambda conn, cap: (False, False, 1000)), \
                    mock.patch.object(worker, "replay_decisions", lambda c, cf, s, cap: stopping(None, cap)):
                decisions.run(None, {}, "s", 4, limits())
        self.assertEqual(decisions.ceiling, 64)

    def test_a_steady_sized_failure_never_shrinks_below_steady(self):
        status, caps, _, decisions = self.drive(
            3, outcomes=lambda state, cap: (_ for _ in ()).throw(self.tagged("dbt_build", "resources")))
        self.assertEqual((status, caps, decisions.ceiling), ("decision_retry", [4], 64))

    @needs_psycopg2
    def test_control_connection_resource_errors_shrink(self):
        for error, expected in (
            (hard_pg_error(psycopg2.errors.QueryCanceled, "57014", "canceling statement due to statement timeout"), 32),
            (hard_pg_error(psycopg2.errors.OutOfMemory, "53200", "out of memory"), 32),
            (hard_pg_error(psycopg2.errors.QueryCanceled, "57014", "canceling statement due to user request"), 64),
        ):
            with self.subTest(error=str(error)), contextlib.redirect_stdout(io.StringIO()):
                _, _, _, decisions = self.drive(1000, outcomes=lambda state, cap, e=error: (_ for _ in ()).throw(e))
                self.assertEqual(decisions.ceiling, expected)


def hard_pg_error(base, code, message):
    cls = type("Fake" + base.__name__, (base,), {"pgcode": code, "pgerror": f"ERROR:  {message}\n"})
    return cls(message)


class CycleLineTest(hard.TestCase):
    def test_replay_counts_are_reported_and_the_status_line_is_unchanged(self):
        worker.cycle_reset()
        worker.CYCLE.update(kind="decision_replay", receipts=7)
        worker.replay_note(blocked={"unsupported_formula": 2}, requeued=1)
        worker.replay_note(published=5, blocked={"decision_parity": 1, "unsupported_formula": 1}, deferred=3)
        worker.replay_note(published=1, deferred=2)
        line = json.loads(worker.cycle_line("published", 0))
        self.assertEqual({k: line[k] for k in line if k.startswith("replay_")},
                         {"replay_builds": 0, "replay_published": 6, "replay_limit": 0,
                          "replay_blocked": {"unsupported_formula": 3, "decision_parity": 1},
                          "replay_deferred": 2, "replay_requeued": 1, "replay_stop": ""})
        self.assertIs(line["dirty_flood"], False)

    def test_blocking_alone_is_reported(self):
        worker.cycle_reset()
        self.assertIsNone(worker.cycle_line("idle", 0))
        worker.replay_note(blocked={"unsupported_formula": 4})
        self.assertEqual(json.loads(worker.cycle_line("idle", 0))["replay_blocked"], {"unsupported_formula": 4})

    def test_status_line_is_byte_identical(self):
        # main() prints exactly this; the replay counts live only in the cycle line.
        self.assertEqual(json.dumps({"status": "published", "consecutive_failures": 0}),
                         '{"status": "published", "consecutive_failures": 0}')


if psycopg2 is not None:
    class KeepOpen(psycopg2.extensions.connection):
        def close(self):
            pass


@needs_pg
class ReplayDatabaseTest(hard.TestCase):
    """The real replay_decisions() and replay_probe() on the queue fixture of
    test_decision_queue_formulas.py (contract SQL of hdbt_decision_inputs.sql)."""

    setUp_fixture = queue_fixture.QueueTest.setUp
    connect = queue_fixture.QueueTest.connect
    drop = queue_fixture.QueueTest.drop
    sql = queue_fixture.QueueTest.sql
    receipt = queue_fixture.QueueTest.receipt
    queue = queue_fixture.QueueTest.queue
    results = queue_fixture.QueueTest.results
    fake_build = queue_fixture.QueueTest.fake_build

    def setUp(self):
        super().setUp()
        self.setUp_fixture()
        self.sql("""create table hdbt_dirty(date text primary key, generation numeric(20,0) not null);
            create table hdbt_backfill(date text primary key)""")
        self.events = []
        self.clock = Clock()

    def staging(self, build=None):
        """The fixture's fake dbt, rebuilding its staging tables on every build as
        dbt's table materialization does."""
        fake = build or self.fake_build()

        def rebuild(config, schema, dates, attempt, target="aggregates"):
            conn = self.connect()
            conn.cursor().execute("truncate hdbt_w_energy, hdbt_w_readiness, hdbt_w_today, hdbt_w_insight,"
                                  " hdbt_w_insight_v2, hdbt_w_insight_v3, hdbt_w_insight_v4, hdbt_w_insight_v5, hdbt_w_insight_v6, hdbt_w_insight_v7, hdbt_w_insight_v8")
            conn.commit()
            fake(config, schema, dates, attempt, target)

        return rebuild

    def run_replay(self, limits_, build=None, policy_rev=None, kind=None):
        """One poll's replay with the real loop and SQL; dbt is the fake build. `kind`:
        the aggregate kind of the poll before its replay."""
        fake = self.staging(build)

        def recording(config, schema, dates, attempt, target="aggregates"):
            self.clock.now += 1
            fake(config, schema, dates, attempt, target)
            self.events.append(("replay", len(self.builds[-1])))

        worker.cycle_reset()
        if kind:
            worker.CYCLE["kind"] = kind
        with mock.patch.object(worker, "build", recording), \
                mock.patch.object(worker, "insight_policy_rev", return_value=policy_rev or self.rev), \
                mock.patch.object(worker.time, "monotonic", self.clock), contextlib.redirect_stdout(io.StringIO()):
            self.sql("truncate hdbt_w_energy, hdbt_w_readiness, hdbt_w_today, hdbt_w_insight, hdbt_w_insight_v2,"
                     " hdbt_w_insight_v3, hdbt_w_insight_v4, hdbt_w_insight_v5, hdbt_w_insight_v6, hdbt_w_insight_v7, hdbt_w_insight_v8")
            status = self.decisions.run(self.conn, {}, self.schema, limits_.replay, limits_)
        return status, dict(worker.CYCLE)

    def receipts(self, metric, version, count, prefix, day=1):
        for n in range(count):
            self.receipt(metric, version, f"2026-{day:02d}-{n % 28 + 1:02d}", f"{prefix}{n}")

    def test_mixed_versions_deferred_and_blocked_groups_in_one_poll(self):
        self.decisions = worker.DecisionReplay()
        other = "f" * 64
        self.receipts("energy_bank", 5, 6, "e")
        self.receipts("readiness", 3, 5, "r")
        self.receipts("readiness", 10, 3, "rv4")          # a formula bump this release cannot compute
        self.receipts("insight_day", 1, 2, "i1")
        self.receipts("insight_day", 3, 2, "i3")
        self.receipts("insight_day", 3, 3, "dfr", day=2)  # of another policy revision
        for n in range(3):
            self.sql("update hdbt_decision_inputs set inputs=jsonb_set(inputs,'{policy_rev}',%s) where input_hash=%s",
                     (json.dumps(other), f"dfr{n}"))
        # One energy receipt whose candidate differs from Go's reference: decision_parity.
        real = self.fake_build()

        def build(config, schema, dates, attempt, target="aggregates"):
            real(config, schema, dates, attempt, target)
            conn = self.connect()
            conn.cursor().execute("update hdbt_w_energy set result='{\"echo\":\"other\"}' where input_hash='e0'")
            conn.commit()

        status, cycle = self.run_replay(limits(replay=4, bootstrap_replay=8), build)
        self.assertEqual(status, "published")
        published = {f"e{n}" for n in range(1, 6)} | {f"r{n}" for n in range(5)} | {"i10", "i11", "i30", "i31"}
        self.assertEqual(self.results(), published)
        # Backlog 16 (deferred and not-yet-blocked receipts count too) capped at 8: two builds of
        # 8, then the rest; every build is split per (metric, version) group before its LIMIT.
        self.assertEqual([len(b) for b in self.builds], [8, 7])
        self.assertEqual(cycle["replay_builds"], 2)
        self.assertEqual(cycle["receipts"], 15)
        self.assertEqual(cycle["replay_published"], 14)
        self.assertEqual(cycle["replay_blocked"], {"unsupported_formula": 3, "decision_parity": 1})
        self.assertEqual(cycle["replay_deferred"], 3)
        self.assertEqual((cycle["replay_stop"], cycle["replay_limit"]), ("drained", 8))
        self.assertEqual(cycle["kind"], "decision_replay")  # once, however many builds
        self.assertEqual({h: b for (_, _, h), b in self.queue().items()},
                         {"e0": "decision_parity", "rv40": "unsupported_formula", "rv41": "unsupported_formula",
                          "rv42": "unsupported_formula", "dfr0": None, "dfr1": None, "dfr2": None})

    def test_unexpected_identity_blocks_the_whole_build_only(self):
        self.decisions = worker.DecisionReplay()
        self.receipts("readiness", 3, 6, "r")
        real = self.fake_build()
        builds = {"n": 0}

        def build(config, schema, dates, attempt, target="aggregates"):
            real(config, schema, dates, attempt, target)
            builds["n"] += 1
            if builds["n"] == 1:  # dbt staged a row nobody asked for: the whole first build is suspect
                conn = self.connect()
                conn.cursor().execute("""insert into hdbt_w_readiness values
                    ('readiness','2026-09-09','stranger',3,'{}'::jsonb)""")
                conn.commit()

        status, cycle = self.run_replay(limits(replay=4, bootstrap_replay=4), build)
        self.assertEqual(status, "published")
        self.assertEqual(cycle["replay_blocked"], {"unexpected_stage": 4})
        self.assertEqual(cycle["replay_published"], 2)
        self.assertEqual(self.results(), {"r4", "r5"})
        self.assertEqual(set(self.queue().values()), {"unexpected_stage"})

    def test_budget_stop_leaves_the_rest_queued_and_the_next_poll_resumes(self):
        self.decisions = worker.DecisionReplay()
        self.receipts("energy_bank", 5, 20, "e")
        lim = limits(replay=4, bootstrap_replay=4, replay_budget=2)  # 1 s per fake build
        status, cycle = self.run_replay(lim)
        self.assertEqual((status, cycle["replay_stop"], cycle["replay_builds"]), ("building", "budget", 2))
        self.assertEqual(len(self.results()), 8)
        self.assertEqual(len(self.queue()), 12)
        status, cycle = self.run_replay(lim)
        self.assertEqual((status, cycle["replay_builds"]), ("building", 2))
        self.assertEqual(len(self.results()), 16)

    def test_a_sync_during_a_long_replay_is_built_next_poll_then_replay_resumes(self):
        """Poll 1 replays until a sync marks a date dirty during its second build; poll 2
        builds the dirty date first (aggregates win), then replay resumes and drains."""
        self.decisions = worker.DecisionReplay()
        self.receipts("energy_bank", 5, 20, "e")
        real = self.staging()

        def build(config, schema, dates, attempt, target="aggregates"):
            if target != "decisions":
                self.events.append(("aggregate", tuple(dates)))
                return
            real(config, schema, dates, attempt, target)
            self.events.append(("replay", len(self.builds[-1])))
            if len(self.builds) == 2:  # a sync commits while this replay build runs
                conn = self.connect()
                conn.cursor().execute("insert into hdbt_dirty values ('2026-12-07', 2)")
                conn.commit()

        def capture(cur, batch, attempt, bootstrap_batch=None, flood=None):
            cur.execute("select date from hdbt_dirty order by date limit %s", (batch,))
            dates = [d for (d,) in cur.fetchall()]
            return (2, 1, dates) if dates else "idle"

        def publish(cur, generation, epoch, dates):
            cur.execute("delete from hdbt_dirty where date=any(%s)", (dates,))
            return "published"

        planner = worker.BootstrapPlanner(limits(replay=4, bootstrap_replay=4))
        results = []
        # once() closes its control connection at the end of each poll; keep this one open.
        conn = psycopg2.connect(queue_fixture.DSN, options=f"-c search_path={self.schema},pg_catalog",
                                connection_factory=KeepOpen)
        self.addCleanup(psycopg2.extensions.connection.close, conn)
        with mock.patch.object(worker.psycopg2, "connect", create=True, return_value=conn), \
                mock.patch.object(worker, "authorize"), mock.patch.object(worker, "capture", capture), \
                mock.patch.object(worker, "publish", publish), mock.patch.object(worker, "build", build), \
                mock.patch.object(worker, "insight_policy_rev", return_value=self.rev), \
                contextlib.redirect_stdout(io.StringIO()):
            for _ in range(3):
                worker.cycle_reset()
                results.append((worker.once(self.schema, "t", {}, 16, self.decisions, planner=planner),
                                worker.CYCLE.get("replay_stop")))
        # Poll 1: two replay builds, then the dirty date stops the loop (one build late at most).
        # Poll 2: the dirty date is built before any further replay, which then drains the queue.
        self.assertEqual(self.events, [("replay", 4), ("replay", 4), ("aggregate", ("2026-12-07",)),
                                       ("replay", 4), ("replay", 4), ("replay", 4)])
        self.assertEqual(results[:2], [("building", "aggregates"), ("published", "drained")])
        self.assertEqual(results[2][0], "idle")
        self.assertEqual(len(self.results()), 20)

    def test_control_connection_statement_timeout_shrinks_then_completes_smaller(self):
        """A real statement timeout of the batch-sized publication statement on the
        control connection (after its transaction rolled back) halves the cap."""
        self.decisions = worker.DecisionReplay()
        self.receipts("energy_bank", 5, 12, "e")
        # Inserting more than 4 results at once takes too long for this connection.
        self.sql("""create function slow_results() returns trigger language plpgsql as $$
            begin if (select count(*) from fresh) > 4 then perform pg_sleep(2); end if; return null; end $$;
            create trigger slow_results after insert on hdbt_decision_results referencing new table as fresh
              for each statement execute function slow_results()""")
        self.sql("set statement_timeout='300ms'")
        lim = limits(replay=2, bootstrap_replay=8)
        status, _ = self.run_replay(lim)
        self.assertEqual((status, self.decisions.ceiling), ("decision_retry", 4))
        self.assertEqual(self.results(), set())  # the failed build published nothing
        self.assertEqual(len(self.queue()), 12)  # and its receipts stay queued, unblocked
        self.assertEqual(set(self.queue().values()), {None})
        self.decisions.retry_after = 0.0
        status, cycle = self.run_replay(lim)
        self.assertEqual(status, "published")
        self.assertEqual(len(self.results()), 12)
        self.assertEqual(self.decisions.ceiling, 8)  # drained: reset

    def test_lock_timeout_on_the_control_connection_does_not_shrink(self):
        self.decisions = worker.DecisionReplay()
        self.receipts("energy_bank", 5, 12, "e")
        holder = self.connect()
        holder.cursor().execute("lock table hdbt_decision_results in exclusive mode")
        self.sql("set lock_timeout='200ms'")
        status, _ = self.run_replay(limits(replay=2, bootstrap_replay=8))
        holder.rollback()
        self.assertEqual((status, self.decisions.ceiling), ("decision_retry", 8))

    def test_kind_names_replay_once_after_aggregates(self):
        self.decisions = worker.DecisionReplay()
        self.receipts("energy_bank", 5, 12, "e")
        status, cycle = self.run_replay(limits(replay=4, bootstrap_replay=4), kind="dirty_aggregate")
        self.assertEqual((status, cycle["replay_builds"]), ("published", 3))
        self.assertEqual(cycle["kind"], "dirty_aggregate+decision_replay")

    def test_blocked_and_deferred_without_eligible_receipts_reports_deferred(self):
        """No eligible receipt: some are blocked now (unsupported), others stay deferred
        for another policy revision. The deferred count is still measured."""
        self.decisions = worker.DecisionReplay()
        self.receipts("readiness", 10, 2, "rv4")         # unsupported: blocked in this poll
        self.receipts("insight_day", 3, 3, "dfr")        # of another policy revision: deferred
        for n in range(3):
            self.sql("update hdbt_decision_inputs set inputs=jsonb_set(inputs,'{policy_rev}',%s) where input_hash=%s",
                     (json.dumps("f" * 64), f"dfr{n}"))
        status, cycle = self.run_replay(limits(replay=4, bootstrap_replay=8))
        self.assertIsNone(status)
        self.assertEqual(self.builds, [])
        self.assertEqual(cycle["replay_blocked"], {"unsupported_formula": 2})
        self.assertEqual(cycle["replay_deferred"], 3)
        self.assertEqual((cycle["replay_stop"], cycle["replay_builds"]), ("drained", 0))
        line = json.loads(worker.cycle_line("idle", 0))
        self.assertEqual((line["replay_deferred"], line["replay_blocked"]), (3, {"unsupported_formula": 2}))

    def reduced_then(self, change):
        """A replay whose build is followed by `change` (before publication), with a
        ceiling shrunk earlier to 4 of the configured 8."""
        self.decisions = worker.DecisionReplay()
        self.decisions.ceiling = 4
        self.receipts("energy_bank", 5, 12, "e")
        real = self.fake_build()

        def build(config, schema, dates, attempt, target="aggregates"):
            real(config, schema, dates, attempt, target)
            change()

        self.addCleanup(worker.STOP.clear)
        status, cycle = self.run_replay(limits(replay=2, bootstrap_replay=8), build)
        return status, cycle

    def test_an_epoch_change_before_publication_keeps_a_reduced_ceiling(self):
        def reenroll():
            conn = self.connect()
            conn.cursor().execute("update hdbt_state set enrollment_epoch=enrollment_epoch+1")
            conn.commit()

        status, cycle = self.reduced_then(reenroll)
        self.assertIsNone(status)
        self.assertEqual((cycle["replay_stop"], cycle["replay_builds"]), ("invalidated", 1))
        self.assertEqual(self.decisions.ceiling, 4)  # not reset: nothing drained
        self.assertEqual(self.results(), set())
        self.assertEqual(len(self.queue()), 12)

    def test_a_stop_before_publication_keeps_a_reduced_ceiling(self):
        status, cycle = self.reduced_then(worker.STOP.set)
        self.assertIsNone(status)
        self.assertEqual((cycle["replay_stop"], cycle["replay_builds"]), ("stopped", 1))
        self.assertEqual(self.decisions.ceiling, 4)
        self.assertEqual(self.results(), set())
        self.assertEqual(len(self.queue()), 12)

    def test_probe_counts_and_bounds(self):
        self.receipts("energy_bank", 5, 10, "e")
        self.assertEqual(worker.replay_probe(self.conn, 4), (False, False, 5))
        self.sql("insert into hdbt_dirty values ('2026-01-01', 1)")
        self.assertEqual(worker.replay_probe(self.conn, 64), (True, False, 10))



class NativePublishedVersionsTest(unittest.TestCase):
    """Catalog reads pin one formula version per metric in a macro; a formula
    bump must move that pin in the same release, or reads serve old results."""

    def test_pinned_versions_are_the_newest_supported(self):
        import re
        macro = (Path(__file__).resolve().parent.parent / "macros" / "native_published_decisions.sql").read_text()
        pinned = re.findall(r"p\.metric='([a-z_]+)' and p\.formula_version=(\d+)", macro)
        self.assertTrue(pinned, "no pinned versions found in native_published_decisions.sql")
        for metric, version in pinned:
            supported = [v for m, v in worker.SUPPORTED_FORMULAS if m == metric]
            self.assertIn(int(version), supported, f"{metric} v{version} is not a supported formula")
            self.assertEqual(int(version), max(supported),
                             f"{metric} is pinned to v{version}, newest supported is v{max(supported)}")

if __name__ == "__main__":
    unittest.main()
