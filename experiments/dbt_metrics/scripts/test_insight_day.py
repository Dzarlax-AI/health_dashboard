#!/usr/bin/env python3
"""Rule tests of the insight_* dbt models on synthetic receipts.

Needs a disposable PostgreSQL (set INSIGHT_TEST_DSN, default a local server on
127.0.0.1:55434 as user postgres), psycopg2 and dbt from the locked
environment. Builds worker_insight_decisions once for every synthetic case of
insight_day_cases.py and checks each published result. Also pins the grouped
baseline statistics to the personal_baseline_stats() formula.
"""

import json
import os
from pathlib import Path
import statistics
import subprocess
import sys
import tempfile

import psycopg2
from psycopg2.extensions import parse_dsn

import insight_day_cases as cases

PROJECT = Path(__file__).resolve().parents[1]
ROOT = PROJECT.parents[1]
SCHEMA = "insight_rules"
DSN = os.environ.get("INSIGHT_TEST_DSN", "postgresql://postgres@127.0.0.1:55434/postgres")


def run_dbt(directory):
    cfg = parse_dsn(DSN)
    profile = {
        "type": "postgres", "host": cfg.get("host", "127.0.0.1"), "port": int(cfg.get("port", 5432)),
        "user": cfg.get("user", "postgres"), "password": cfg.get("password", "x"),
        "dbname": cfg.get("dbname", "postgres"), "schema": SCHEMA, "threads": 1,
    }
    (directory / "profiles.yml").write_text(
        json.dumps({"health_dbt_metrics_pilot": {"target": "t", "outputs": {"t": profile}}}))
    dbt = Path(sys.executable).parent / "dbt"
    proc = subprocess.run(
        [str(dbt if dbt.exists() else "dbt"), "build", "--profiles-dir", str(directory), "--project-dir", str(PROJECT),
         "--target-path", str(directory / "target"), "--log-path", str(directory / "logs"),
         "--select", "worker_insight_decisions", "--vars", json.dumps({"hdbt_decision_worker": True})],
        capture_output=True, text=True,
        env=dict(os.environ, DBT_SEND_ANONYMOUS_USAGE_STATS="false", HOME=str(directory)),
    )
    if proc.returncode:
        print(proc.stdout[-4000:], proc.stderr[-2000:])
        raise SystemExit("dbt build failed")
    results = json.loads((directory / "target/run_results.json").read_text())["results"]
    assert {r["unique_id"].split(".")[-1] for r in results if r["status"] == "success"} == {"worker_insight_decisions"}, results


# The same file and digest as policyRevVectorYAML in presentation_test.go: Go and
# the worker must agree on policy_rev.
POLICY_REV_VECTOR = """models:
  - name: semantic_metric_presentation_v1
    config:
      meta:
        health_presentation:
          phrases: {a: "text <&> é"}
          insight_policy:
            version: 1
            z: 1.5
            ratio: 2.0
            enabled: true
            none: null
            name: "a<b&c"
            list: [{key: x, n: 3}, 0.6]
"""
POLICY_REV_DIGEST = "7d57401a14183b3d06eaa449c2e3e42d215f6eb95a1840516ec767f21770baff"


def check_policy_rev_vector():
    from tenant_aggregate_worker import insight_policy_revision

    assert insight_policy_revision(POLICY_REV_VECTOR.encode()) == POLICY_REV_DIGEST
    # texts outside insight_policy do not change it; a threshold does
    assert insight_policy_revision(POLICY_REV_VECTOR.replace("text <&> é", "other").encode()) == POLICY_REV_DIGEST
    assert insight_policy_revision(POLICY_REV_VECTOR.replace("z: 1.5", "z: 1.6").encode()) != POLICY_REV_DIGEST


def main():
    conn = psycopg2.connect(DSN)
    conn.autocommit = True
    cur = conn.cursor()
    cur.execute(f"drop schema if exists {SCHEMA} cascade; create schema {SCHEMA}; set search_path={SCHEMA},pg_catalog")
    cur.execute((ROOT / "internal/storage/sql/hdbt_decision_inputs.sql").read_text())
    all_cases = cases.cases()
    names = {}
    for name, inputs, _ in all_cases:
        cur.execute(cases.insert_receipt_sql(cases.sql_literal(inputs)))
        cur.execute("select input_hash from hdbt_decision_inputs where metric='insight_day' and inputs=%s::jsonb",
                    (json.dumps(inputs),))
        names.setdefault(cur.fetchone()[0], []).append(name)
    cur.execute("insert into hdbt_i_decisions select metric,decision_key,input_hash from hdbt_decision_inputs")
    # receipts of the same day share the decision key; the model is keyed by hash
    with tempfile.TemporaryDirectory(prefix="insight-rules-") as tmp:
        run_dbt(Path(tmp))
    cur.execute("select input_hash, result from hdbt_w_insight")
    published = {h: r for h, r in cur.fetchall()}
    failures = []
    for name, inputs, check in all_cases:
        h = next(h for h, ns in names.items() if name in ns)
        try:
            assert h in published, "no result"
            check(published[h])
        except Exception as error:  # report every failing case, not only the first
            failures.append(f"{name}: {type(error).__name__}: {error}")
    assert len(published) == len(names), (len(published), len(names))

    # The grouped statistics equal personal_baseline_stats() (median, MAD * 1.4826).
    cur.execute(
        """select sample_count, median, sd from (
            select count(*) sample_count, percentile_cont(.5) within group (order by v) median
            from unnest(%s::float8[]) v) m,
            lateral (select percentile_cont(.5) within group (order by abs(v - m.median)) * 1.4826 sd
                     from unnest(%s::float8[]) v) s""",
        ([55.0, 56.5, 54.0, 61.0, 56.0], [55.0, 56.5, 54.0, 61.0, 56.0]))
    n, median, sd = cur.fetchone()
    values = [55.0, 56.5, 54.0, 61.0, 56.0]
    assert (n, median) == (5, 56.0) and abs(sd - statistics.median(abs(v - 56.0) for v in values) * 1.4826) < 1e-9

    check_policy_rev_vector()
    cur.execute(f"drop schema {SCHEMA} cascade")
    if failures:
        print("\n".join(failures))
        raise SystemExit(f"{len(failures)} of {len(all_cases)} insight cases failed")
    print(f"PASS {len(all_cases)} insight_day cases ({len(published)} distinct receipts)")


if __name__ == "__main__":
    main()
