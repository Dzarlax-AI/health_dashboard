#!/usr/bin/env python3
"""Run the insight_day worker scenarios against a local disposable PostgreSQL.

The CI harness (check_tenant_aggregate_worker.py) needs Docker. This script
builds the same isolated tenant fixture on a local server (INSIGHT_TEST_DSN,
default 127.0.0.1:55434 as postgres, which creates and drops its own database)
and runs the deployable worker with --once, so the scenarios of
insight_day_cases.worker_scenarios can be checked without Docker.
"""

import json
import os
from pathlib import Path
import re
import secrets
import shutil
import subprocess
import sys
import tempfile
import uuid

import psycopg2
from psycopg2.extensions import parse_dsn

import insight_day_cases
from tenant_aggregate_worker import insight_policy_revision

PROJECT = Path(__file__).resolve().parents[1]
ROOT = PROJECT.parents[1]
WORKER = PROJECT / "scripts/tenant_aggregate_worker.py"
DSN = parse_dsn(os.environ.get("INSIGHT_TEST_DSN", "postgresql://postgres@127.0.0.1:55434/postgres"))
# Names are unique per run: the script drops only what it created itself, so a
# concurrent run or another fixture on the same server is never touched.
RUN = secrets.token_hex(4)
DB = f"insight_worker_{RUN}"
PILOT = f"pilot_dbt_{RUN}"  # the fixture's cluster-wide role, renamed for this run


def connect(dbname, user=None, password=None):
    return psycopg2.connect(host=DSN.get("host", "127.0.0.1"), port=DSN.get("port", 5432), dbname=dbname,
                            user=user or DSN.get("user", "postgres"), password=password or DSN.get("password"))


last = None
DEBUG_WRAPPER = """
import runpy, sys
def tracer(frame, event, arg):
    if event == "exception" and "tenant_aggregate_worker" in frame.f_code.co_filename and arg[0].__name__ not in ("StopIteration",):
        print("EXC", arg[0].__name__, str(arg[1])[:300], frame.f_lineno, file=sys.stderr)
    return tracer
sys.settrace(tracer)
path = sys.argv[1]
sys.argv = [path, "--once"]
runpy.run_path(path, run_name="__main__")
"""


created_logins = []


def main():
    admin = connect("postgres")
    admin.autocommit = True
    created = []  # objects of this run, dropped even when a scenario fails
    created_roles = created_logins  # tenant login roles, dropped after the database
    try:
        run(admin, created)
    finally:
        with admin.cursor() as cur:
            if "database" in created:
                cur.execute(f"drop database if exists {DB} with (force)")
            for role in created_roles:
                cur.execute(f'drop role if exists "{role}"')
            if "role" in created:
                cur.execute(f"drop role if exists {PILOT}")
        admin.close()
    print("PASS insight_day worker scenarios: publication, repeat, A-B-A, stale policy revision, malformed receipt, "
          "domain states, existing-decision parity, integrity classifier")


def run(admin, created):
    with admin.cursor() as cur:
        cur.execute(f"create database {DB}")
    created.append("database")
    su = connect(DB)
    su.autocommit = True
    tenant = uuid.uuid4()
    role = "health_t_" + tenant.hex
    password = secrets.token_hex(20)
    schema = "test_tenant"

    def sql(stmt, *, tenant_path=True):
        with su.cursor() as cur:
            cur.execute((f"set search_path={schema},pg_catalog;" if tenant_path else "") + stmt)
            if cur.description is None:
                return ""
            return "\n".join("|".join("" if v is None else json.dumps(v) if isinstance(v, (dict, list)) else str(v) for v in row) for row in cur.fetchall())

    created.append("role")  # the fixture creates PILOT; dropped after the database
    sql((PROJECT / "fixtures/schema.sql").read_text().replace("pilot_dbt", PILOT), tenant_path=False)
    created_logins.append(role)
    sql(f"""create role {role} login password '{password}'; create schema {schema} authorization {role};""",
        tenant_path=False)
    for original, tables in (("source_data", ("metric_points", "health_records")),
                             ("go_oracle", ("settings", "daily_scores", "hourly_metrics"))):
        for table in tables:
            sql(f"alter table {original}.{table} set schema {schema}; alter table {schema}.{table} owner to {role};"
                f"revoke all on {schema}.{table} from {PILOT}", tenant_path=False)
    worker_text = WORKER.read_text()
    import re
    digest = re.search(r'^SCHEMA_CHECKSUM = "([0-9a-f]{64})"$', worker_text, re.M).group(1)
    version = re.search(r"^SCHEMA_VERSION = (\d+)$", worker_text, re.M).group(1)
    sql(f"""set role {role};
        create table __tenant_identity(singleton boolean primary key,tenant_id uuid,schema_contract_version integer,schema_contract_checksum text);
        insert into __tenant_identity values(true,'{tenant}',{version},'{digest}');
        """ + (ROOT / "internal/storage/sql/hdbt_v17.sql").read_text()
        + (ROOT / "internal/storage/sql/hdbt_decision_inputs.sql").read_text())
    sql("""insert into metric_points(metric_name,date,source,qty) values
        ('step_count','2026-01-01 10:00:00 +0000','Apple Watch',10);
        insert into settings(key,value) values('_cache_maintenance_v1','{"version":1,"generation":1,"dirty":{}}');""")
    sql((PROJECT / "fixtures/tenant_step_accumulation.sql").read_text())
    sql("update hdbt_state set shadow_enabled=true")

    with tempfile.TemporaryDirectory(prefix="insight-worker-") as tmp:
        directory = Path(tmp)
        secret = directory / "dsn"
        secret.write_text(f"postgresql://{role}:{password}@{DSN.get('host', '127.0.0.1')}:{DSN.get('port', 5432)}/{DB}?sslmode=disable")
        secret.chmod(0o444)
        env = dict(os.environ, PATH=str(Path(sys.executable).parent) + os.pathsep + os.environ["PATH"], TMPDIR=str(directory), HEALTH_DBT_WORKER_ENABLED="true", HEALTH_DBT_TENANT_ID=str(tenant),
                   HEALTH_DBT_TENANT_SCHEMA=schema, HEALTH_DBT_BATCH_DAYS="16", HEALTH_DBT_TENANT_DSN_FILE=str(secret),
                   HEALTH_DBT_PARSE_CACHE_DIR="", HEALTH_DBT_DEBOUNCE_QUIET_SECONDS="0")

        # A worker of another policy revision: the same project with one
        # threshold of insight_policy changed (policy_rev covers that block only).
        other = directory / "other_revision"
        shutil.copytree(PROJECT, other / "dbt_metrics", ignore=shutil.ignore_patterns(
            "target", "logs", "dbt_packages", "__pycache__", "*.go", "testdata", "charts", ".venv"))
        yml = other / "dbt_metrics/models/metric_presentation.yml"
        text = yml.read_text()
        changed = re.sub(r"(?m)^(\s+)z: 1\.5$", r"\1z: 1.6", text, count=1)
        assert changed != text
        yml.write_text(changed)
        other_worker = other / "dbt_metrics/scripts/tenant_aggregate_worker.py"
        rev_b = insight_policy_revision(yml.read_bytes())
        assert rev_b != insight_policy_revision(text.encode())

        def worker(script=WORKER):
            cmd = [sys.executable, str(script), "--once"]
            if os.environ.get("INSIGHT_DEBUG"):  # print database errors the worker reduces to a category
                cmd = [sys.executable, "-c", DEBUG_WRAPPER, str(script)]
            proc = subprocess.run(cmd, env=env, text=True, capture_output=True, timeout=300)
            global last
            last = (proc.stdout, proc.stderr[-1500:])
            try:
                return json.loads(proc.stdout.strip().splitlines()[-1])["status"]
            except Exception:
                raise AssertionError(f"worker output: {proc.stdout!r} {proc.stderr[-500:]!r}")

        def require_status(want):
            got = worker()
            assert got == want, (want, got)

        def require_other_status(want):
            got = worker(other_worker)
            assert got == want, (want, got)

        seen = []
        for _ in range(8):  # bootstrap to idle
            seen.append(worker())
            if seen[-1] == "idle":
                break
        else:
            raise AssertionError(f"worker never became idle: {seen} {sql('select last_status from hdbt_state')} {last}")
        insight_day_cases.worker_scenarios(sql, require_status, worker_text, (rev_b, require_other_status))
    su.close()


if __name__ == "__main__":
    main()
