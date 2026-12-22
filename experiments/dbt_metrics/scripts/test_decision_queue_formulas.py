#!/usr/bin/env python3
"""Decision queue under schema contract v30: formula versions and the trigger.

Needs a disposable PostgreSQL named by HEALTH_WORKER_TEST_DSN (skips without
it) and psycopg2 + pyyaml. dbt is replaced by a fake build that stages a result
for every receipt of hdbt_i_decisions, so the cases test the worker's queue
logic (selection per (metric, formula_version) group before LIMIT,
unsupported_formula, deferral by policy_rev, integrity) and the enqueue trigger
and migration backfill of hdbt_decision_inputs.sql.
"""

import json
import os
from pathlib import Path
import sys
import unittest
from unittest import mock
import uuid

sys.path.insert(0, str(Path(__file__).resolve().parent))
try:
    import psycopg2
    from psycopg2.extensions import parse_dsn
except ImportError:
    psycopg2 = None

DSN = os.getenv("HEALTH_WORKER_TEST_DSN")
SQL_FILE = Path(__file__).resolve().parents[3] / "internal/storage/sql/hdbt_decision_inputs.sql"
# A complete insight_day/3 presentation block (the shape of the macro's output).
PRESENTATION = json.dumps({
    "day_parts": {"morning_until_hour": 12, "day_until_hour": 19},
    "stand_in": {"same_mode_only": True, "drop_kinds": ["trend_positive"], "drop_on_readiness_mismatch": True,
                 "drop_modes": ["rest"]},
    "preliminary": {"cap_modes": {"push_hard": "moderate"}, "mode": None, "action_id": None},
    "night": {"default_wake_min": 420, "bedtime_min": None, "past_from_min": None},
    "update": {"rules": [], "fallback": "other", "facts": {"sleep_today_milli": None, "readiness": None}},
})
MONITOR_KEYS = ["resting_hr", "hrv", "respiratory_rate", "wrist_temp", "spo2", "sleep_duration"]
# The v29 trigger condition: fixed (metric, formula_version) pairs.
V29_TRIGGER = """create or replace trigger hdbt_enqueue_decision after insert on hdbt_decision_inputs
    for each row when ((new.metric,new.formula_version) in
      (('energy_bank',4),('readiness',3),('today_decision',1),('insight_day',1)))
    execute function hdbt_enqueue_decision()"""
ARCHIVE = [("wake_segments", 2), ("wake_confirmation", 2), ("personal_baseline", 1)]


@unittest.skipUnless(DSN and psycopg2, "HEALTH_WORKER_TEST_DSN and psycopg2 required")
class QueueTest(unittest.TestCase):
    def setUp(self):
        import tenant_aggregate_worker as worker

        self.worker = worker
        self.schema = "queue_" + uuid.uuid4().hex[:12]
        self.conn = self.connect()
        self.cur = self.conn.cursor()
        self.addCleanup(self.drop)
        with psycopg2.connect(DSN) as admin:
            admin.autocommit = True
            admin.cursor().execute(f"create schema {self.schema}")
        self.cur.execute(SQL_FILE.read_text())
        self.cur.execute("""create table hdbt_state(singleton boolean primary key default true, shadow_enabled boolean,
                enrollment_epoch bigint);
            insert into hdbt_state values (true, true, 1);
            create table hdbt_work_lease(singleton boolean primary key, attempt uuid)""")
        for table in ("energy", "readiness", "today", "insight", "insight_v2", "insight_v3", "insight_v4", "insight_v5", "insight_v6", "insight_v7", "insight_v8"):
            self.cur.execute(f"""create table hdbt_w_{table}(metric text, decision_key text, input_hash text,
                formula_version integer, result jsonb)""")
        self.conn.commit()
        self.rev = worker.insight_policy_rev()
        self.builds = []

    def connect(self):
        conn = psycopg2.connect(DSN, options=f"-c search_path={self.schema},pg_catalog")
        self.addCleanup(conn.close)
        return conn

    def drop(self):
        self.conn.rollback()
        with psycopg2.connect(DSN) as admin:
            admin.autocommit = True
            admin.cursor().execute(f"drop schema {self.schema} cascade")

    def sql(self, text, params=None):
        self.cur.execute(text, params)
        self.conn.commit()
        return self.cur.fetchall() if self.cur.description else None

    def receipt(self, metric, version, key, name, policy_rev=None, mode="moderate"):
        inputs = {"mode": mode, "name": name}
        if metric == "insight_day":
            inputs["policy_rev"] = policy_rev or self.rev
        self.sql("""insert into hdbt_decision_inputs(metric,decision_key,input_hash,captured_at,formula_version,inputs,result)
            values (%s,%s,%s,now(),%s,%s::jsonb,%s::jsonb)""",
                 (metric, key, name, version, json.dumps(inputs),
                  json.dumps({"authority": "dbt"} if metric == "insight_day" else {"echo": name})))
        return name

    def queue(self):
        return {(m, k, h): b for m, k, h, b in self.sql(
            "select metric,decision_key,input_hash,blocked_reason from hdbt_decision_queue")}

    def results(self):
        return {h for (h,) in self.sql("select input_hash from hdbt_decision_results")}

    def fake_build(self, policy_rev=None):
        """Stages a valid result for each receipt of hdbt_i_decisions, as dbt would."""
        outer = self

        def build(config, schema, dates, attempt, target="aggregates"):
            assert target == "decisions"
            conn = outer.connect()
            cur = conn.cursor()
            cur.execute("select metric,decision_key,input_hash from hdbt_i_decisions order by 1,2,3")
            selected = cur.fetchall()
            outer.builds.append([h for _, _, h in selected])
            for table, metric in (("energy", "energy_bank"), ("readiness", "readiness"), ("today", "today_decision")):
                cur.execute(f"""insert into hdbt_w_{table} select j.metric,j.decision_key,j.input_hash,j.formula_version,j.result
                    from hdbt_i_decisions i join hdbt_decision_inputs j using(metric,decision_key,input_hash)
                    where j.metric=%s""", (metric,))
            monitor = json.dumps([{"key": k} for k in MONITOR_KEYS])
            for table, version in (("insight", 1), ("insight_v2", 2), ("insight_v3", 3), ("insight_v4", 4), ("insight_v5", 5), ("insight_v6", 6), ("insight_v7", 7), ("insight_v8", 8)):
                cur.execute(f"""insert into hdbt_w_{table} select j.metric,j.decision_key,j.input_hash,j.formula_version,
                        jsonb_build_object('schema','insight_day/'||j.formula_version,'findings','[]'::jsonb,
                          'verdict',jsonb_build_object('mode',coalesce(j.inputs->>'mode','unknown'),'readiness_echo','null'::jsonb),
                          'policy_rev',j.inputs->>'policy_rev','monitor',%s::jsonb)
                          || case when j.formula_version>=3 then jsonb_build_object('presentation', %s::jsonb)
                               else '{{}}'::jsonb end
                    from hdbt_i_decisions i join hdbt_decision_inputs j using(metric,decision_key,input_hash)
                    where j.metric='insight_day' and j.formula_version=%s""", (monitor, PRESENTATION, version))
            conn.commit()

        return build

    def replay(self, batch=50, policy_rev=None):
        worker = self.worker
        with mock.patch.object(worker, "build", self.fake_build()), \
                mock.patch.object(worker, "insight_policy_rev", return_value=policy_rev or self.rev):
            self.cur.execute("truncate hdbt_w_energy, hdbt_w_readiness, hdbt_w_today, hdbt_w_insight, hdbt_w_insight_v2,"
                             " hdbt_w_insight_v3, hdbt_w_insight_v4, hdbt_w_insight_v5, hdbt_w_insight_v6, hdbt_w_insight_v7, hdbt_w_insight_v8")
            self.conn.commit()
            return worker.replay_decisions(self.conn, {}, self.schema, batch)

    # -- queue composition and unsupported versions -----------------------

    def test_trigger_enqueues_decision_metrics_of_any_version_and_nothing_else(self):
        for metric, version in ARCHIVE:
            self.receipt(metric, version, "2026-01-01", f"{metric}-{version}")
        for metric, version in (("energy_bank", 4), ("energy_bank", 5), ("readiness", 3), ("readiness", 4),
                                ("today_decision", 1), ("today_decision", 2), ("insight_day", 1), ("insight_day", 2)):
            self.receipt(metric, version, "2026-01-01", f"{metric}-{version}")
        self.assertEqual(sorted(h for _, _, h in self.queue()),
                         sorted(f"{m}-{v}" for m, v in (("energy_bank", 4), ("energy_bank", 5), ("readiness", 3),
                                                        ("readiness", 4), ("today_decision", 1), ("today_decision", 2),
                                                        ("insight_day", 1), ("insight_day", 2))))

    def test_mixed_queue_publishes_supported_and_blocks_unsupported(self):
        self.receipt("insight_day", 1, "2026-01-01", "i1")
        self.receipt("insight_day", 2, "2026-01-01", "i2")
        self.receipt("insight_day", 9, "2026-01-01", "i3")
        self.receipt("readiness", 3, "2026-01-01", "r3")
        self.receipt("readiness", 4, "2026-01-01", "r4")
        self.receipt("readiness", 5, "2026-01-01", "r5")
        self.receipt("readiness", 6, "2026-01-01", "r6")
        self.receipt("readiness", 7, "2026-01-01", "r7")
        self.receipt("readiness", 8, "2026-01-01", "r8")
        self.receipt("readiness", 9, "2026-01-01", "r9")
        self.receipt("readiness", 10, "2026-01-01", "r10")
        self.receipt("energy_bank", 5, "2026-01-01", "e5")
        self.receipt("energy_bank", 4, "2026-01-01", "e4-old")  # formula 5 replaced 4: old receipts are not recomputed
        self.receipt("today_decision", 1, "2026-01-01", "t1")
        self.assertEqual(self.replay(), "published")
        self.assertEqual(self.results(), {"i1", "i2", "r3", "r4", "r5", "r6", "r7", "r8", "r9", "e5", "t1"})
        # A formula 3 to 9 receipt is published under its own version, in the same queue.
        self.assertEqual(dict(self.sql("select input_hash,formula_version from hdbt_decision_results "
                                       "where metric='readiness'")), {"r3": 3, "r4": 4, "r5": 5, "r6": 6, "r7": 7, "r8": 8, "r9": 9})
        queue = self.queue()
        self.assertEqual({h: b for (_, _, h), b in queue.items()},
                         {"i3": "unsupported_formula", "r10": "unsupported_formula", "e4-old": "unsupported_formula"})
        self.assertEqual(self.builds, [["e5", "i1", "i2", "r3", "r4", "r5", "r6", "r7", "r8", "r9", "t1"]])  # unsupported receipts never reach dbt
        self.assertEqual(self.replay(), "drained")  # nothing left to compute

    def test_unsupported_backlog_does_not_take_batch_slots(self):
        for n in range(5):
            self.receipt("insight_day", 9, f"2026-01-0{n + 1}", f"u{n}")
        self.receipt("readiness", 3, "2026-02-01", "r3")
        self.assertEqual(self.replay(batch=1), "published")
        self.assertEqual(self.results(), {"r3"})
        self.assertEqual(set(self.queue().values()), {"unsupported_formula"})

    def test_batch_is_taken_per_group_before_limit(self):
        for n in range(3):
            self.receipt("energy_bank", 5, f"2026-01-0{n + 1}", f"e{n}")
        for n in range(3):
            self.receipt("readiness", 3, f"2026-01-0{n + 1}", f"r{n}")
        self.receipt("insight_day", 1, "2026-01-01", "i0")
        self.assertEqual(self.replay(batch=3), "building")
        # one receipt of each group, not the three alphabetically first (energy)
        self.assertEqual(sorted(self.builds[0]), ["e0", "i0", "r0"])
        self.assertEqual(self.replay(batch=3), "building")
        self.assertEqual(sorted(self.builds[1]), ["e1", "e2", "r1"])  # rn 1 of each group, then rn 2

    def test_busy_group_cannot_starve_another_with_fewer_slots_than_groups(self):
        # batch 1, energy_bank keeps receiving receipts: the older readiness
        # head wins once the energy heads ahead of it are done.
        self.receipt("energy_bank", 5, "2026-01-01", "e0")
        self.receipt("energy_bank", 5, "2026-01-02", "e1")
        self.receipt("readiness", 3, "2026-01-01", "r0")
        for n in range(3):
            self.replay(batch=1)
            self.receipt("energy_bank", 5, f"2026-02-0{n + 1}", f"new{n}")
        self.assertEqual([b[0] for b in self.builds], ["e0", "e1", "r0"])

    def test_supported_pair_blocked_as_unsupported_by_an_older_release_is_queued_again(self):
        self.receipt("insight_day", 1, "2026-01-01", "i1")
        self.sql("update hdbt_decision_queue set blocked_reason='unsupported_formula'")
        self.assertEqual(self.replay(), "published")
        self.assertEqual(self.results(), {"i1"})
        # another reason is never cleared
        self.receipt("readiness", 3, "2026-01-01", "r3")
        self.sql("update hdbt_decision_queue set blocked_reason='decision_parity' where input_hash='r3'")
        self.assertEqual(self.replay(), "drained")
        self.assertEqual(self.queue(), {("readiness", "2026-01-01", "r3"): "decision_parity"})

    def test_integrity_check_is_per_version(self):
        self.receipt("insight_day", 1, "2026-01-01", "i1")
        # a /1 result that names another schema is blocked with its own reason
        worker = self.worker
        real = self.fake_build()

        def build(config, schema, dates, attempt, target="aggregates"):
            real(config, schema, dates, attempt, target)
            conn = self.connect()
            conn.cursor().execute("update hdbt_w_insight set result=jsonb_set(result,'{schema}','\"insight_day/2\"')")
            conn.commit()

        with mock.patch.object(worker, "build", build), \
                mock.patch.object(worker, "insight_policy_rev", return_value=self.rev):
            worker.replay_decisions(self.conn, {}, self.schema, 10)
        self.assertEqual(self.queue(), {("insight_day", "2026-01-01", "i1"): "schema"})
        self.assertEqual(self.results(), set())

    # -- policy_rev deferral ----------------------------------------------

    def test_other_policy_rev_is_deferred_not_blocked_and_resumes(self):
        a, b = self.rev, "b" * 64
        self.receipt("insight_day", 1, "2026-01-01", "a1", a)
        self.receipt("insight_day", 1, "2026-01-02", "b1", b)
        self.receipt("insight_day", 1, "2026-01-03", "a2", a)
        # worker of revision A computes A only; B stays queued, unblocked
        self.assertEqual(self.replay(policy_rev=a), "published")
        self.assertEqual(self.results(), {"a1", "a2"})
        self.assertEqual(self.queue(), {("insight_day", "2026-01-02", "b1"): None})
        # B -> A -> B: each worker takes only its own, and a later A receipt resumes
        self.receipt("insight_day", 1, "2026-01-04", "a3", a)
        self.assertEqual(self.replay(policy_rev=b), "published")
        self.assertEqual(self.results(), {"a1", "a2", "b1"})
        self.assertEqual(self.queue(), {("insight_day", "2026-01-04", "a3"): None})
        self.assertEqual(self.replay(policy_rev=a), "published")
        self.assertEqual(self.results(), {"a1", "a2", "a3", "b1"})
        self.assertEqual(self.queue(), {})

    def test_deferred_receipts_do_not_starve_the_batch(self):
        other = "c" * 64
        for n in range(4):  # sort before the receipt of the running revision
            self.receipt("insight_day", 1, f"2026-01-0{n + 1}", f"o{n}", other)
        self.receipt("insight_day", 1, "2026-01-09", "mine")
        self.assertEqual(self.replay(batch=1), "published")
        self.assertEqual(self.results(), {"mine"})
        self.assertEqual(len(self.queue()), 4)

    def test_same_revision_mixed_versions_with_deferral(self):
        other = "d" * 64
        self.receipt("insight_day", 1, "2026-01-01", "v1", self.rev)
        self.receipt("insight_day", 2, "2026-01-01", "v2", self.rev)
        self.receipt("insight_day", 9, "2026-01-01", "v3", self.rev)
        self.receipt("insight_day", 1, "2026-01-02", "v1b", other)
        self.receipt("insight_day", 2, "2026-01-02", "v2b", other)
        self.receipt("insight_day", 9, "2026-01-02", "v3b", other)
        self.assertEqual(self.replay(), "published")
        self.assertEqual(self.results(), {"v1", "v2"})
        self.assertEqual(self.queue(), {("insight_day", "2026-01-01", "v3"): "unsupported_formula",
                                        ("insight_day", "2026-01-02", "v1b"): None,
                                        ("insight_day", "2026-01-02", "v2b"): None,
                                        ("insight_day", "2026-01-02", "v3b"): "unsupported_formula"})
        # the worker of the other revision takes both supported versions of it
        self.assertEqual(self.replay(policy_rev=other), "published")
        self.assertEqual(self.results(), {"v1", "v2", "v1b", "v2b"})

    def test_insight_day_2_is_supported_and_publishes_next_to_1(self):
        self.assertEqual(self.worker.SUPPORTED_FORMULAS[("insight_day", 2)], "hdbt_w_insight_v2")
        self.assertIn("worker_insight_decisions_v2", self.worker.DECISION_MODELS)
        self.assertEqual(set(self.worker.INSIGHT_INTEGRITY), {1, 2, 3, 4, 5, 6, 7, 8})

    def test_insight_day_3_is_supported_and_needs_its_presentation_block(self):
        self.assertEqual(self.worker.SUPPORTED_FORMULAS[("insight_day", 3)], "hdbt_w_insight_v3")
        self.assertIn("worker_insight_decisions_v3", self.worker.DECISION_MODELS)
        self.assertIn("'presentation'", self.worker.INSIGHT_INTEGRITY[3])
        self.assertNotIn("'presentation'", self.worker.INSIGHT_INTEGRITY[2])
        for n in range(2):
            self.receipt("insight_day", 3, f"2026-01-0{n + 1}", f"c{n}")
        self.assertEqual(self.replay(), "published")
        self.assertEqual(self.results(), {"c0", "c1"})
        schemas = {h: s for h, s in self.sql("select input_hash, result->>'schema' from hdbt_decision_results")}
        self.assertEqual(schemas, {"c0": "insight_day/3", "c1": "insight_day/3"})
        # a /3 result whose presentation block is missing or incomplete is blocked: empty
        # day_parts / stand_in would decode to zero hours and a rule that never applies
        broken = {
            "c5": "result - 'presentation'",
            "c6": "jsonb_set(result, '{presentation,day_parts}', '{}')",
            "c7": "jsonb_set(result, '{presentation,stand_in}', '{}')",
            "c8": "result #- '{presentation,night,default_wake_min}'",
            "c9": "result #- '{presentation,update,facts,readiness}'",
            "ca": "jsonb_set(result, '{presentation,stand_in,same_mode_only}', '\"yes\"')",
            "cb": "jsonb_set(result, '{presentation,stand_in,drop_modes}', '[42]')",
            "cc": "jsonb_set(result, '{presentation,stand_in,drop_kinds}', '[true]')",
            "cd": "jsonb_set(result, '{presentation,preliminary,cap_modes}', '{\"push_hard\": 5}')",
            "ce": "jsonb_set(result, '{presentation,update,rules}', '[{}]')",
            "cf": "jsonb_set(result, '{presentation,update,rules}', '[{\"reason\":\"r\",\"test\":\"nope\",\"key\":\"k\"}]')",
            "cg": "jsonb_set(result, '{presentation,update,rules}', '[{\"reason\":\"r\",\"test\":\"fact_changed\"}]')",
        }
        for n, hash_ in enumerate(broken):
            self.receipt("insight_day", 3, f"2026-02-{n + 1:02d}", hash_)
        self.sql("truncate hdbt_w_insight_v3")
        worker = self.worker
        real = self.fake_build()

        def build(config, schema, dates, attempt, target="aggregates"):
            real(config, schema, dates, attempt, target)
            conn = self.connect()
            for hash_, edit in broken.items():
                conn.cursor().execute(f"update hdbt_w_insight_v3 set result={edit} where input_hash=%s", (hash_,))
            conn.commit()

        with mock.patch.object(worker, "build", build), \
                mock.patch.object(worker, "insight_policy_rev", return_value=self.rev):
            worker.replay_decisions(self.conn, {}, self.schema, 50)
        self.assertEqual({h: reason for (_, _, h), reason in self.queue().items()}, {h: "presentation" for h in broken})

    def test_insight_day_4_is_supported_and_needs_its_presentation_block(self):
        self.assertEqual(self.worker.SUPPORTED_FORMULAS[("insight_day", 4)], "hdbt_w_insight_v4")
        self.assertIn("worker_insight_decisions_v4", self.worker.DECISION_MODELS)
        self.assertIn("'insight_day/4'", self.worker.INSIGHT_INTEGRITY[4])
        self.assertIn("'presentation'", self.worker.INSIGHT_INTEGRITY[4])
        self.receipt("insight_day", 3, "2026-01-01", "d3")
        self.receipt("insight_day", 4, "2026-01-01", "d4")
        self.receipt("insight_day", 4, "2026-01-02", "d4-broken")
        worker = self.worker
        real = self.fake_build()

        def build(config, schema, dates, attempt, target="aggregates"):
            real(config, schema, dates, attempt, target)
            conn = self.connect()
            conn.cursor().execute("update hdbt_w_insight_v4 set result=result - 'presentation' where input_hash='d4-broken'")
            conn.commit()

        with mock.patch.object(worker, "build", build), \
                mock.patch.object(worker, "insight_policy_rev", return_value=self.rev):
            worker.replay_decisions(self.conn, {}, self.schema, 50)
        self.assertEqual(self.results(), {"d3", "d4"})
        schemas = {h: s for h, s in self.sql("select input_hash, result->>'schema' from hdbt_decision_results")}
        self.assertEqual(schemas, {"d3": "insight_day/3", "d4": "insight_day/4"})
        self.assertEqual(self.queue(), {("insight_day", "2026-01-02", "d4-broken"): "presentation"})

    def test_insight_day_5_is_supported_and_needs_its_presentation_block(self):
        self.assertEqual(self.worker.SUPPORTED_FORMULAS[("insight_day", 5)], "hdbt_w_insight_v5")
        self.assertIn("worker_insight_decisions_v5", self.worker.DECISION_MODELS)
        self.assertIn("'insight_day/5'", self.worker.INSIGHT_INTEGRITY[5])
        self.assertIn("'presentation'", self.worker.INSIGHT_INTEGRITY[5])

    def test_insight_day_6_is_supported_and_needs_its_presentation_block(self):
        self.assertEqual(self.worker.SUPPORTED_FORMULAS[("insight_day", 6)], "hdbt_w_insight_v6")
        self.assertIn("worker_insight_decisions_v6", self.worker.DECISION_MODELS)
        self.assertIn("'insight_day/6'", self.worker.INSIGHT_INTEGRITY[6])
        self.assertIn("'presentation'", self.worker.INSIGHT_INTEGRITY[6])

    def test_insight_day_7_is_supported_and_needs_its_presentation_block(self):
        self.assertEqual(self.worker.SUPPORTED_FORMULAS[("insight_day", 7)], "hdbt_w_insight_v7")
        self.assertIn("worker_insight_decisions_v7", self.worker.DECISION_MODELS)
        self.assertIn("'insight_day/7'", self.worker.INSIGHT_INTEGRITY[7])
        self.assertIn("'presentation'", self.worker.INSIGHT_INTEGRITY[7])

    def test_insight_day_8_is_supported_and_needs_its_presentation_block(self):
        self.assertEqual(self.worker.SUPPORTED_FORMULAS[("insight_day", 8)], "hdbt_w_insight_v8")
        self.assertIn("worker_insight_decisions_v8", self.worker.DECISION_MODELS)
        self.assertIn("'insight_day/8'", self.worker.INSIGHT_INTEGRITY[8])
        self.assertIn("'presentation'", self.worker.INSIGHT_INTEGRITY[8])

    def test_readiness_7_is_supported_in_the_readiness_relation(self):
        self.assertEqual(self.worker.SUPPORTED_FORMULAS[("readiness", 7)], "hdbt_w_readiness")

    def test_readiness_8_is_supported_in_the_readiness_relation(self):
        self.assertEqual(self.worker.SUPPORTED_FORMULAS[("readiness", 8)], "hdbt_w_readiness")

    def test_readiness_9_is_supported_in_the_readiness_relation(self):
        self.assertEqual(self.worker.SUPPORTED_FORMULAS[("readiness", 9)], "hdbt_w_readiness")

    def test_mixed_insight_day_1_and_2_batch_publishes_both_with_their_own_schema(self):
        for n in range(3):
            self.receipt("insight_day", 1, f"2026-01-0{n + 1}", f"a{n}")
            self.receipt("insight_day", 2, f"2026-01-0{n + 1}", f"b{n}")
        self.assertEqual(self.replay(), "published")
        self.assertEqual(self.results(), {f"{p}{n}" for p in "ab" for n in range(3)})
        self.assertEqual(self.queue(), {})
        schemas = {h: s for h, s in self.sql("select input_hash, result->>'schema' from hdbt_decision_results")}
        self.assertEqual(schemas, {**{f"a{n}": "insight_day/1" for n in range(3)}, **{f"b{n}": "insight_day/2" for n in range(3)}})
        versions = {h: v for h, v in self.sql("select input_hash, formula_version from hdbt_decision_results")}
        self.assertEqual({h: v for h, v in versions.items() if h.startswith("b")}, {f"b{n}": 2 for n in range(3)})
        # one pass built both versions: a single dbt build saw all six receipts
        self.assertEqual([sorted(b) for b in self.builds], [[f"{p}{n}" for p in "ab" for n in range(3)]])

    def test_mixed_batch_is_split_per_version_group_before_limit(self):
        for n in range(3):
            self.receipt("insight_day", 1, f"2026-01-0{n + 1}", f"a{n}")
            self.receipt("insight_day", 2, f"2026-01-0{n + 1}", f"b{n}")
        self.assertEqual(self.replay(batch=2), "building")
        self.assertEqual(sorted(self.builds[0]), ["a0", "b0"])  # one of each version, not two of /1
        self.assertEqual(self.replay(batch=2), "building")
        self.assertEqual(sorted(self.builds[1]), ["a1", "b1"])

    def test_v2_result_naming_v1_schema_is_blocked(self):
        self.receipt("insight_day", 2, "2026-01-01", "b0")
        worker = self.worker
        real = self.fake_build()

        def build(config, schema, dates, attempt, target="aggregates"):
            real(config, schema, dates, attempt, target)
            conn = self.connect()
            conn.cursor().execute("update hdbt_w_insight_v2 set result=jsonb_set(result,'{schema}','\"insight_day/1\"')")
            conn.commit()

        with mock.patch.object(worker, "build", build), \
                mock.patch.object(worker, "insight_policy_rev", return_value=self.rev):
            worker.replay_decisions(self.conn, {}, self.schema, 10)
        self.assertEqual(self.queue(), {("insight_day", "2026-01-01", "b0"): "schema"})
        self.assertEqual(self.results(), set())

    # -- migration of a non-empty v29 tenant ------------------------------

    def test_v29_tenant_migration_keeps_queue_and_ignores_archive(self):
        self.sql(V29_TRIGGER)  # the state before the migration
        for metric, version in ARCHIVE:
            self.receipt(metric, version, "2026-01-01", f"{metric}-archive")
            self.receipt(metric, version, "2026-01-02", f"{metric}-archive-b")
        self.receipt("insight_day", 1, "2026-01-01", "i1")
        self.receipt("insight_day", 2, "2026-01-01", "i2-archive")
        self.receipt("readiness", 3, "2026-01-01", "r3")
        self.receipt("readiness", 4, "2026-01-01", "r4-archive")
        self.receipt("energy_bank", 4, "2026-01-01", "e4")
        self.receipt("energy_bank", 4, "2026-01-02", "e4-done")
        self.sql("""insert into hdbt_decision_results(metric,decision_key,input_hash,formula_version,result)
            values ('energy_bank','2026-01-02','e4-done',4,'{"echo":"e4-done"}')""")
        self.sql("delete from hdbt_decision_queue where input_hash='e4-done'")
        before = self.queue()
        self.assertEqual({h for _, _, h in before}, {"i1", "r3", "e4"})
        self.sql(SQL_FILE.read_text())  # the v30 migration, backfill included
        self.assertEqual(self.queue(), before)
        # the new trigger takes the next versions but still no archive receipts
        self.receipt("wake_segments", 2, "2026-01-03", "wake-new")
        self.receipt("personal_baseline", 1, "2026-01-03", "baseline-new")
        self.receipt("insight_day", 9, "2026-01-03", "i3-new")
        self.assertEqual({h for _, _, h in self.queue()}, {"i1", "r3", "e4", "i3-new"})
        self.assertEqual(self.replay(), "published")
        # energy_bank formula 5 replaced 4: the queued v4 receipt stays queued as unsupported, it is not recomputed.
        self.assertEqual(self.results() - {"e4-done"}, {"i1", "r3"})
        self.assertEqual(self.queue(), {("insight_day", "2026-01-03", "i3-new"): "unsupported_formula",
                                        ("energy_bank", "2026-01-01", "e4"): "unsupported_formula"})

    def test_backfill_queues_only_the_previous_pairs(self):
        self.sql("alter table hdbt_decision_inputs disable trigger hdbt_enqueue_decision")
        for metric, version in ARCHIVE + [("insight_day", 2), ("readiness", 4), ("readiness", 3), ("insight_day", 1)]:
            self.receipt(metric, version, "2026-01-01", f"{metric}-{version}")
        self.sql(SQL_FILE.read_text())
        self.assertEqual({h for _, _, h in self.queue()}, {"readiness-3", "insight_day-1"})


if __name__ == "__main__":
    unittest.main()
