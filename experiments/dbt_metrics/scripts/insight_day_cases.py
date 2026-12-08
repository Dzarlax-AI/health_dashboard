"""Synthetic insight_day/1 receipts and the rules they must produce.

Shared by test_insight_day.py (direct dbt run on a disposable PostgreSQL) and
check_tenant_aggregate_worker.py (published by the deployable worker). All data
is synthetic: a deterministic repeating wobble around a base value, so every
personal norm has a known median and a small, non-zero spread.

Series items are [date, value] pairs, newest day last. Day offsets count back
from the receipt day: 0 is the day itself.
"""

from datetime import date, timedelta
import json
from pathlib import Path

DAY = date(2026, 6, 15)
WOBBLE = [0.0, 0.6, -0.6, 1.0, -1.0, 0.3, -0.3]

# base value and wobble amplitude of each tile series. The usual range of each
# tile is its policy minimum (min_delta) around the base value, except
# respiratory rate (about 0.53).
BASE = {
    "resting_hr": (56.0, 1.0),
    "hrv": (45.0, 2.0),
    "respiratory_rate": (15.0, 0.4),
    "wrist_temp": (35.8, 0.1),
    "spo2": (97.0, 0.6),
    "sleep_duration": (7.5, 0.3),
}
TILES = list(BASE)
EXPECTED_ORDER = ["resting_hr", "hrv", "respiratory_rate", "wrist_temp", "spo2", "sleep_duration"]
POLICY_REV = "a" * 64


NIGHT_KEYS = ("respiratory_rate", "spo2")


def night_points(items):
    """Raw points of the main-sleep night window; the mean per night is dbt's job.
    Each night gets three points around its value (mean preserved)."""
    return [[d, v + delta] for d, v in items for delta in (-0.2, 0.0, 0.2)]


def day_text(offset, today=DAY):
    return (today - timedelta(days=offset)).isoformat()


def series(key, overrides=None, omit=(), start=None, end=0, today=DAY, wobble=None):
    """Series of one tile for D-44..D with the given offset overrides.

    start/end are offsets (default 44 and 0); omit lists offsets with no item.
    start and end may be callables of the offset to build a level shift.
    """
    base, amp = BASE[key]
    overrides = overrides or {}
    out = []
    for offset in range(44 if start is None else start, end - 1, -1):
        if offset in omit:
            continue
        if offset in overrides:
            value = overrides[offset]
        elif callable(base):
            value = base(offset)
        else:
            value = base + (WOBBLE[offset % 7] if wobble is None else wobble) * amp
        out.append([day_text(offset, today), round(value, 3)])
    return out


def level_shift(key, before, after, at):
    """Series whose level is `before` for offsets >= at and `after` for the days since."""
    _, amp = BASE[key]
    return series(key, overrides={o: (before if o >= at else after) + WOBBLE[o % 7] * amp for o in range(45)})


def shown(offset, finding_key, direction, kind="signal", today=DAY):
    return {"date": day_text(offset, today), "finding_key": finding_key, "direction": direction, "kind": kind}


def receipt(
    over=None,
    series_over=None,
    sleep_nights_omit=(),
    mode="moderate",
    readiness=74,
    energy=True,
    shown_items=(),
    today=DAY,
    wake=450,
    need=8.0,
    policy_rev=POLICY_REV,
    omit=None,
):
    """Inputs of one insight_day/1 receipt. `over` maps tile -> {offset: value};
    `series_over` maps tile -> a complete series (replaces the generated one);
    `omit` maps tile -> offsets without an item."""
    over = over or {}
    omit = omit or {}
    built = {}
    for key in TILES:
        if series_over and key in series_over:
            built[key] = series_over[key]
        else:
            built[key] = series(key, over.get(key), omit.get(key, ()), today=today)
    nights = [d for d, _ in built["sleep_duration"] if d not in {day_text(o, today) for o in sleep_nights_omit}]
    inputs = {
        "date": today.isoformat(),
        "policy_rev": policy_rev,
        "mode": mode,
        "readiness": readiness,
        "illness_confidence": "none",
        "energy": {"eod": 61.0, "capacity": 100.0} if energy else None,
        "series": {k: v for k, v in built.items() if k not in NIGHT_KEYS},
        "night_points": {k: night_points(v) for k, v in built.items() if k in NIGHT_KEYS},
        "sleep_nights": nights,
        "typical_wake_min": wake,
        "sleep_need_h": need,
        "sleep_need_basis": "goal",
        "shown": list(shown_items),
    }
    if mode is None:
        del inputs["mode"]
    if wake is None:
        inputs["typical_wake_min"] = None
    return inputs


def input_hash_sql(placeholder="%s", version=1):
    return f"encode(sha256(convert_to(jsonb_build_array({version}, {placeholder}::jsonb)::text,'UTF8')),'hex')"


def insert_receipt_sql(inputs_json_sql, version=1):
    """SQL inserting one receipt; the Go writer's hash and the authority result."""
    return f"""insert into hdbt_decision_inputs(metric,decision_key,input_hash,captured_at,formula_version,inputs,result)
        select 'insight_day', i->>'date', {input_hash_sql('i', version)}, now(), {version}, i, '{{"authority":"dbt"}}'::jsonb
        from (select {inputs_json_sql}::jsonb i) x on conflict do nothing"""


def v2_receipt(inputs):
    """The insight_day/2 receipt of the same facts as a /1 receipt: the calculated
    sleep need and typical wake time are replaced by their raw inputs (the need
    as the goal, the wake time as eight identical local wake minutes), so dbt
    must reproduce what /1 echoed."""
    out = {k: v for k, v in inputs.items() if k not in ("typical_wake_min", "sleep_need_h", "sleep_need_basis")}
    today = date.fromisoformat(inputs["date"]) if isinstance(inputs.get("date"), str) and len(inputs["date"]) == 10 else None
    if inputs.get("sleep_need_h") is not None:
        out["sleep_goal_h"] = inputs["sleep_need_h"]
    if inputs.get("typical_wake_min") is not None and today is not None:
        out["wake_times"] = [{"date": (today - timedelta(days=i)).isoformat(), "minutes": inputs["typical_wake_min"]}
                             for i in range(1, 9)]
    return out


def sleep_history(today, minutes, status="available", finalization="final", source="watch", epoch="1", algorithm="v1"):
    """Nights of D-30..D-1 of the /2 receipt; minutes maps the offset to minutes asleep."""
    return [{"date": day_text(o, today), "hours": m / 60, "status": status, "finalization": finalization,
             "source": source, "epoch": epoch, "algorithm": algorithm} for o, m in sorted(minutes.items(), reverse=True)]


def sql_literal(inputs):
    return "'" + json.dumps(inputs, sort_keys=True).replace("'", "''") + "'"


# ---------------------------------------------------------------- scenarios
# Each case is (name, inputs, check). A check receives the published result.


def finding(result, key):
    for item in result["findings"]:
        if item["finding_key"] == key:
            return item
    raise AssertionError(f"finding {key} not in {[f['finding_key'] for f in result['findings']]}")


def keys(result, section="findings"):
    return [item["finding_key"] for item in result[section]]


def tile(result, key):
    for item in result["monitor"]:
        if item["key"] == key:
            return item
    raise AssertionError(key)


def domain(result, key):
    for item in result["domains"]:
        if item["key"] == key:
            return item
    raise AssertionError(key)


def check_usual(r, rev=None):
    assert [t["key"] for t in r["monitor"]] == EXPECTED_ORDER, r["monitor"]
    assert all(t["state"] == "usual" and t["state_reason"] is None for t in r["monitor"]), r["monitor"]
    assert r["findings"] == [] and r["lines"] == [] and r["omitted"] == []
    assert [(d["key"], d["state"]) for d in r["domains"]] == [("recovery", "usual"), ("sleep", "usual"), ("energy", "usual")]
    assert r["all_usual"] is True
    v = r["verdict"]
    assert v["state"] == "ready" and v["mode"] == "moderate" and v["readiness_echo"] == 74
    assert v["reason_key"] == "verdict.reason.all_usual" and "reason_finding_id" not in v
    assert v["action_id"] == "moderate_activity"
    assert v["title_keys"] == {
        "morning": "verdict.moderate.morning", "day": "verdict.moderate.day", "evening": "verdict.moderate.evening"}
    assert r["policy_rev"] == (rev or POLICY_REV) and r["schema"] == "insight_day/1"
    assert r["evening"] == {"wake_min": 450, "bedtime_min": 1395, "sleep_need_h": 8.0, "basis": "goal"}, r["evening"]
    rhr = tile(r, "resting_hr")
    assert rhr["unit"] == "bpm" and rhr["as_of"] == day_text(0) and rhr["explanation_key"] == "resting_hr"
    assert rhr["usual_low"] == 54.0 and rhr["usual_high"] == 58.0, rhr
    assert tile(r, "respiratory_rate").get("explanation_key") is None


def check_signal(key, direction, action="easy_day", novelty="new", also=()):
    def check(r):
        f = finding(r, f"{key}_{direction}")
        assert keys(r) == [f"{key}_{direction}", *also], keys(r)
        assert f["kind"] == "signal" and f["direction"] == direction and f["rank"] == 1
        assert f["novelty"] == novelty and f["action"] == action and f["metrics"] == [key]
        assert f["text_key"] == f"insight.{key}_{direction}." + ("full" if novelty == "new" else "short")
        assert r["verdict"]["reason_finding_id"] == f"{key}_{direction}"
        assert r["verdict"]["reason_key"] == f"verdict.reason.{key}_{direction}"
        assert r["verdict"]["action_id"] == action
        assert domain(r, "recovery") == {"key": "recovery", "state": "shown", "finding_key": f"{key}_{direction}"}
        assert r["all_usual"] is False

    return check


def check_one_day_above(r):
    assert r["findings"] == [], r["findings"]
    assert tile(r, "resting_hr")["state"] == "above"
    # A deviation without a card is never "as usual".
    assert domain(r, "recovery") == {"key": "recovery", "state": "deviation"} and r["all_usual"] is False
    assert r["verdict"]["reason_key"] == "verdict.reason.mode_only"
    assert r["verdict"]["action_id"] == "moderate_activity"


def check_strain(r):
    assert keys(r) == ["recovery_strain"], keys(r)
    f = finding(r, "recovery_strain")
    assert f["kind"] == "combined" and f["direction"] == "mixed" and f["action"] == "easy_day"
    assert f["metrics"] == ["resting_hr", "hrv"] and "safety" not in f


def check_illness(r):
    assert keys(r) == ["illness_like"], keys(r)
    f = finding(r, "illness_like")
    assert f["kind"] == "combined" and f["safety"] is True and f["action"] == "rest_day" and f["rank"] == 1
    assert f["values"] == {"categories": ["autonomic", "respiratory"]}, f["values"]
    assert r["verdict"]["reason_key"] == "verdict.reason.illness_like" and r["verdict"]["action_id"] == "rest_day"


def check_sleep_debt(r):
    f = finding(r, "sleep_debt_3n")
    assert f["kind"] == "multiday" and f["direction"] == "below" and f["action"] == "earlier_bedtime"
    assert f["values"] == {"total_min": -252}, f["values"]
    assert f["norm"]["median_h"] == 7.5 and f["explanation_key"] == "sleep_duration"
    assert domain(r, "sleep") == {"key": "sleep", "state": "shown", "finding_key": "sleep_debt_3n"}
    assert r["verdict"]["action_id"] == "earlier_bedtime"


def check_exact_debt(r):
    f = finding(r, "sleep_debt_3n")
    assert f["values"] == {"total_min": -120} and f["norm"]["median_h"] == 7.6, f
    assert f["rank"] == 1 and f["action"] == "earlier_bedtime"


def check_none(r):
    assert r["findings"] == [] and r["lines"] == []


def check_positive(key, direction, now, before):
    def check(r):
        f = finding(r, key)
        assert f["kind"] == "trend_positive" and f["direction"] == direction and f["action"] == "none"
        assert f["text_key"] == f"insight.{key}.full"
        assert abs(f["values"]["now"] - now) <= 0.5 and abs(f["values"]["before"] - before) <= 1.5, f["values"]
        v = r["verdict"]
        # A positive never becomes the reason for the day; the mode acts.
        assert "reason_finding_id" not in v and v["reason_key"] == "verdict.reason.mode_only", v
        assert v["action_id"] == "moderate_activity"

    return check


WEEK_SHIFT_ORACLE = Path(__file__).resolve().parents[1] / "fixtures" / "week_shift_oracle.json"


def week_shift_cases():
    """Replays the scenarios of the Go oracle (internal/health/week_shift_oracle_test.go:
    the former briefing alerts for breathing and wrist temperature) through the
    dbt models: the week-shift finding of the metric must be present exactly when
    the oracle fired, in the oracle's direction. The finding may be a card, the
    chronic line or omitted by the card limit; all three mean "fired"."""
    doc = json.loads(WEEK_SHIFT_ORACLE.read_text())
    assert doc["day"] == DAY.isoformat()
    out = []
    for sc in doc["scenarios"]:
        metric = sc["metric"]
        points = sorted(sc["points"], key=lambda p: -p[0])
        inputs = receipt(series_over={metric: [[day_text(int(o)), v] for o, v in points]})
        key = f"{metric}_week_shift"

        def check(r, key=key, fires=sc["fires"], direction=sc.get("direction"), name=sc["name"]):
            found = [i for sec in ("findings", "lines", "omitted") for i in r[sec] if i["finding_key"] == key]
            assert bool(found) == fires, (name, "oracle fires" if fires else "oracle silent", found)
            if fires:
                assert len(found) == 1 and found[0]["direction"] == direction and found[0]["kind"] == "multiday", (name, found)
                for f in r["findings"]:
                    if f["finding_key"] == key:
                        assert f["text_key"] == f"insight.{key}.full" and f["action"] == "easy_day" and "safety" not in f, f

        out.append(("week_shift/" + sc["name"], inputs, check))
    return out


def cases():
    out = []

    def add(name, inputs, check):
        out.append((name, inputs, check))

    add("usual_day", receipt(), check_usual)
    # --- night-window vitals: dbt averages the raw points of each night
    uneven = receipt()
    days = {day_text(0), day_text(1)}
    points = [p for p in uneven["night_points"]["respiratory_rate"] if p[0] not in days]
    for day in days:
        points += [[day, 16.0], [day, 17.2], [day, 17.4]]
    points += [["not-a-date", 99], [day_text(0), "x"], "junk"]
    uneven["night_points"]["respiratory_rate"] = points

    def check_night_mean(r):
        t = tile(r, "respiratory_rate")
        assert t["value"] == 16.9, t
        assert keys(r) == ["respiratory_rate_above"], keys(r)

    add("night_points_are_averaged_in_dbt", uneven, check_night_mean)
    # --- signals
    add("rhr_two_days_above", receipt(over={"resting_hr": {0: 66.0, 1: 66.0}}), check_signal("resting_hr", "above"))
    add("rhr_one_day_above", receipt(over={"resting_hr": {0: 66.0}}), check_one_day_above)
    # HRV above the usual range for one day: no rule produces a card, so the domain is a
    # "deviation" (told by its tile), never an "omitted" domain with nothing in it.
    add("hrv_one_day_above", receipt(over={"hrv": {0: 56.0}}), check_one_day_hrv_above)
    add("hrv_two_days_below",receipt(over={"hrv": {0: 36.0, 1: 36.0}}), check_signal("hrv", "below"))
    add("resp_two_days_above", receipt(over={"respiratory_rate": {0: 16.6, 1: 16.6}}), check_signal("respiratory_rate", "above"))
    add("spo2_two_days_below", receipt(over={"spo2": {0: 94.0, 1: 94.0}}), check_signal("spo2", "below"))
    # the two hot days also move the week far outside the tight wrist baseline: the week shift
    # (the former alert) ranks after the signal
    add("temp_two_days_above", receipt(over={"wrist_temp": {0: 36.6, 1: 36.6}}),
        check_signal("wrist_temp", "above", also=("wrist_temp_week_shift",)))
    add("rhr_improving_is_not_a_finding", receipt(over={"resting_hr": {0: 50.0, 1: 50.0}}), lambda r: (
        check_none(r), tile(r, "resting_hr")["state"] == "below" or (_ for _ in ()).throw(AssertionError("tile"))))
    # --- combined
    add("recovery_strain", receipt(over={"resting_hr": {0: 66.0}, "hrv": {0: 36.0}}), check_strain)
    add("recovery_strain_suppresses_signals", receipt(
        over={"resting_hr": {0: 66.0, 1: 66.0}, "hrv": {0: 36.0, 1: 36.0}}), check_strain)
    add("illness_two_categories_two_days", receipt(
        over={"resting_hr": {0: 66.0, 1: 66.0}, "respiratory_rate": {0: 16.6, 1: 16.6}}), check_illness)
    add("illness_needs_yesterday", receipt(
        over={"resting_hr": {0: 66.0}, "respiratory_rate": {0: 16.6}}), lambda r: (
        check_none(r), domain(r, "recovery")["state"] == "deviation" or (_ for _ in ()).throw(AssertionError("domain"))))
    # Today's two categories and yesterday's two other ones still count.
    add("illness_categories_may_differ_by_day", receipt(
        over={"resting_hr": {0: 66.0}, "respiratory_rate": {0: 16.6}, "spo2": {1: 94.0}, "wrist_temp": {1: 36.6}}), check_illness_other)
    # --- multi-day sleep
    add("sleep_debt", receipt(over={"sleep_duration": {0: 6.0, 1: 6.0, 2: 6.3}}), check_sleep_debt)
    add("sleep_debt_one_short_night", receipt(over={"sleep_duration": {0: 5.0, 1: 7.6, 2: 7.6}}), lambda r: (
        check_none(r), tile(r, "sleep_duration")["state"] == "below" or (_ for _ in ()).throw(AssertionError("tile"))))
    add("sleep_debt_night_not_comparable", receipt(
        over={"sleep_duration": {0: 6.0, 1: 6.0, 2: 6.3}}, sleep_nights_omit=(1,)), check_none)
    # exactly 120 minutes (7.6 h baseline; 6.9 + 6.9 + 7.0 h): float8 sums give
    # -119.99999999999989, the cutoff is inclusive at 0.1 minute
    exact = receipt(series_over={"sleep_duration": series("sleep_duration", overrides={
        **{o: 7.6 for o in range(3, 45)}, 0: 6.9, 1: 6.9, 2: 7.0})})
    add("sleep_debt_exact_cutoff", exact, check_exact_debt)
    shy = receipt(series_over={"sleep_duration": series("sleep_duration", overrides={
        **{o: 7.6 for o in range(3, 45)}, 0: 6.9, 1: 6.9, 2: 7.01})})
    add("sleep_debt_just_below_cutoff", shy, check_none)
    add("sleep_debt_below_threshold", receipt(over={"sleep_duration": {0: 7.0, 1: 7.0, 2: 6.8}}), check_none)
    # --- positive trends: a level shift 25 days ago, still holding on each of the last 7 days
    add("hrv_trend_up", receipt(series_over={"hrv": level_shift("hrv", 40.0, 48.0, 25)}), check_positive(
        "hrv_trend_up_good", "above", 48.0, 40.0))
    add("rhr_trend_down", receipt(series_over={"resting_hr": level_shift("resting_hr", 62.0, 55.0, 25)}), check_positive(
        "resting_hr_trend_up_good", "below", 55.0, 62.0))
    add("trend_suppressed_by_low_readiness", receipt(
        series_over={"hrv": level_shift("hrv", 40.0, 48.0, 25)}, readiness=55), check_none)
    add("trend_suppressed_by_rest_mode", receipt(
        series_over={"hrv": level_shift("hrv", 40.0, 48.0, 25)}, mode="rest"), check_none)
    add("trend_cooldown", receipt(
        series_over={"hrv": level_shift("hrv", 40.0, 48.0, 25)},
        shown_items=[shown(5, "hrv_trend_up_good", "above", "trend_positive")]), check_none)
    add("trend_after_cooldown", receipt(
        series_over={"hrv": level_shift("hrv", 40.0, 48.0, 25)},
        shown_items=[shown(7, "hrv_trend_up_good", "above", "trend_positive")]), check_positive(
        "hrv_trend_up_good", "above", 48.0, 40.0))
    add("trend_not_held_on_last_days", receipt(series_over={"hrv": level_shift("hrv", 40.0, 48.0, 6)}), check_none)
    add("trend_not_with_signal", receipt(
        series_over={"hrv": level_shift("hrv", 40.0, 48.0, 25)}, over={"resting_hr": {0: 66.0, 1: 66.0}}), check_signal(
        "resting_hr", "above"))
    add("trend_few_samples", receipt(series_over={"hrv": level_shift("hrv", 40.0, 48.0, 25)[-12:]}), check_none)
    add("both_trends_one_shown", receipt(series_over={
        "hrv": level_shift("hrv", 40.0, 48.0, 25), "resting_hr": level_shift("resting_hr", 62.0, 55.0, 25)}), check_two_trends)
    # --- novelty
    add("signal_second_day_is_short", receipt(
        over={"resting_hr": {0: 66.0, 1: 66.0}}, shown_items=[shown(1, "resting_hr_above", "above")]),
        check_signal("resting_hr", "above", novelty="repeat"))
    add("signal_in_cooldown_is_repeat", receipt(
        over={"resting_hr": {0: 66.0, 1: 66.0}}, shown_items=[shown(3, "resting_hr_above", "above")]),
        check_signal("resting_hr", "above", novelty="repeat"))
    add("signal_after_cooldown_is_new", receipt(
        over={"resting_hr": {0: 66.0, 1: 66.0}}, shown_items=[shown(4, "resting_hr_above", "above")]),
        check_signal("resting_hr", "above"))
    add("signal_other_direction_is_new", receipt(
        over={"resting_hr": {0: 66.0, 1: 66.0}}, shown_items=[shown(1, "resting_hr_above", "below")]),
        check_signal("resting_hr", "above"))
    add("chronic_signal_is_a_line", receipt(
        over={"resting_hr": {0: 66.0, 1: 66.0}},
        shown_items=[shown(1, "resting_hr_above", "above"), shown(2, "resting_hr_above", "above"),
                     shown(3, "resting_hr_above", "above"), shown(4, "resting_hr_above", "above")]), check_chronic)
    add("shown_outside_window_ignored", receipt(
        over={"resting_hr": {0: 66.0, 1: 66.0}}, shown_items=[shown(20, "resting_hr_above", "above")]),
        check_signal("resting_hr", "above"))
    add("illness_never_chronic", receipt(
        over={"resting_hr": {0: 66.0, 1: 66.0}, "respiratory_rate": {0: 16.6, 1: 16.6}},
        shown_items=[shown(k, "illness_like", "mixed", "combined") for k in range(1, 6)]), check_illness_repeat)
    add("two_chronic_one_line", receipt(
        over={"resting_hr": {0: 66.0, 1: 66.0}, "sleep_duration": {0: 6.0, 1: 6.0, 2: 6.3}},
        shown_items=[shown(k, "resting_hr_above", "above") for k in (1, 2, 3)]
        + [shown(k, "sleep_debt_3n", "below", "multiday") for k in (1, 2, 3)]), check_two_chronic)
    add("signal_and_sleep_debt_together", receipt(
        over={"resting_hr": {0: 66.0, 1: 66.0}, "sleep_duration": {0: 6.0, 1: 6.0, 2: 6.3}}), check_signal_and_debt)
    # --- states of data
    add("hrv_few_samples", receipt(series_over={"hrv": series("hrv", start=12)}), check_few_samples)
    add("constant_series_zero_spread", receipt(series_over={"resting_hr": series("resting_hr", wobble=0.0)}), check_zero_spread)
    add("no_value_today", receipt(omit={"spo2": (0,)}), check_no_value)
    add("temperature_gaps", receipt(omit={"wrist_temp": (0, 1, 2, 3)}), check_temp_gap)
    add("temperature_first_reading", receipt(series_over={"wrist_temp": [[day_text(0), 36.4]]}), check_temp_no_baseline("few_samples"))
    add("temperature_last_known_without_baseline",
        receipt(series_over={"wrist_temp": [[day_text(3), 36.4], [day_text(2), 36.5]]}), check_temp_no_baseline("no_value_today"))
    add("temperature_is_absolute", receipt(over={"wrist_temp": {0: 35.4}}), check_temp_absolute)
    add("implausible_jump", receipt(over={"hrv": {0: 8.0}}), check_implausible)
    add("jump_confirmed_next_day_not_a_signal_yet", receipt(over={"hrv": {0: 8.0, 1: 8.0}}), check_confirmed_jump)
    add("no_night_waits_for_sleep", receipt(omit={"sleep_duration": (0,)}), check_no_night)
    # a number-typed receipt value next to a string is read as no value
    # instead of failing the cast of the whole batch
    texty = receipt()
    texty["series"]["hrv"][-1] = [day_text(0), "unknown"]
    add("string_value_is_no_value", texty, lambda r: (
        tile(r, "hrv")["state_reason"] == "no_value_today" or (_ for _ in ()).throw(AssertionError(tile(r, "hrv")))))
    add("night_not_comparable", receipt(sleep_nights_omit=tuple(range(0, 45))), check_night_not_comparable)
    add("no_pulse_no_hrv_stale_watch", receipt(omit={"resting_hr": (0,), "hrv": (0,)}), check_stale)
    add("energy_missing_is_not_usual", receipt(energy=False), check_no_energy)
    add("mode_push_hard_action", receipt(mode="push_hard"), lambda r: (
        r["verdict"]["action_id"] == "keep_intensity" or (_ for _ in ()).throw(AssertionError(r["verdict"]))))
    add("mode_unknown", receipt(mode=None, readiness=None), check_unknown_mode)
    add("evening_rounding", receipt(wake=465, need=7.75), lambda r: (
        r["evening"]["bedtime_min"] == 1425 or (_ for _ in ()).throw(AssertionError(r["evening"]))))
    add("evening_needs_wake_time", receipt(wake=None), lambda r: (
        r["evening"] is None or (_ for _ in ()).throw(AssertionError(r["evening"]))))
    out += week_shift_cases()
    return out


def check_illness_other(r):
    f = finding(r, "illness_like")
    assert f["values"] == {"categories": ["autonomic", "respiratory"]}, f["values"]
    assert keys(r) == ["illness_like"]


def check_two_trends(r):
    positives = [f for f in r["findings"] if f["kind"] == "trend_positive"]
    assert [f["finding_key"] for f in positives] == ["hrv_trend_up_good"], keys(r)
    assert [o["finding_key"] for o in r["omitted"]] == ["resting_hr_trend_up_good"], r["omitted"]
    # An omitted finding keeps its domain from being called usual.
    assert domain(r, "recovery")["state"] == "shown"


def check_chronic(r):
    assert r["findings"] == [], r["findings"]
    assert r["lines"] == [{
        "finding_key": "resting_hr_above", "kind": "signal", "direction": "above",
        "metrics": ["resting_hr"], "novelty": "chronic", "streak": 4}], r["lines"]
    assert domain(r, "recovery") == {"key": "recovery", "state": "omitted", "finding_key": "resting_hr_above"}
    assert r["all_usual"] is False and r["verdict"]["reason_key"] == "verdict.reason.mode_only"
    assert "reason_finding_id" not in r["verdict"]


def check_illness_repeat(r):
    f = finding(r, "illness_like")
    assert f["novelty"] == "repeat" and f["safety"] is True and f["rank"] == 1 and r["lines"] == []


def check_two_chronic(r):
    assert r["findings"] == []
    assert len(r["lines"]) == 1 and len(r["omitted"]) == 1, (r["lines"], r["omitted"])
    assert {r["lines"][0]["finding_key"], r["omitted"][0]["finding_key"]} == {"resting_hr_above", "sleep_debt_3n"}
    assert domain(r, "recovery")["state"] == "omitted" and domain(r, "sleep")["state"] == "omitted"


def check_signal_and_debt(r):
    # severity 64 (debt) against 40 + 5 * |z| (signal): the larger score ranks first
    pairs = [(f["finding_key"], f["rank"]) for f in r["findings"]]
    assert pairs == [("sleep_debt_3n", 1), ("resting_hr_above", 2)], pairs
    assert domain(r, "sleep")["state"] == "shown" and domain(r, "recovery")["state"] == "shown"


def check_few_samples(r):
    t = tile(r, "hrv")
    assert t["state"] == "insufficient" and t["state_reason"] == "few_samples" and t["usual_low"] is None and t["usual_high"] is None, t
    # Only the data-less domain is flagged; no "as usual" for the other.
    assert domain(r, "recovery")["state"] == "insufficient" and r["all_usual"] is False
    assert r["findings"] == []


def check_zero_spread(r):
    t = tile(r, "resting_hr")
    assert t["state"] == "insufficient" and t["state_reason"] == "zero_spread", t
    assert domain(r, "recovery")["state"] == "insufficient" and r["all_usual"] is False


def check_no_value(r):
    t = tile(r, "spo2")
    assert t["state"] == "insufficient" and t["state_reason"] == "no_value_today", t
    assert t["as_of"] == day_text(1) and t["value"] is not None, t
    assert domain(r, "recovery")["state"] == "insufficient"


def check_temp_gap(r):
    t = tile(r, "wrist_temp")
    assert t["state"] == "insufficient" and t["state_reason"] == "no_value_today" and t["as_of"] == day_text(4), t


def check_temp_no_baseline(reason):
    def check(r):
        t = tile(r, "wrist_temp")
        assert t["state"] == "insufficient" and t["state_reason"] == reason, t
        # The tile shows the absolute reading even without a baseline.
        assert t["value"] is not None and 36 < t["value"] < 37, t
    return check


def check_one_day_hrv_above(r):
    assert tile(r, "hrv")["state"] == "above"
    assert r["findings"] == [] and r["lines"] == [] and r["omitted"] == []
    assert domain(r, "recovery") == {"key": "recovery", "state": "deviation"} and r["all_usual"] is False
    for d in r["domains"]:  # a domain is never "omitted" without a finding behind it
        assert d["state"] != "omitted" or d.get("finding_key"), d


def check_temp_absolute(r):
    t = tile(r, "wrist_temp")
    # The reading itself, in degrees, against an absolute usual range.
    assert t["state"] == "below" and abs(t["value"] - 35.4) < 0.01, t
    assert t["usual_low"] > t["value"] and abs(t["usual_high"] - t["usual_low"] - 0.4) < 0.011, t
    assert t["unit"] == "degC"
    assert r["findings"] == [] and domain(r, "recovery")["state"] == "deviation"


def check_implausible(r):
    t = tile(r, "hrv")
    assert t["state"] == "insufficient" and t["state_reason"] == "implausible" and t["value"] is None, t
    assert t["as_of"] == day_text(0)
    assert r["findings"] == [] and domain(r, "recovery")["state"] == "insufficient"


def check_confirmed_jump(r):
    t = tile(r, "hrv")
    assert t["state"] == "below" and t["state_reason"] is None, t
    # Yesterday's tile was an unconfirmed jump (insufficient), so no 2-day signal yet.
    assert r["findings"] == []


def check_no_night(r):
    v = r["verdict"]
    assert v["state"] == "waiting_sleep" and v["reason_key"] == "verdict.reason.no_night", v
    t = tile(r, "sleep_duration")
    assert t["state"] == "insufficient" and t["state_reason"] == "no_value_today" and t["as_of"] == day_text(1), t
    assert domain(r, "sleep")["state"] == "insufficient" and r["all_usual"] is False


def check_night_not_comparable(r):
    t = tile(r, "sleep_duration")
    assert t["state"] == "insufficient" and t["state_reason"] in ("no_value_today", "few_samples"), t
    # the night is in the series but not comparable (not usable): same as no night
    assert r["verdict"]["state"] == "waiting_sleep" and r["verdict"]["reason_key"] == "verdict.reason.no_night", r["verdict"]
    assert domain(r, "sleep")["state"] == "insufficient"


def check_stale(r):
    assert r["verdict"]["state"] == "stale_watch", r["verdict"]
    assert tile(r, "resting_hr")["state_reason"] == "no_value_today"


def check_no_energy(r):
    assert domain(r, "energy")["state"] == "insufficient" and r["all_usual"] is False
    assert domain(r, "recovery")["state"] == "usual" and domain(r, "sleep")["state"] == "usual"
    assert r["verdict"]["reason_key"] == "verdict.reason.mode_only"


def check_unknown_mode(r):
    v = r["verdict"]
    assert v["mode"] == "unknown" and "title_keys" not in v and v["action_id"] == "none", v
    assert v["readiness_echo"] is None


# ------------------------------------------------------- worker scenarios
# Run against a tenant fixture whose worker is already bootstrapped and idle.
# `sql(text)` returns psql -XqAt output; `require_status(want)` runs the worker
# once and expects that status.

INTEGRITY_BLOCKS = [
    ("schema", lambda r: r.update(schema="insight_day/2")),
    ("too_many_findings", lambda r: r.update(findings=[{"finding_key": f"x{i}"} for i in range(4)])),
    ("mode_mismatch", lambda r: r["verdict"].update(mode="rest")),
    ("readiness_echo", lambda r: r["verdict"].update(readiness_echo=75)),
    ("policy_rev", lambda r: r.update(policy_rev="c" * 64)),
    ("reason_not_in_findings", lambda r: r["verdict"].update(reason_finding_id="hrv_below")),
    ("monitor_keys", lambda r: r.update(monitor=r["monitor"][:5])),
    ("monitor_keys", lambda r: r.update(monitor=list(reversed(r["monitor"])))),
]


def insight_policy_rev_of_file(path):
    import tenant_aggregate_worker

    return tenant_aggregate_worker.insight_policy_revision(path.read_bytes())


def integrity_sql(worker_source, version=1):
    """The worker's integrity expression for insight_day/<version>, read from
    its source: a plain INSIGHT_INTEGRITY string (contract v29 workers) or the
    per-version INSIGHT_INTEGRITY_TEMPLATE (contract v30 and later)."""
    import ast

    found = {}
    for node in ast.parse(worker_source).body:
        if isinstance(node, ast.Assign) and getattr(node.targets[0], "id", "") in (
                "INSIGHT_INTEGRITY", "INSIGHT_INTEGRITY_TEMPLATE"):
            try:
                found[node.targets[0].id] = ast.literal_eval(node.value)
            except ValueError:
                pass
    if "INSIGHT_INTEGRITY_TEMPLATE" in found:
        return found["INSIGHT_INTEGRITY_TEMPLATE"].replace("{version}", str(version))
    if isinstance(found.get("INSIGHT_INTEGRITY"), str):
        return found["INSIGHT_INTEGRITY"]
    raise AssertionError("insight_day integrity expression not found")


def worker_scenarios(sql, require_status, worker_source, other_revision=None):
    # other_revision is optional: (revision, run) where run(want) runs a worker
    # whose own policy revision is `revision`.
    import copy
    import hashlib
    from datetime import timedelta
    from pathlib import Path

    # The worker computes only receipts of its own policy revision.
    rev = insight_policy_rev_of_file(Path(__file__).resolve().parents[1] / "models" / "metric_presentation.yml")
    plain_receipt = globals()["receipt"]

    def receipt(**kw):
        kw.setdefault("policy_rev", rev)
        return plain_receipt(**kw)

    def jsonq(query):
        return json.loads(sql(query))

    def insert(inputs):
        sql(insert_receipt_sql(sql_literal(inputs)))
        return sql(f"select input_hash from hdbt_decision_inputs where metric='insight_day' and inputs={sql_literal(inputs)}::jsonb")

    def fetch(h):
        out = sql(f"select result from hdbt_decision_results where metric='insight_day' and input_hash='{h}'")
        return json.loads(out) if out else None

    def fingerprint():
        return sql("""select md5(coalesce(string_agg(r::text,'|' order by r.metric,r.decision_key,r.input_hash),'')) ||
            (select count(*) from hdbt_decision_queue q where q.metric in ('energy_bank','readiness','today_decision')
              and q.blocked_reason is not null)::text
            from hdbt_decision_results r where r.metric in ('energy_bank','readiness','today_decision')""")

    # -- parity of the three existing metrics, and the trigger's list of pairs
    readiness_payload = json.dumps({"reader": "history", "effective": {
        "Date": "2026-03-01", "HRV": [], "RHR": [], "Sleep": [], "HRVPresent": False, "RHRPresent": False,
        "SleepPresent": False, "LowQuality": False, "Provisional": False, "Samples": 0, "Illness": ""}})
    sql(f"""with fixtures(metric,key,version,inputs,result) as (values
        ('readiness','history/2026-03-01',3,'{readiness_payload}'::jsonb,
            '{{"RawScore":70,"DisplayScore":70,"Confidence":"","CapReason":""}}'::jsonb),
        ('energy_bank','2026-03-01',5,'{{"run":{{"target_day":"2026-03-01","formula_version":5,"alpha":1,"factor":1,
            "stress_enabled":false,"beta":0,"snapshot_kind":"live"}},"days":[]}}'::jsonb,
            '{{"Bank":50,"Display":50,"State":"stale","Flags":["missing_sleep_input","imputed_activity"],
             "FormulaVersion":5,"AlphaUsed":1,"TodayDrain":0,"TodayRestore":0,"Components":null}}'::jsonb),
        ('today_decision','2026-03-01',1,'{{"readiness":75,"headline":"stress","illness":"","sleep":"",
            "guidance_action":null,"bank_action":null}}'::jsonb,
            '{{"mode":"active_recovery","evidence_domains":["recovery"],"signal_keys":["stress"]}}'::jsonb))
        insert into hdbt_decision_inputs select metric,key,
            encode(sha256(convert_to(jsonb_build_array(version,inputs)::text,'UTF8')),'hex'),now(),version,inputs,result
        from fixtures on conflict do nothing""")
    require_status("published")
    require_status("idle")
    before = fingerprint()
    assert sql("select count(*) from hdbt_decision_results where metric in ('energy_bank','readiness','today_decision') "
               "and decision_key like '%2026-03-01'") == "3"
    # Contract v30: the trigger queues every formula version of a decision
    # metric; the worker blocks versions it does not compute as
    # unsupported_formula without publishing them. Archive metrics stay out.
    sql("""insert into hdbt_decision_inputs values
        ('energy_bank','2026-03-02','v3',now(),3,'{}','{}'),('insight_day','2026-03-02','v4',now(),4,'{}','{}'),
        ('personal_baseline','2026-03-02','pb',now(),1,'{}','{}')""")
    assert sql("select count(*) from hdbt_decision_queue where decision_key='2026-03-02'") == "2"
    require_status("idle")
    assert sql("select string_agg(coalesce(blocked_reason,'-'),',' order by metric) from hdbt_decision_queue "
               "where decision_key='2026-03-02'") == "unsupported_formula,unsupported_formula"
    assert sql("select count(*) from hdbt_decision_results where decision_key='2026-03-02'") == "0"
    sql("delete from hdbt_decision_inputs where decision_key='2026-03-02'")

    # -- publication from the receipt alone
    a = receipt()
    ha = insert(a)
    assert sql(f"select count(*) from hdbt_decision_queue where metric='insight_day' and input_hash='{ha}'") == "1"
    require_status("published")
    result_a = fetch(ha)
    check_usual(result_a, rev)
    assert sql("select count(*) from hdbt_decision_queue where metric='insight_day'") == "0"
    require_status("idle")

    # -- the same receipt again: no new row, nothing queued
    assert insert(a) == ha
    assert sql("select count(*) from hdbt_decision_inputs where metric='insight_day'") == "1"
    assert sql("select count(*) from hdbt_decision_queue where metric='insight_day'") == "0"
    require_status("idle")
    assert sql("select count(*) from hdbt_decision_results where metric='insight_day'") == "1"

    # -- A, then B, then A again on the same day: the exact hash reads A
    b = receipt(readiness=55)
    hb = insert(b)
    require_status("published")
    assert insert(a) == ha
    require_status("idle")
    assert sql(f"select count(*) from hdbt_decision_results where metric='insight_day' and decision_key='{a['date']}'") == "2"
    assert fetch(ha)["verdict"]["readiness_echo"] == 74 and fetch(hb)["verdict"]["readiness_echo"] == 55
    latest = sql(f"select input_hash from hdbt_decision_inputs where metric='insight_day' and decision_key='{a['date']}' "
                 "order by captured_at desc, input_hash limit 1")
    assert latest in (ha, hb)  # "latest" is not the identity; only the exact hash is read

    # -- a receipt of another policy revision (a policy change deployed after it
    # was queued, or a backend-first rollout) is never computed by a worker of
    # a different revision: the same data that gives a finding under this
    # worker's thresholds publishes nothing under the other revision's
    # immutable hash. It is not blocked either: it stays queued, and a worker
    # of its own revision publishes it later.
    rev_b = other_revision[0] if other_revision else "b" * 64
    c = receipt(policy_rev=rev_b, over={"resting_hr": {0: 66.0, 1: 66.0}})
    hc = insert(c)
    assert hc not in (ha, hb)
    assert sql(f"select count(*) from hdbt_decision_queue where input_hash='{hc}'") == "1"
    assert fetch(ha)["policy_rev"] == rev
    d = receipt(over={"resting_hr": {0: 66.0, 1: 66.0}}, today=DAY + timedelta(days=9))
    hd = insert(d)  # this worker's revision: published in the same pass
    require_status("published")
    assert fetch(hc) is None, "a receipt of another revision must not publish"
    assert sql(f"select count(*) from hdbt_decision_queue where input_hash='{hc}' and blocked_reason is null") == "1"
    assert fetch(hd)["policy_rev"] == rev and fetch(hd)["findings"], fetch(hd)
    require_status("idle")  # skipped receipts are not this worker's unfinished work
    assert fetch(hc) is None
    if other_revision is not None:
        # a worker whose own revision is B publishes it from the same queue row
        other_revision[1]("published")
        published = fetch(hc)
        assert published is not None and published["policy_rev"] == rev_b and published["findings"], published
        assert sql(f"select count(*) from hdbt_decision_queue where input_hash='{hc}'") == "0"
        require_status("idle")
    else:
        sql(f"delete from hdbt_decision_queue where input_hash='{hc}'")
        require_status("idle")

    # -- a malformed numeric receipt neither stalls nor poisons a valid one
    bad = receipt(today=DAY + timedelta(days=10))
    bad["night_points"]["respiratory_rate"] = [[day_text(0, DAY + timedelta(days=10)), "__HUGE__"]]
    bad["series"]["resting_hr"] = series("resting_hr", today=DAY + timedelta(days=10))[:-1] + [
        [day_text(0, DAY + timedelta(days=10)), "__HUGE__"]]
    huge = sql_literal(bad).replace('"__HUGE__"', "1e400")
    sql(insert_receipt_sql(huge))
    # underflowing magnitudes and an implausible wake time / sleep need
    tiny = receipt(today=DAY + timedelta(days=12), wake=1500, need=20.0)
    tiny["night_points"]["respiratory_rate"] = [[day_text(0, DAY + timedelta(days=12)), "__TINY__"]]
    sql(insert_receipt_sql(sql_literal(tiny).replace('"__TINY__"', "1e-400")))
    good = receipt(today=DAY + timedelta(days=11))
    hg = insert(good)
    require_status("published")
    assert fetch(hg) is not None, "a valid receipt must publish next to a malformed one"
    assert fetch(hg)["evening"] is not None
    ht = sql(f"select input_hash from hdbt_decision_inputs where metric='insight_day' and decision_key='{day_text(0, DAY + timedelta(days=12))}'")
    shown = fetch(ht)
    assert shown is None or shown["evening"] is None, shown  # no evening hint from implausible inputs
    require_status("idle")

    # -- every domain state, published
    states = {}
    for k, (inputs, want) in enumerate([
        (receipt(today=DAY + timedelta(days=1)), "usual"),
        (receipt(today=DAY + timedelta(days=2), series_over={"hrv": series("hrv", start=12, today=DAY + timedelta(days=2))}), "insufficient"),
        (receipt(today=DAY + timedelta(days=3), over={"resting_hr": {0: 66.0}}), "deviation"),
        (receipt(today=DAY + timedelta(days=4), over={"resting_hr": {0: 66.0, 1: 66.0}}), "shown"),
    ]):
        states[insert(inputs)] = want
    require_status("published")
    got = {fetch(h)["domains"][0]["state"] for h in states}
    assert got == {"usual", "insufficient", "deviation", "shown"}, got
    assert all(fetch(h)["domains"][0]["state"] == want for h, want in states.items())
    require_status("idle")

    # -- the three existing decisions are untouched by all of the above
    assert fingerprint() == before
    assert sql("select count(*) from hdbt_decision_queue where blocked_reason is not null and metric='insight_day'") == "0"

    # -- the integrity classifier names each failed check
    expr = integrity_sql(worker_source)
    for want, mutate in [(None, lambda r: None)] + INTEGRITY_BLOCKS:
        broken = copy.deepcopy(result_a)
        mutate(broken)
        got = sql(f"select coalesce(({expr}),'ok') from (select {sql_literal(broken)}::jsonb result) s, "
                  f"(select {sql_literal(a)}::jsonb inputs) j")
        assert got == (want or "ok"), (want, got)
