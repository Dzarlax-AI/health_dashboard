"""Build protocol Appendix A using only dates and receipt metadata."""
import argparse
from collections import Counter
from datetime import date, datetime, timedelta
import json
from pathlib import Path
import os
import statistics
import subprocess
from zoneinfo import ZoneInfo

TZ = ZoneInfo("Europe/Belgrade")
DAY = timedelta(days=1)


def days(start, end):
    for i in range((end - start).days + 1):
        yield start + i * DAY


def live_start(timely, through, first):
    if timely:
        for start in days(max(first, min(timely) - 4 * DAY), through - 13 * DAY):
            if sum(d in timely for d in days(start, start + 13 * DAY)) >= 10:
                return start
    raise ValueError("No qualifying 14-day window")


def windows(start, end, epochs):
    cursor = start
    for a, b in sorted(epochs):
        a, b = max(a, start), min(b or end, end)
        if b < a:
            continue
        if a != cursor:
            raise ValueError("Source epoch gap or overlap")
        n = (b - a).days + 1
        cursor = b + DAY
        if n < 84:
            yield "dev", a, b
            continue
        weeks = (3 * n + 69) // 70
        sunday = b - ((b.weekday() + 1) % 7) * DAY
        h = sunday - (7 * weeks - 1) * DAY
        yield "dev", a, h - 8 * DAY
        yield "buffer", h - 7 * DAY, h - DAY
        yield "H", h, sunday
        if sunday < b:
            yield "reserved", sunday + DAY, b
    if cursor != end + DAY:
        raise ValueError("Incomplete source epoch catalogue")


def morning(d, reports, deliveries):
    if d in reports:
        return "A", reports[d]
    if d in deliveries:
        return "B_delivery", deliveries[d]
    times = []
    for prev in days(d - 28 * DAY, d - DAY):
        if prev in reports and (prev.weekday() < 5) == (d.weekday() < 5):
            t = reports[prev].astimezone(TZ)
            times.append(t.hour * 3600 + t.minute * 60 + t.second + t.microsecond / 1e6)
    if not times:
        return "B_unknown", None
    t = datetime.combine(d, datetime.min.time(), TZ) + timedelta(seconds=statistics.median(times))
    return "B_median", t


# No outcome columns, identifiers, payloads or connection strings leave psql.
SQL = r"""
BEGIN TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY;
SET LOCAL search_path = pg_catalog, health;
SET LOCAL TIME ZONE 'Europe/Belgrade';
SET LOCAL statement_timeout = '90s';
SELECT count(*)=1 AND bool_and(schema_name='health' AND is_admin AND
 password_hash='stand-disabled-no-login') AND inet_server_addr() IS NULL AS safe
 FROM health_registry.users \gset
\if :safe
SELECT json_build_object('receipts',count(*),'first',min(received_at)::date,
 'last',max(received_at)::date,'imports',(select count(*) from import_runs),
 'first_point', (select min(left(date,10)) from metric_points),
 'unlinked_points', (select count(*) from metric_points where health_record_id is null),
 'zones_ok',(select bool_and(timezone='Europe/Belgrade') from report_history
 where kind='morning' and not is_preview)) FROM health_records;
SELECT json_build_object('received',received_at) FROM health_records ORDER BY received_at,id;
SELECT json_build_object('epoch',start_date,'end',end_date) FROM source_epochs
 WHERE kind='source_epoch' ORDER BY start_date;
SELECT json_build_object('report',local_date,'at',prepared_at) FROM
 (SELECT DISTINCT ON(local_date) local_date,prepared_at FROM report_history
 WHERE kind='morning' AND NOT is_preview ORDER BY local_date,revision,prepared_at) t;
SELECT json_build_object('delivery',right(delivery_key,10),'at',min(reserved_at))
 FROM notification_deliveries WHERE delivery_key ~ '^report:morning:[0-9]{4}-[0-9]{2}-[0-9]{2}$'
 GROUP BY delivery_key;
WITH receipts AS (
 SELECT received_at, payload::json AS body FROM health_records
 WHERE content_type NOT LIKE 'apple-health-import%' AND processing_kind <> 'history'
 AND received_at < (SELECT min(received_at)::date + :span FROM health_records)
), samples AS (
 SELECT received_at, left(p->>'date',10)::date AS d FROM receipts
 CROSS JOIN LATERAL json_array_elements(body->'data'->'metrics') m
 CROSS JOIN LATERAL json_array_elements(m->'data') p
 WHERE p->>'date' ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}'
)
SELECT DISTINCT jsonb_build_object('timely',d) FROM samples
 WHERE received_at >= d::timestamptz AND received_at <= (d+1)::timestamptz + interval '36 hours';
\else
SELECT 'unsafe';
\endif
ROLLBACK;
"""


def read_metadata(socket, port, span):
    if os.environ.get("APNS_RELAY_URL"):
        raise ValueError("Unset APNS_RELAY_URL for offline work")
    socket = socket.resolve(strict=True)
    if not (socket / f".s.PGSQL.{port}").is_socket():
        raise ValueError("Expected local stand socket")
    proc = subprocess.run(
        ["psql", "-XAtqw", "-v", "ON_ERROR_STOP=1", "-v", f"span={span}",
         "-h", str(socket), "-p", str(port), "-U", "postgres", "-d", "aistack"],
        input=SQL, text=True, capture_output=True, env={"PATH": "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"})
    if proc.returncode or proc.stdout.strip() == "unsafe":
        raise RuntimeError("Stand marker or metadata query failed; database diagnostics suppressed")
    return [json.loads(line) for line in proc.stdout.splitlines()]


def calendar(rows, snapshot):
    meta = rows[0]
    if not meta["zones_ok"] or meta["last"] != snapshot.isoformat():
        raise ValueError("Check snapshot date and report timezone")
    parse = date.fromisoformat
    timely = {parse(r["timely"]) for r in rows if "timely" in r}
    # A live interval cannot begin before the first receipt's local date.
    start = live_start(timely, snapshot, parse(meta["first"]))
    epochs = [(parse(r["epoch"]), parse(r["end"]) if r["end"] else None)
              for r in rows if "epoch" in r]
    def stamps(key):
        return {parse(r[key]): datetime.fromisoformat(r["at"]) for r in rows if key in r}
    reports, deliveries = stamps("report"), stamps("delivery")
    for label, a, b in windows(start, snapshot, epochs):
        for d in days(a, b):
            kind, at = morning(d, reports, deliveries)
            yield label, d, kind, at


def summary(rows, snapshot):
    entries = list(calendar(rows, snapshot))
    counts = Counter(kind for _, _, kind, _ in entries)
    hold = sum(label == "H" and kind == "A" for label, _, kind, _ in entries)
    start = entries[0][1]
    result = dict(rows[0], live_start=start, live_days=len(entries), levels=counts,
                  A_percent=round(100 * counts["A"] / len(entries), 2),
                  C_calendar_days=max(0, (start - date.fromisoformat(rows[0]["first_point"])).days),
                  H_A=hold, descriptive_only=hold < 56, periods=[])
    for label, d, kind, _ in entries:
        if not result["periods"] or result["periods"][-1]["split"] != label:
            result["periods"].append(dict(split=label, start=d, days=0, A=0))
        period = result["periods"][-1]
        period["end"] = d
        period["days"] += 1
        period["A"] += kind == "A"
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--socket", type=Path, required=True)
    parser.add_argument("--port", type=int, required=True)
    parser.add_argument("--snapshot", type=date.fromisoformat, required=True)
    args = parser.parse_args()
    rows = read_metadata(args.socket, args.port, 32)
    try:
        live_start({date.fromisoformat(r["timely"]) for r in rows if "timely" in r}, args.snapshot, date.fromisoformat(rows[0]["first"]))
    except ValueError:
        rows = read_metadata(args.socket, args.port, 100000)
    print(json.dumps(summary(rows, args.snapshot), default=str, sort_keys=True))
