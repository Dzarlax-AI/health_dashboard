"""Deterministic, synthetic Readiness HRV snapshots for the shadow pilot."""

import math
from datetime import date, timedelta


ANCHOR = date(2026, 11, 22)


def dated(values: list[float], *, gaps: set[int] | None = None, start: int = 0):
    gaps = gaps or set()
    offsets = (n for n in range(start, 30) if n not in gaps)
    pairs = [(ANCHOR - timedelta(days=next(offsets)), value) for value in values]
    return [day.isoformat() for day, _ in pairs], [value for _, value in pairs]


def case(name: str, values: list[float], *, reader: str = "history",
         gaps: set[int] | None = None, start: int = 0, state: str = "captured",
         evidence: bool = True, rhr: list[float] | None = None,
         sleep: list[float] | None = None, path: str | None = None,
         missing_anchor: bool = False, retained_candidates: list[float] | None = None,
         raw_today: bool = True, repair_today: bool = False):
    dates, values = dated(values, gaps=gaps, start=start)
    candidate_dates, candidate_values = dates, values
    if retained_candidates is not None:
        candidate_dates, candidate_values = dated(retained_candidates)
    if missing_anchor:
        dates, values = [], []
    return dict(snapshot_id=name, profile="synthetic", target_date=ANCHOR.isoformat(),
                reader=reader, reader_path=path or ("history" if reader == "history" else "morning_warm"),
                snapshot_state=state, evidence_present=evidence,
                dates=dates, values=values, candidate_dates=candidate_dates,
                candidate_values=candidate_values, raw_today=raw_today,
                repair_today=repair_today, rhr=rhr or [], sleep=sleep or [])


BASE = [55, 53, 51, 49, 47, 45, 43, 42, 48, 54, 50, 46, 52]
RHR = [59, 60, 61, 62, 61, 60, 59, 63, 65, 62, 64, 61, 66]
SLEEP = [7.4, 7.3, 7.6, 7.2, 7.1, 7.5, 7.4, 6.8, 7.0, 7.2, 6.9, 7.1, 6.7]


CASES = [
    case("eight_insufficient", BASE[:8]),
    case("nine_available", BASE[:9]),
    case("constant_baseline", [50] * 9),
    case("missing_target_day", BASE[:9], start=1, missing_anchor=True),
    case("interior_gap", BASE[:12], gaps={5}),
    case("before_late_correction", BASE),
    case("after_late_correction", [34, *BASE[1:]]),
    case("before_last_point_deletion", BASE[:9]),
    case("after_last_point_deletion", BASE[:8]),
    case("high_direction", [66, *BASE[1:]]),
    case("low_direction", [34, *BASE[1:]]),
    case("multi_component", BASE, rhr=RHR, sleep=SLEEP),
    case("morning_known_at_decision", BASE, reader="morning"),
    case("morning_cached_anchor", BASE, reader="morning", raw_today=False),
    case("morning_cold_known", BASE, reader="morning", path="morning_cold"),
    case("morning_missing_evidence", BASE, reader="morning", evidence=False),
    case("morning_unrecoverable", [], reader="morning", state="unrecoverable",
         retained_candidates=BASE),
    case("invalid_snapshot_state", [], reader="history", state="invalid",
         retained_candidates=BASE),
]

# The visible cached anchor is under repair. Its value must be suppressed;
# older cache rows stay available, while same-day evidence is absent.
repair = case("morning_repair_pending", BASE[1:], reader="morning", start=1,
              evidence=False, raw_today=False, repair_today=True)
repair["candidate_dates"], repair["candidate_values"] = dated(BASE)
CASES.append(repair)


def literal(value: object) -> str:
    if value is None:
        return "NULL"
    if isinstance(value, bool):
        return "true" if value else "false"
    if isinstance(value, (int, float)):
        if not math.isfinite(float(value)):
            raise ValueError("non-finite synthetic input")
        return str(value)
    return "'" + str(value).replace("'", "''") + "'"


def snapshot_fixture_sql() -> str:
    statements = ["""CREATE TABLE source_data.readiness_hrv_snapshot_inputs (
 snapshot_id text NOT NULL, profile text NOT NULL, target_date text NOT NULL,
 reader text NOT NULL, reader_path text NOT NULL, snapshot_state text NOT NULL,
 observed_date text, raw_ms double precision, cached_ms double precision,
 repair_pending boolean NOT NULL, cache_row_eligible boolean NOT NULL,
 evidence_present boolean NOT NULL
);"""]
    columns = ("snapshot_id", "profile", "target_date", "reader", "reader_path",
               "snapshot_state", "observed_date", "raw_ms", "cached_ms",
               "repair_pending", "cache_row_eligible", "evidence_present")
    for item in CASES:
        rows = zip(item["candidate_dates"], item["candidate_values"], strict=True)
        rows = list(rows) or [(None, None)]
        for day, value in rows:
            warm = item["reader_path"] == "morning_warm"
            is_today = day == item["target_date"]
            vals = (item["snapshot_id"], item["profile"], item["target_date"],
                    item["reader"], item["reader_path"], item["snapshot_state"],
                    day, value if not warm or (is_today and item["raw_today"]) else None,
                    value if warm else None, is_today and item["repair_today"],
                    warm, item["evidence_present"])
            statements.append("INSERT INTO source_data.readiness_hrv_snapshot_inputs (" +
                              ",".join(columns) + ") VALUES (" +
                              ",".join(literal(v) for v in vals) + ");")
    statements.append("GRANT SELECT ON source_data.readiness_hrv_snapshot_inputs TO pilot_dbt;")
    return "\n".join(statements)
