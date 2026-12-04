"""Native stage-day model vs the independent verifier on archive provenance.

The pure verifier cases always run. The model parity case renders
native_sleep_stage_points_v1 and native_sleep_stage_day_v1 and runs them with
psql against a disposable database named by NATIVE_PARITY_DSN (synthetic
data in a temporary schema); it is skipped without that variable.
"""
import os
import subprocess
import unittest
from datetime import datetime, timezone
from pathlib import Path

from jinja2 import Environment, StrictUndefined

from semantic_inputs import prepare_sleep

PILOT = Path(__file__).resolve().parents[1]
SCHEMA = "native_provenance_fixture"
ZONE = "Europe/Belgrade"
# (date, source, metric, hours, origin, receipt content type)
ROWS = [
    ("2026-03-10 00:00:00 +0100", "Watch", "sleep_core", 0.5, "apple_health_xml", None),
    ("2026-03-10 01:00:00 +0100", "Watch", "sleep_core", 2.0, "apple_health_xml", None),
    ("2026-03-11 00:00:00 +0100", "Watch", "sleep_core", 0.5, "live", "apple-health-import"),
    ("2026-03-11 01:00:00 +0100", "Watch", "sleep_core", 2.0, "live", "apple-health-import; catalog=1"),
    ("2026-03-12 00:00:00 +0100", "Watch", "sleep_core", 4.0, "live", "application/json"),
]
EXPECTED = [("2026-03-12", "Watch", "sleep_core", 240.0)]


def verifier_rows():
    segments = [(d, s, m, h, o == "apple_health_xml" or (c or "").startswith("apple-health-import"))
                for d, s, m, h, o, c in ROWS]
    data = {"calendar": [], "completed_night_sleep": [], "segment": segments}
    return prepare_sleep(data, ZONE)[1]


def render(name, refs):
    env = Environment(undefined=StrictUndefined)
    text = (PILOT / "models" / (name + ".sql")).read_text()
    return env.from_string(text).render(
        config=lambda **_: "", var=lambda *_: True, ref=lambda model: refs[model],
        source=lambda _, table: f"{SCHEMA}.{table}", target={"schema": SCHEMA},
        adapter={"quote": lambda value: '"' + value + '"'})


class ArchiveProvenanceTests(unittest.TestCase):
    def test_verifier_treats_archive_midnight_as_interval(self):
        self.assertEqual(verifier_rows(), EXPECTED)

    def test_matched_night_retains_archive_midnight_interval(self):
        # A completed 2.5 h night that wakes on 2026-03-10 links to the XML
        # fragments; the midnight fragment must stay in the session with its
        # own start, end and stage instead of being consumed as a summary.
        segments = [(d, s, m, h, o == "apple_health_xml" or (c or "").startswith("apple-health-import"))
                    for d, s, m, h, o, c in ROWS]
        data = {"calendar": [("2026-03-10",)],
                "completed_night_sleep": [("2026-03-10", 2.5, "Watch", None, None, None, "complete", "plausible")],
                "segment": segments}
        intervals, _, reasons, _ = prepare_sleep(data, ZONE)
        self.assertEqual(reasons, {"matched_session": 1})
        utc = timezone.utc
        self.assertEqual(
            [(day, source, start, end, stage) for day, source, start, end, stage, *_ in intervals],
            [("2026-03-10", "Watch", datetime(2026, 3, 9, 23, 0, tzinfo=utc), datetime(2026, 3, 9, 23, 30, tzinfo=utc), "sleep_core"),
             ("2026-03-10", "Watch", datetime(2026, 3, 10, 0, 0, tzinfo=utc), datetime(2026, 3, 10, 2, 0, tzinfo=utc), "sleep_core")])

    def test_legacy_four_field_segments_unchanged(self):
        data = {"calendar": [], "completed_night_sleep": [],
                "segment": [r[:4] for r in ROWS]}
        days = {r[0] for r in prepare_sleep(data, ZONE)[1]}
        self.assertEqual(days, {"2026-03-10", "2026-03-11", "2026-03-12"})

    @unittest.skipUnless(os.environ.get("NATIVE_PARITY_DSN"), "NATIVE_PARITY_DSN not set")
    def test_native_model_matches_verifier(self):
        points = render("native_sleep_stage_points_v1", {})
        day = render("native_sleep_stage_day_v1", {"native_sleep_stage_points_v1": f"({points}) points_model"})
        values = ",".join(
            f"({i},'{d}','{s}','{m}',{h},'{o}',{('null' if c is None else i)})"
            for i, (d, s, m, h, o, c) in enumerate(ROWS, 1))
        receipts = ",".join(f"({i},'{c}')" for i, (*_, c) in enumerate(ROWS, 1) if c is not None)
        sql = f"""\\set ON_ERROR_STOP 1
begin;
create schema {SCHEMA};
create table {SCHEMA}.settings(key text,value text);
insert into {SCHEMA}.settings values ('timezone','{ZONE}');
create table {SCHEMA}.health_records(id bigint primary key,content_type text);
insert into {SCHEMA}.health_records values {receipts};
create table {SCHEMA}.metric_points(id bigint,date text,source text,metric_name text,qty real,
  origin text,health_record_id bigint,quality text default 'ok',units text default 'hr');
insert into {SCHEMA}.metric_points(id,date,source,metric_name,qty,origin,health_record_id) values {values};
select date||'|'||source||'|'||metric_name||'|'||observed_minutes from ({day}) d order by 1;
rollback;
"""
        out = subprocess.run(["psql", "-XAtq", os.environ["NATIVE_PARITY_DSN"]], input=sql,
                             text=True, capture_output=True, check=True).stdout
        model = [(d, s, m, float(v)) for d, s, m, v in (line.split("|") for line in out.split())]
        self.assertEqual(model, EXPECTED)
        self.assertEqual(model, verifier_rows())


if __name__ == "__main__":
    unittest.main()
