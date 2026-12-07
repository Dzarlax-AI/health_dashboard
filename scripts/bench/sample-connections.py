#!/usr/bin/env python3
"""Sample PostgreSQL backends of the tenant login while a worker runs (bench helper).

Usage: sample-connections.py HOST PORT DBNAME OUT.json [INTERVAL_SECONDS]
Stops on SIGTERM and writes the peak per application_name class and in total:
  control = health-dbt-worker (the poll's control connection), dbt = hdbt-run-* (dbt sessions),
  other = anything else of that login (cleanup reaper, status write); parallel workers are counted apart.
"""
import json
import signal
import sys
import time

import psycopg2

host, port, dbname, out = sys.argv[1:5]
interval = float(sys.argv[5]) if len(sys.argv) > 5 else 0.2
stop = False


def request_stop(*_):
    global stop
    stop = True


signal.signal(signal.SIGTERM, request_stop)
signal.signal(signal.SIGINT, request_stop)
conn = psycopg2.connect(host=host, port=int(port), dbname=dbname, user="postgres", application_name="bench-sampler")
conn.autocommit = True
cur = conn.cursor()
peak = {"control": 0, "dbt": 0, "other": 0, "total": 0, "parallel_workers": 0}
samples = 0
while not stop:
    # Parallel query workers do not take a max_connections slot (they use worker slots); count them apart.
    cur.execute("select application_name, backend_type from pg_stat_activity where usename like 'health\\_t\\_%'")
    now = {"control": 0, "dbt": 0, "other": 0, "parallel_workers": 0}
    for name, kind in cur.fetchall():
        if kind == "parallel worker":
            now["parallel_workers"] += 1
            continue
        key = "control" if name == "health-dbt-worker" else "dbt" if name.startswith("hdbt-run-") else "other"
        now[key] += 1
    now["total"] = now["control"] + now["dbt"] + now["other"]
    for key, value in now.items():
        peak[key] = max(peak[key], value)
    samples += 1
    time.sleep(interval)
json.dump({"samples": samples, "peak": peak}, open(out, "w"))
