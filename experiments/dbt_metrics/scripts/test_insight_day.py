#!/usr/bin/env python3
"""Rule tests of the insight_* dbt models on synthetic receipts.

Also builds worker_insight_decisions_v2 (insight_day/2): every /1 case is replayed
as a /2 receipt (calculated sleep need and typical wake time replaced by their
raw inputs) and must give the /1 result plus sleep_need and typical_wake_min;
extra cases pin the median rules of insight_sleep_need_v1 and
insight_typical_wake_v1.

Also builds worker_insight_decisions_v3 (insight_day/3): every /1 case is replayed
as a /3 receipt and must give the /2 result plus the "presentation" block; extra
cases pin the preliminary cap, the bedtime and the update facts of that block.

Also builds worker_insight_decisions_v4 (insight_day/4): the replayed /3 cases
again as /4 receipts must give the /3 result except for the partial day (the
receipt day's own resting heart rate and HRV); extra cases pin the partial tile
and that findings read the last complete day.

Also builds worker_insight_decisions_v5 (insight_day/5): resting heart rate and HRV are night
values per wake date. A /5 receipt without inputs.provisional gives the /3 result (every night
is committed, nothing is partial); with inputs.provisional the listed keys are partial with
state_reason "provisional_night" (the /4 behaviour); extra cases pin both and the latest night
with its date when today has none.

Also builds worker_insight_decisions_v6 (insight_day/6): the /5 result, except that the
"implausible" rule (max_jump) does not apply to the night keys resting_hr and hrv. A /5 receipt of
the same night-HR jump is still implausible (replay); respiratory rate keeps max_jump in /6.

Also builds worker_insight_decisions_v7 (insight_day/7): resting_hr and hrv are judged against the
readiness night baseline the receipt carries (inputs.night_baselines). The rule cases come from the
Go fixture testdata/insight_night_baseline_v7.json (internal/insight/night_baseline_test.go: the
baselines health.BuildNightBaseline gives and readiness's z of the night); the published tile state
must match the fixture and agree with the direction of readiness's z. A replayed /6 case without the
block keeps every other tile of /6 and shows the night values as "insufficient" (few_samples).

Also builds worker_insight_decisions_v8 (insight_day/8): the dbt rules of /7; the Go producer marks a
night baseline with fewer than 3 nights dated D-20..D-7 as "stale" (no center). The rule cases come from
testdata/insight_night_baseline_v8.json (the /7 file stays frozen for the /7 replay); a stale tile keeps
its value and date with state "insufficient" / "stale". A /8 receipt of every replayed case equals /7.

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


MODELS = ["worker_insight_decisions", "worker_insight_decisions_v2", "worker_insight_decisions_v3",
          "worker_insight_decisions_v4", "worker_insight_decisions_v5", "worker_insight_decisions_v6",
          "worker_insight_decisions_v7", "worker_insight_decisions_v8"]


def run_dbt(directory):
    # one build per decision model: every model of one build would read the receipts of all
    # versions, which multiplies the time of the whole insight graph by the number of models
    for version, model in enumerate(MODELS, 1):
        run_dbt_model(directory, model, version)


def run_dbt_model(directory, model, version):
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
         "--select", model, "--vars", json.dumps({"hdbt_decision_worker": True, "insight_only_version": version})],
        capture_output=True, text=True,
        env=dict(os.environ, DBT_SEND_ANONYMOUS_USAGE_STATS="false", HOME=str(directory)),
    )
    if proc.returncode:
        print(proc.stdout[-4000:], proc.stderr[-2000:])
        raise SystemExit("dbt build failed")
    results = json.loads((directory / "target/run_results.json").read_text())["results"]
    assert {r["unique_id"].split(".")[-1] for r in results if r["status"] == "success"} == {model}, results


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
POLICY_REV_DIGEST = "bae7248710dfefa597c3ae915cd92e84c07182294ec7156bc3d28db7f18db296"


def check_policy_rev_vector():
    from tenant_aggregate_worker import insight_policy_revision

    assert insight_policy_revision(POLICY_REV_VECTOR.encode()) == POLICY_REV_DIGEST
    # texts outside insight_policy do not change it; a threshold does
    assert insight_policy_revision(POLICY_REV_VECTOR.replace("text <&> é", "other").encode()) == POLICY_REV_DIGEST
    assert insight_policy_revision(POLICY_REV_VECTOR.replace("z: 1.5", "z: 1.6").encode()) != POLICY_REV_DIGEST


def check_v2(all_cases, names, published, v2_hashes, published2):
    """A /2 receipt of the same facts gives the /1 result, plus the two new fields."""
    failures = []
    for name, inputs, _ in all_cases:
        h1 = next(h for h, ns in names.items() if name in ns)
        if h1 not in published:
            continue
        try:
            h2 = v2_hashes[name]
            assert h2 in published2, "no /2 result"
            r1, r2 = dict(published[h1]), dict(published2[h2])
            need, wake = r2.pop("sleep_need"), r2.pop("typical_wake_min")
            assert r2 == {**r1, "schema": "insight_day/2"}, (r1, r2)
            want_wake = inputs.get("typical_wake_min")
            assert wake == (want_wake if isinstance(want_wake, (int, float)) and not isinstance(want_wake, bool) else None), wake
            assert set(need) == {"hours", "basis", "n", "window"}, need
        except Exception as error:
            failures.append(f"/2 {name}: {type(error).__name__}: {error}")
    return failures


PRESENTATION_KEYS = {"day_parts", "stand_in", "preliminary", "night", "update"}


def check_v3(all_cases, v2_hashes, v3_hashes, published2, published3):
    """A /3 receipt of the same facts gives the /2 result, plus the presentation block."""
    failures = []
    for name, inputs, _ in all_cases:
        if name not in v2_hashes or name not in v3_hashes:
            continue
        try:
            r2, r3 = dict(published2[v2_hashes[name]]), dict(published3[v3_hashes[name]])
            presentation = r3.pop("presentation")
            assert r3 == {**r2, "schema": "insight_day/3"}, (r2, r3)
            assert set(presentation) == PRESENTATION_KEYS, presentation
            assert presentation["day_parts"] == {"morning_until_hour": 12, "day_until_hour": 19}, presentation["day_parts"]
            assert presentation["stand_in"] == {"same_mode_only": True, "drop_kinds": ["trend_positive"],
                                                "drop_on_readiness_mismatch": True, "drop_modes": ["rest", "active_recovery"]}, presentation["stand_in"]
            pre = presentation["preliminary"]
            assert pre["cap_modes"] == {"push_hard": "moderate"}, pre
            mode = r2["verdict"]["mode"]
            capped = "moderate" if mode == "push_hard" else mode
            if capped in ("moderate", "active_recovery", "rest"):
                assert pre["mode"] == capped, (mode, pre)
                # a capped mode takes the mode action of the lower mode; any other keeps the
                # verdict action (a finding's), else the mode action
                mode_actions = {"moderate": "moderate_activity", "active_recovery": "easy_day", "rest": "rest_day"}
                verdict_action = r2["verdict"].get("action_id")
                want = mode_actions[capped] if mode == "push_hard" or verdict_action in (None, "", "none") else verdict_action
                assert pre["action_id"] == want, (mode, verdict_action, pre)
            else:
                assert pre["mode"] is None and pre["action_id"] is None, (mode, pre)
            rules = presentation["update"]["rules"]
            assert [r["reason"] for r in rules] == ["illness_signal", "sleep_corrected", "recovery_changed"], rules
            assert presentation["update"]["fallback"] == "other"
            facts = presentation["update"]["facts"]
            assert set(facts) == {"sleep_today_milli", "readiness"}, facts
            assert facts["readiness"] == r2["verdict"]["readiness_echo"], facts
            ev = r2["evening"]
            night = presentation["night"]
            if ev is not None:
                assert night["bedtime_min"] == ev["bedtime_min"], (night, ev)
                assert night["past_from_min"] == (0 if ev["bedtime_min"] > ev["wake_min"] else ev["bedtime_min"]), (night, ev)
        except Exception as error:
            failures.append(f"/3 {name}: {type(error).__name__}: {error}")
    return failures


def v3_rule_cases():
    """name -> (receipt tweaks, expected preliminary (mode, action), expected night (bedtime, past_from) or None, facts)."""
    def base(tag, mode="push_hard", wake=420, need=8.0, readiness=70, sleep_today=None, series_today=True):
        inputs = cases.v2_receipt(cases.receipt(mode=mode, policy_rev=cases.POLICY_REV))
        for k in ("sleep_goal_h", "wake_times"):
            inputs.pop(k, None)
        inputs["policy_rev"] = cases.POLICY_REV
        if mode is None:
            inputs.pop("mode", None)
        else:
            inputs["mode"] = mode
        inputs["readiness"] = readiness
        if wake is not None:
            inputs["wake_times"] = [{"date": cases.day_text(i + 1), "minutes": wake} for i in range(8)]
        if need is not None:
            inputs["sleep_goal_h"] = need
        series = [p for p in inputs["series"].get("sleep_duration", []) if p[0] != cases.day_text(0)]
        if sleep_today is not None:
            series.append([cases.day_text(0), sleep_today])
        inputs["series"]["sleep_duration"] = series
        inputs["shown"] = [{"date": cases.day_text(1), "finding_key": "v3-" + tag, "direction": "x", "kind": "signal"}]
        return inputs

    return {
        # a hard day is capped to a steady one with the steady action
        "push_hard_capped": (base("a"), ("moderate", "moderate_activity"), None, None),
        "rest": (base("b", mode="rest"), ("rest", "rest_day"), None, None),
        "active_recovery": (base("c", mode="active_recovery"), ("active_recovery", "easy_day"), None, None),
        "unknown_mode": (base("d", mode=None), (None, None), None, None),
        # wake 06:00, need 8 h: bedtime before midnight is always past; after midnight is past from its minute
        "bedtime_before_midnight": (base("e", wake=360, need=8.0), None, "bed_before_midnight", None),
        "bedtime_after_midnight": (base("f", wake=480, need=5.0), None, "bed_after_midnight", None),
        "no_need_no_night": (base("g", need=None, wake=420), None, "none", None),
        "no_wake_no_night": (base("h", wake=None), None, "none", None),
        # sleep today at receipt precision, 3 decimals, half up
        "sleep_today": (base("i", sleep_today=7.4236, readiness=63), None, None, (7424, 63)),
        "no_sleep_today": (base("j", readiness=0), None, None, (None, 0)),
        # a number that underflows float8 (see V3_RAW) or overflows an int must not abort the build:
        # the value reads as unknown and the other receipts of the batch still publish
        "tiny_readiness": (base("k", readiness=424242.0), None, None, (None, None)),
        "tiny_sleep_today": (base("l", sleep_today=424243.0, readiness=50), None, None, (None, 50)),
        "huge_sleep_goal": (base("m", need=40000000.0), None, "published", None),
        # a wake time too large for an integer minute and a sleep goal that underflows float8 read as
        # unknown for their receipt only: no typical wake time, no bedtime, the build goes on
        "huge_wake": (base("n", wake=100000000000000.0), None, "none", None),
        "tiny_sleep_goal": (base("o", need=424244.0), None, "none", None),
        "huge_sleep_goal_float8": (base("p", need=424245.0), None, "none", None),
    }


# Numbers a JSON encoder cannot write: the placeholder in the receipt text is replaced
# before the receipt is stored (float8 underflows at 1e-400, numeric keeps it).
V3_RAW = {"tiny_readiness": ("424242.0", "1e-400"), "tiny_sleep_today": ("424243.0", "1e-400"),
          "tiny_sleep_goal": ("424244.0", "1e-400"), "huge_sleep_goal_float8": ("424245.0", "1e400")}


def v3_literal(name, inputs):
    text = cases.sql_literal(inputs)
    if name in V3_RAW:
        old, new = V3_RAW[name]
        assert old in text, (name, old)
        text = text.replace(old, new)
    return text


def insert_v3_rule_cases(cur):
    hashes = {}
    for name, (inputs, *_rest) in v3_rule_cases().items():
        cur.execute(cases.insert_receipt_sql(v3_literal(name, inputs), 3))
        cur.execute("select input_hash from hdbt_decision_inputs where metric='insight_day' and formula_version=3 and inputs->'shown'->0->>'finding_key'=%s",
                    (inputs["shown"][0]["finding_key"],))
        hashes[name] = cur.fetchone()[0]
    return hashes


def check_v3_rules(hashes, published3):
    failures = []
    for name, (inputs, pre, night_kind, facts) in v3_rule_cases().items():
        try:
            p = published3[hashes[name]]["presentation"]
            if pre is not None:
                assert (p["preliminary"]["mode"], p["preliminary"]["action_id"]) == pre, p["preliminary"]
            assert p["night"]["default_wake_min"] == 420, p["night"]
            if night_kind == "none":
                assert p["night"] == {"default_wake_min": 420, "bedtime_min": None, "past_from_min": None}, p["night"]
            elif night_kind == "bed_before_midnight":
                # wake 360, need 8 h, buffer 15, rounded to 15: 360 - 480 - 15 = -135 -> 21:45 = 1305, past from 0
                assert p["night"] == {"default_wake_min": 420, "bedtime_min": 1305, "past_from_min": 0}, p["night"]
            elif night_kind == "bed_after_midnight":
                # wake 480, need 5 h: 480 - 300 - 15 = 165 (02:45), past from 165
                assert p["night"] == {"default_wake_min": 420, "bedtime_min": 165, "past_from_min": 165}, p["night"]
            if name == "huge_wake":
                assert published3[hashes[name]]["typical_wake_min"] is None, published3[hashes[name]]["typical_wake_min"]
                assert published3[hashes[name]]["evening"] is None, published3[hashes[name]]["evening"]
            if name in ("tiny_sleep_goal", "huge_sleep_goal_float8"):
                need = published3[hashes[name]]["sleep_need"]
                assert need["basis"] == "none" and need["hours"] is None, need
                assert published3[hashes[name]]["typical_wake_min"] == 420, published3[hashes[name]]["typical_wake_min"]
            if facts is not None:
                assert (p["update"]["facts"]["sleep_today_milli"], p["update"]["facts"]["readiness"]) == facts, p["update"]["facts"]
        except Exception as error:
            failures.append(f"/3 rule {name}: {type(error).__name__}: {error}")
    return failures


PARTIAL_KEYS = ("resting_hr", "hrv")


def check_v4(all_cases, v3_hashes, v4_hashes, published3, published4):
    """A /4 receipt of the same facts gives the /3 result, except that the receipt
    day's own resting heart rate and HRV are partial: shown with their value, no
    state, and the findings read the last complete day instead (so the findings,
    domains and verdict reason may differ only when such a value exists)."""
    failures = []
    for name, inputs, _ in all_cases:
        if name not in v3_hashes or name not in v4_hashes:
            continue
        try:
            r3, r4 = dict(published3[v3_hashes[name]]), dict(published4[v4_hashes[name]])
            assert r4["schema"] == "insight_day/4", r4["schema"]
            series = inputs.get("series") if isinstance(inputs.get("series"), dict) else {}
            today = inputs.get("date")
            partial = {k for k in PARTIAL_KEYS
                       if isinstance(series.get(k), list) and any(isinstance(p, list) and p and p[0] == today for p in series[k])}
            t3 = {t["key"]: t for t in r3["monitor"]}
            for t in r4["monitor"]:
                if t["key"] in partial and t3[t["key"]]["as_of"] == today:
                    assert t["state"] == "partial" and t["state_reason"] == "partial_day", t
                    assert t["value"] is not None and t["as_of"] == today, t
                else:
                    assert t == t3[t["key"]], (t, t3[t["key"]])
            if not any(t["state"] == "partial" for t in r4["monitor"]):
                assert r4 == {**r3, "schema": "insight_day/4"}, (r3, r4)
        except Exception as error:
            failures.append(f"/4 {name}: {type(error).__name__}: {error}")
    return failures


def v4_rule_cases():
    """name -> (receipt, check of the /4 result). Resting heart rate is 56 +- 1
    (usual 54-58), HRV 45 +- 2 (usual 41-49)."""
    def base(tag, **kw):
        inputs = cases.v2_receipt(cases.receipt(policy_rev=cases.POLICY_REV, **kw))
        inputs["shown"] = [{"date": cases.day_text(20), "finding_key": "v4-" + tag, "direction": "x", "kind": "signal"}]
        return inputs

    def partial_good(r):
        # owner's case 2026-12-08: a morning resting heart rate well below usual
        for key, value in (("resting_hr", 50.0), ("hrv", 60.0)):
            t = cases.tile(r, key)
            assert t["state"] == "partial" and t["state_reason"] == "partial_day", t
            assert t["value"] == value and t["as_of"] == cases.day_text(0), t
            assert t["usual_low"] is not None and t["usual_high"] is not None, t
        assert r["findings"] == [] and r["lines"] == [] and r["omitted"] == [], r["findings"]
        # a partial value is neither a deviation nor missing data for the domain
        assert cases.domain(r, "recovery") == {"key": "recovery", "state": "usual"}, r["domains"]
        assert r["verdict"]["reason_key"] == "verdict.reason.all_usual", r["verdict"]

    def partial_adverse_only(r):
        # today (partial) and yesterday above usual: /3 found a two-day signal; /4
        # judges yesterday and the day before, which was usual
        assert cases.tile(r, "resting_hr")["state"] == "partial"
        assert r["findings"] == [] and r["lines"] == [] and r["omitted"] == [], r["findings"]

    def complete_adverse(r):
        # the two complete days before today were above usual: the finding stands on
        # them even though today's partial value is usual, and quotes yesterday's value
        t = cases.tile(r, "resting_hr")
        assert t["state"] == "partial" and t["value"] == 56.0, t
        f = cases.finding(r, "resting_hr_above")
        assert f["values"]["value"] == 66.0 and f["metrics"] == ["resting_hr"], f
        assert r["verdict"]["reason_finding_id"] == "resting_hr_above", r["verdict"]
        assert cases.domain(r, "recovery") == {"key": "recovery", "state": "shown", "finding_key": "resting_hr_above"}

    def no_value_today(r):
        # no value for today yet: the latest complete value with its day, as before
        t = cases.tile(r, "resting_hr")
        assert t["state"] == "insufficient" and t["state_reason"] == "no_value_today", t
        assert t["value"] == 66.0 and t["as_of"] == cases.day_text(1), t

    def other_key_same_day(r):
        # breathing is not partial: today's and yesterday's values still make the finding
        assert cases.tile(r, "respiratory_rate")["state"] == "above"
        assert cases.tile(r, "resting_hr")["state"] == "partial"
        assert "respiratory_rate_above" in cases.keys(r), cases.keys(r)
        assert not any(k.startswith(("resting_hr", "hrv")) for k in cases.keys(r)), cases.keys(r)

    return {
        "partial_good": (base("a", over={"resting_hr": {0: 50.0}, "hrv": {0: 60.0}}), partial_good),
        "partial_adverse_only": (base("b", over={"resting_hr": {0: 66.0, 1: 66.0}}), partial_adverse_only),
        "complete_adverse": (base("c", over={"resting_hr": {0: 56.0, 1: 66.0, 2: 66.0}}), complete_adverse),
        "no_value_today": (base("d", over={"resting_hr": {1: 66.0}}, omit={"resting_hr": (0,)}), no_value_today),
        "other_key_same_day": (base("e", over={"respiratory_rate": {0: 17.0, 1: 17.0}}), other_key_same_day),
    }


def insert_v4_rule_cases(cur):
    hashes = {}
    for name, (inputs, _) in v4_rule_cases().items():
        cur.execute(cases.insert_receipt_sql(cases.sql_literal(inputs), 4))
        cur.execute("select input_hash from hdbt_decision_inputs where metric='insight_day' and formula_version=4 and inputs->'shown'->0->>'finding_key'=%s",
                    (inputs["shown"][0]["finding_key"],))
        hashes[name] = cur.fetchone()[0]
    return hashes


def check_v4_rules(hashes, published4):
    failures = []
    for name, (_, check) in v4_rule_cases().items():
        try:
            r = published4[hashes[name]]
            assert r["schema"] == "insight_day/4", r["schema"]
            check(r)
        except Exception as error:
            failures.append(f"/4 rule {name}: {type(error).__name__}: {error}")
    return failures


def check_v5(all_cases, v3_hashes, v5_hashes, published3, published5):
    """A /5 receipt of the same facts without inputs.provisional gives the /3 result: the night of
    the day is committed, so resting heart rate and HRV are judged like any tile."""
    failures = []
    for name, _, _ in all_cases:
        if name not in v3_hashes or name not in v5_hashes:
            continue
        try:
            r3, r5 = dict(published3[v3_hashes[name]]), dict(published5[v5_hashes[name]])
            assert r5["schema"] == "insight_day/5", r5["schema"]
            assert r5 == {**r3, "schema": "insight_day/5"}, (r3, r5)
        except Exception as error:
            failures.append(f"/5 {name}: {type(error).__name__}: {error}")
    return failures


def v5_rule_cases():
    """name -> (receipt, check of the /5 result), built on the /4 cases: the same series are night
    values now; inputs.provisional says whether the night of the day is committed."""
    out = {}
    for name, (inputs, check) in v4_rule_cases().items():
        for provisional in (True, False):
            tag = f"{name}-{'prov' if provisional else 'final'}"
            receipt = json.loads(json.dumps(inputs))
            receipt["shown"] = [{**receipt["shown"][0], "finding_key": "v5-" + tag}]
            if provisional:
                receipt["provisional"] = ["resting_hr", "hrv"]

            def checked(r, check=check, provisional=provisional, name=name):
                if provisional:
                    # the /4 expectations with the new reason
                    for t in r["monitor"]:
                        if t["state_reason"] == "provisional_night":
                            t["state_reason"] = "partial_day"
                    check(r)
                    return
                for t in r["monitor"]:
                    assert t["state"] != "partial" and t["state_reason"] != "provisional_night", t
                if name == "partial_good":
                    # a committed night is judged: 50 bpm is below the usual 54-58, HRV 60 above 41-49
                    assert cases.tile(r, "resting_hr")["state"] == "below", cases.tile(r, "resting_hr")
                    assert cases.tile(r, "hrv")["state"] == "above", cases.tile(r, "hrv")
                    assert cases.tile(r, "resting_hr")["value"] == 50.0 and cases.tile(r, "resting_hr")["as_of"] == cases.day_text(0)
                if name == "no_value_today":
                    t = cases.tile(r, "resting_hr")
                    assert t["state_reason"] == "no_value_today" and t["value"] == 66.0 and t["as_of"] == cases.day_text(1), t
                if name == "partial_adverse_only":
                    # two committed nights above usual make the finding
                    assert "resting_hr_above" in cases.keys(r), cases.keys(r)

            out[tag] = (receipt, checked)
    # Insufficient overnight HR/HRV coverage: the night series is absent for today, but the watch is
    # fresh (inputs.pulse_today). The verdict is not stale_watch; without the evidence it still is.
    for fresh in (True, False):
        receipt = cases.v2_receipt(cases.receipt(omit={"resting_hr": (0,), "hrv": (0,)}))
        receipt["shown"] = [{"date": cases.day_text(1), "finding_key": f"v5-thin-night-{fresh}", "direction": "x", "kind": "signal"}]
        if fresh:
            receipt["pulse_today"] = True

        def thin(r, fresh=fresh):
            state = r["verdict"]["state"]
            assert (state == "ready") if fresh else (state == "stale_watch"), r["verdict"]
            assert cases.tile(r, "resting_hr")["state_reason"] == "no_value_today"

        out[f"thin_night_pulse_{fresh}"] = (receipt, thin)
    return out


def insert_v5_rule_cases(cur):
    hashes = {}
    for name, (inputs, _) in v5_rule_cases().items():
        cur.execute(cases.insert_receipt_sql(cases.sql_literal(inputs), 5))
        cur.execute("select input_hash from hdbt_decision_inputs where metric='insight_day' and formula_version=5 and inputs->'shown'->0->>'finding_key'=%s",
                    (inputs["shown"][0]["finding_key"],))
        hashes[name] = cur.fetchone()[0]
    return hashes


def check_v5_rules(hashes, published5):
    failures = []
    for name, (_, check) in v5_rule_cases().items():
        try:
            r = published5[hashes[name]]
            assert r["schema"] == "insight_day/5", r["schema"]
            check(r)
        except Exception as error:
            failures.append(f"/5 rule {name}: {type(error).__name__}: {error}")
    return failures


def v6_jump_receipt(tag, over):
    receipt = cases.v2_receipt(cases.receipt(over=over))
    receipt["shown"] = [{"date": cases.day_text(1), "finding_key": f"v6-{tag}", "direction": "x", "kind": "signal"}]
    return receipt


def v6_rule_cases():
    """(name, formula) -> (receipt, check). The night rise of +17 bpm over a stable baseline
    (base 56) is the signal to show in /6 and still implausible when /5 is replayed."""
    def rhr_shown(r):
        t = cases.tile(r, "resting_hr")
        assert t["state"] == "above" and t["state_reason"] is None and t["value"] == 73.0, t
        assert t["as_of"] == cases.day_text(0), t

    def rhr_hidden(r):
        t = cases.tile(r, "resting_hr")
        assert t["state"] == "insufficient" and t["state_reason"] == "implausible" and t["value"] is None, t

    def hrv_shown(r):
        t = cases.tile(r, "hrv")
        assert t["state"] == "below" and t["state_reason"] is None and t["value"] == 8.0, t

    def resp_hidden(r):
        t = cases.tile(r, "respiratory_rate")
        assert t["state"] == "insufficient" and t["state_reason"] == "implausible" and t["value"] is None, t

    def hrv_two(r, finding):
        # yesterday's night is judged in /6: two nights below usual make the finding; /5 hid yesterday
        assert ("hrv_below" in cases.keys(r)) is finding, cases.keys(r)

    out = {}
    rhr = {"resting_hr": {0: 73.0}}
    out[("rhr_night_jump", 6)] = (v6_jump_receipt("rhr", rhr), rhr_shown)
    out[("rhr_night_jump", 5)] = (v6_jump_receipt("rhr", rhr), rhr_hidden)
    hrv = {"hrv": {0: 8.0}}
    out[("hrv_night_drop", 6)] = (v6_jump_receipt("hrv", hrv), hrv_shown)
    hrv2 = {"hrv": {0: 8.0, 1: 8.0}}
    out[("hrv_two_night_drop", 6)] = (v6_jump_receipt("hrv2", hrv2), lambda r: hrv_two(r, True))
    out[("hrv_two_night_drop", 5)] = (v6_jump_receipt("hrv2", hrv2), lambda r: hrv_two(r, False))
    resp = {"respiratory_rate": {0: 21.0}}
    out[("resp_jump", 6)] = (v6_jump_receipt("resp", resp), resp_hidden)
    return out


def insert_v6_rule_cases(cur):
    hashes = {}
    for (name, version), (inputs, _) in v6_rule_cases().items():
        cur.execute(cases.insert_receipt_sql(cases.sql_literal(inputs), version))
        cur.execute("select input_hash from hdbt_decision_inputs where metric='insight_day' and formula_version=%s and inputs->'shown'->0->>'finding_key'=%s",
                    (version, inputs["shown"][0]["finding_key"]))
        hashes[(name, version)] = cur.fetchone()[0]
    return hashes


def check_v6(all_cases, v5_hashes, v6_hashes, published5, published6):
    """A /6 receipt of the same facts gives the /5 result, except where a night key's tile was
    implausible in /5 (the /6 rule cases pin those)."""
    failures = []
    for name, _, _ in all_cases:
        if name not in v5_hashes or name not in v6_hashes:
            continue
        try:
            r5, r6 = dict(published5[v5_hashes[name]]), dict(published6[v6_hashes[name]])
            assert r6["schema"] == "insight_day/6", r6["schema"]
            if any(t["state_reason"] == "implausible" and t["key"] in ("resting_hr", "hrv") for t in r5["monitor"]):
                continue
            if name == "jump_confirmed_next_day_not_a_signal_yet":
                continue  # yesterday's night-key jump is judged in /6, so the two-night finding appears (rule case)
            assert r6 == {**r5, "schema": "insight_day/6"}, (r5, r6)
        except Exception as error:
            failures.append(f"/6 {name}: {type(error).__name__}: {error}")
    return failures


def check_v6_rules(hashes, published5, published6):
    failures = []
    for (name, version), (_, check) in v6_rule_cases().items():
        try:
            r = (published5 if version == 5 else published6)[hashes[(name, version)]]
            assert r["schema"] == f"insight_day/{version}", r["schema"]
            check(r)
        except Exception as error:
            failures.append(f"/{version} rule {name}: {type(error).__name__}: {error}")
    return failures


NIGHT_FIXTURE = PROJECT / "testdata" / "insight_night_baseline_v7.json"
NIGHT_FIXTURE_V8 = PROJECT / "testdata" / "insight_night_baseline_v8.json"


def v7_fixture_receipts(fixture=NIGHT_FIXTURE, tag="v7"):
    """name -> (/7 or /8 receipt, fixture scenario)."""
    out = {}
    for sc in json.loads(fixture.read_text()):
        receipt = cases.v2_receipt(cases.receipt())
        receipt["series"].update(sc["series"])
        receipt["night_baselines"] = sc["night_baselines"]
        if sc.get("provisional"):
            receipt["provisional"] = sc["provisional"]
        receipt["shown"] = [{"date": cases.day_text(1), "finding_key": f"{tag}-{sc['name']}", "direction": "x", "kind": "signal"}]
        out[sc["name"]] = (receipt, sc)
    return out


def insert_v7_rule_cases(cur, version=7, fixture=NIGHT_FIXTURE):
    hashes = {}
    for name, (inputs, _) in v7_fixture_receipts(fixture, f"v{version}").items():
        cur.execute(cases.insert_receipt_sql(cases.sql_literal(inputs), version))
        cur.execute("select input_hash from hdbt_decision_inputs where metric='insight_day' and formula_version=%s and inputs->'shown'->0->>'finding_key'=%s",
                    (version, inputs["shown"][0]["finding_key"]))
        hashes[name] = cur.fetchone()[0]
    return hashes


def check_v7_policy():
    """The fixture oracle assumes the monitor policy z 1.5 and min_delta 2 bpm / 4 ms."""
    import yaml

    doc = yaml.safe_load((PROJECT / "models" / "metric_presentation.yml").read_text())
    found = []

    def walk(node):
        if isinstance(node, dict):
            if "insight_policy" in node:
                found.append(node["insight_policy"])
            for value in node.values():
                walk(value)
        elif isinstance(node, list):
            for value in node:
                walk(value)
    walk(doc)
    policy = found[0]
    deltas = {m["key"]: m["min_delta"] for m in policy["monitor"]}
    assert policy["z"] == 1.5 and deltas["resting_hr"] == 2 and deltas["hrv"] == 4, (policy["z"], deltas)


def check_v7_rules(hashes, published7, version=7, fixture=NIGHT_FIXTURE):
    failures = []
    try:
        check_v7_policy()
    except Exception as error:
        failures.append(f"/{version} policy: {type(error).__name__}: {error}")
    stale_seen = False
    for name, (_, sc) in v7_fixture_receipts(fixture, f"v{version}").items():
        try:
            r = published7[hashes[name]]
            assert r["schema"] == f"insight_day/{version}", r["schema"]
            for key, want in sc["expect"].items():
                t = cases.tile(r, key)
                assert (t["state"], t["state_reason"]) == (want["state"], want["state_reason"]), (key, t, want)
                assert t["value"] == want["value"] and t["as_of"] == want["as_of"], (key, t, want)
                for bound in ("usual_low", "usual_high"):
                    if want[bound] is None:
                        assert t[bound] is None, (key, bound, t)
                    else:
                        assert t[bound] is not None and abs(t[bound] - want[bound]) <= 0.11, (key, bound, t, want)
                # consistency with readiness: the monitor's direction is the sign of readiness's z
                z = want["z_today"]
                if t["state"] == "above":
                    assert z is not None and z > 0, (key, t, z)
                if t["state"] == "below":
                    assert z is not None and z < 0, (key, t, z)
                if t["state"] == "insufficient":
                    assert z is None and t["value"] is not None, (key, t, z)
                    stale_seen = stale_seen or t["state_reason"] == "stale"
            if sc.get("hrv_below_finding") is not None:
                assert ("hrv_below" in cases.keys(r)) is sc["hrv_below_finding"], cases.keys(r)
        except Exception as error:
            failures.append(f"/{version} rule {name}: {type(error).__name__}: {error}")
    if version >= 8 and not stale_seen:
        failures.append(f"/{version} rules: no stale tile in the fixture")
    return failures


def check_v8(all_cases, v7_hashes, v8_hashes, published7, published8):
    """/8 changes only the Go producer of night_baselines: a /8 receipt without the block equals /7."""
    failures = []
    for name, _, _ in all_cases:
        if name not in v7_hashes or name not in v8_hashes:
            continue
        try:
            r7, r8 = published7[v7_hashes[name]], published8[v8_hashes[name]]
            assert r8["schema"] == "insight_day/8", r8["schema"]
            assert r8["monitor"] == r7["monitor"], (r7["monitor"], r8["monitor"])
            assert cases.keys(r8) == cases.keys(r7), (cases.keys(r7), cases.keys(r8))
        except Exception as error:
            failures.append(f"/8 {name}: {type(error).__name__}: {error}")
    return failures


def check_v7(all_cases, v6_hashes, v7_hashes, published6, published7):
    """A /7 receipt without night_baselines: every tile other than resting_hr and hrv equals /6, and
    those two show their value with state "insufficient" (few_samples) instead of a verdict."""
    failures = []
    for name, _, _ in all_cases:
        if name not in v6_hashes or name not in v7_hashes:
            continue
        try:
            r6, r7 = published6[v6_hashes[name]], published7[v7_hashes[name]]
            assert r7["schema"] == "insight_day/7", r7["schema"]
            for t6 in r6["monitor"]:
                t7 = cases.tile(r7, t6["key"])
                if t6["key"] not in ("resting_hr", "hrv"):
                    assert t7 == t6, (t6, t7)
                elif t6["state"] in ("usual", "above", "below"):
                    assert (t7["state"], t7["state_reason"]) == ("insufficient", "few_samples"), t7
                    assert t7["value"] == t6["value"] and t7["as_of"] == t6["as_of"], (t6, t7)
                    assert t7["usual_low"] is None and t7["usual_high"] is None, t7
        except Exception as error:
            failures.append(f"/7 {name}: {type(error).__name__}: {error}")
    return failures


def rule_receipt(history=None, goal=None, anchor="watch", wake_minutes=None, tag=""):
    inputs = cases.v2_receipt(cases.receipt(mode="moderate" if not tag else "moderate", policy_rev=cases.POLICY_REV))
    for k in ("sleep_goal_h", "wake_times"):
        inputs.pop(k, None)
    inputs["policy_rev"] = cases.POLICY_REV
    if history is not None:
        inputs["sleep_history"] = history
    if anchor:
        inputs["sleep_anchor"] = cases.sleep_history(cases.DAY, {0: 400}, status="insufficient_history", source=anchor)[0]
    if goal is not None:
        inputs["sleep_goal_h"] = goal
    if wake_minutes is not None:
        inputs["wake_times"] = [{"date": cases.day_text(i + 1), "minutes": m} for i, m in enumerate(wake_minutes)]
    inputs["mode"] = "moderate"
    inputs["shown"] = [{"date": cases.day_text(1), "finding_key": "rule-" + tag, "direction": "x", "kind": "signal"}]  # unique hash
    return inputs


# name -> (receipt, expected sleep_need (hours, basis, n), expected typical wake, evening expected)
def v2_rule_cases():
    steps = lambda n, base: {o: base + o * 10 for o in range(1, n + 1)}
    eight = steps(8, 400)  # 410..480 minutes; middle pair 440, 450 -> 445 min
    return {
        "usual_even": (rule_receipt(cases.sleep_history(cases.DAY, eight), tag="a", wake_minutes=[300 + 10 * i for i in range(8)]),
                       (round(445 / 60, 3), "usual", 8), 340, True),
        "usual_odd": (rule_receipt(cases.sleep_history(cases.DAY, steps(7, 400)), tag="b", wake_minutes=[300 + 10 * i for i in range(7)]),
                      (round(440 / 60, 3), "usual", 7), 330, True),
        "six_nights": (rule_receipt(cases.sleep_history(cases.DAY, steps(6, 400)), tag="c", wake_minutes=[400] * 7),
                       (None, "none", 6), 400, False),
        "goal_wins": (rule_receipt(cases.sleep_history(cases.DAY, eight), goal=7.5, tag="d", wake_minutes=[400] * 7),
                      (7.5, "goal", 8), 400, True),
        "other_cohort": (rule_receipt(cases.sleep_history(cases.DAY, eight), anchor="phone", tag="e", wake_minutes=[400] * 7),
                         (None, "none", 0), 400, False),
        "provisional_nights": (rule_receipt(cases.sleep_history(cases.DAY, eight, finalization="provisional"), tag="f", wake_minutes=[400] * 7),
                               (None, "none", 0), 400, False),
        "no_anchor": (rule_receipt(cases.sleep_history(cases.DAY, eight), anchor=None, tag="g", wake_minutes=[400] * 7),
                      (None, "none", 0), 400, False),
        "six_wakes": (rule_receipt(cases.sleep_history(cases.DAY, eight), tag="h", wake_minutes=[400] * 6),
                      (round(445 / 60, 3), "usual", 8), None, False),
        "outside_window": (rule_receipt(cases.sleep_history(cases.DAY, {31: 400, 32: 400, 33: 400, 34: 400, 35: 400, 36: 400, 37: 400}),
                                        tag="i", wake_minutes=[400] * 7),
                           (None, "none", 0), 400, False),
        # unrepresentable numbers read as unknown for their receipt only (see V2_RAW)
        "huge_wake": (rule_receipt(cases.sleep_history(cases.DAY, eight), tag="j", wake_minutes=[100000000000000.0] * 7),
                      (round(445 / 60, 3), "usual", 8), None, False),
        "tiny_goal": (rule_receipt(cases.sleep_history(cases.DAY, eight), goal=424242.0, tag="k", wake_minutes=[400] * 7),
                      (round(445 / 60, 3), "usual", 8), 400, True),
        "huge_goal": (rule_receipt(cases.sleep_history(cases.DAY, eight), goal=424243.0, tag="l", wake_minutes=[400] * 7),
                      (round(445 / 60, 3), "usual", 8), 400, True),
        "tiny_wake_minutes": (rule_receipt(cases.sleep_history(cases.DAY, eight), tag="m", wake_minutes=[400] * 7 + [424244.0]),
                              (round(445 / 60, 3), "usual", 8), 400, True),
        "tiny_night_hours": (rule_receipt(cases.sleep_history(cases.DAY, {**eight, 9: 424245}),
                                          tag="n", wake_minutes=[400] * 7),
                             (round(445 / 60, 3), "usual", 8), 400, True),
    }


# Numbers a JSON encoder cannot write: the placeholder is replaced in the receipt text before it is stored.
V2_RAW = {"tiny_goal": ("424242.0", "1e-400"), "huge_goal": ("424243.0", "1e400"),
          "tiny_wake_minutes": ("424244.0", "1e-400"), "tiny_night_hours": ("7070.75", "1e-400")}


def insert_v2_rule_cases(cur):
    hashes = {}
    for name, (inputs, _, _, _) in v2_rule_cases().items():
        text = cases.sql_literal(inputs)
        if name in V2_RAW:
            old, new = V2_RAW[name]
            assert old in text, (name, old)
            text = text.replace(old, new)
        cur.execute(cases.insert_receipt_sql(text, 2))
        cur.execute("select input_hash from hdbt_decision_inputs where metric='insight_day' and formula_version=2 and inputs->'shown'->0->>'finding_key'=%s",
                    (inputs["shown"][0]["finding_key"],))
        hashes[name] = cur.fetchone()[0]
    return hashes


def check_v2_rules(hashes, published2):
    failures = []
    for name, (_, (hours, basis, n), wake, evening) in v2_rule_cases().items():
        try:
            r = published2[hashes[name]]
            need = r["sleep_need"]
            assert need["basis"] == basis and need["n"] == n, need
            if hours is None:
                assert need["hours"] is None, need
            else:
                assert abs(need["hours"] - hours) < 1e-9, (need, hours)
            assert need["window"] == {"from": cases.day_text(30), "to": cases.day_text(1)}, need["window"]
            assert r["typical_wake_min"] == wake, r["typical_wake_min"]
            assert (r["evening"] is not None) == evening, r["evening"]
            if evening:
                assert r["evening"]["basis"] == basis and r["evening"]["wake_min"] == wake, r["evening"]
        except Exception as error:
            failures.append(f"/2 rule {name}: {type(error).__name__}: {error}")
    return failures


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
    v2_names, v2_inputs = {}, {}
    for name, inputs, _ in all_cases:
        v2 = cases.v2_receipt(inputs)
        cur.execute(cases.insert_receipt_sql(cases.sql_literal(v2), 2))
        cur.execute("select input_hash from hdbt_decision_inputs where metric='insight_day' and formula_version=2 and inputs=%s::jsonb",
                    (json.dumps(v2),))
        row = cur.fetchone()
        if row:
            v2_names.setdefault(row[0], []).append(name)
            v2_inputs[name] = row[0]
    rule_hashes = insert_v2_rule_cases(cur)
    v3_hashes = {}
    # every third case: the /3 receipts share the build of the /1 and /2 models, so a full
    # replay would triple the dbt time of the CI job; the rules have their own /3 cases
    for position, (name, inputs, _) in enumerate(all_cases):
        if position % 3:
            continue
        v2 = cases.v2_receipt(inputs)
        cur.execute(cases.insert_receipt_sql(cases.sql_literal(v2), 3))
        cur.execute("select input_hash from hdbt_decision_inputs where metric='insight_day' and formula_version=3 and inputs=%s::jsonb",
                    (json.dumps(v2),))
        row = cur.fetchone()
        if row:
            v3_hashes[name] = row[0]
    v3_rule_hashes = insert_v3_rule_cases(cur)
    v4_hashes = {}
    for name in v3_hashes:  # the same third of the cases as /3
        inputs = next(i for n, i, _ in all_cases if n == name)
        v2 = cases.v2_receipt(inputs)
        cur.execute(cases.insert_receipt_sql(cases.sql_literal(v2), 4))
        cur.execute("select input_hash from hdbt_decision_inputs where metric='insight_day' and formula_version=4 and inputs=%s::jsonb",
                    (json.dumps(v2),))
        row = cur.fetchone()
        if row:
            v4_hashes[name] = row[0]
    v4_rule_hashes = insert_v4_rule_cases(cur)
    v5_hashes = {}
    for name in v3_hashes:  # the same third of the cases as /3
        inputs = next(i for n, i, _ in all_cases if n == name)
        v2 = cases.v2_receipt(inputs)
        cur.execute(cases.insert_receipt_sql(cases.sql_literal(v2), 5))
        cur.execute("select input_hash from hdbt_decision_inputs where metric='insight_day' and formula_version=5 and inputs=%s::jsonb",
                    (json.dumps(v2),))
        row = cur.fetchone()
        if row:
            v5_hashes[name] = row[0]
    v5_rule_hashes = insert_v5_rule_cases(cur)
    v6_hashes = {}
    for name in v3_hashes:
        inputs = next(i for n, i, _ in all_cases if n == name)
        v2 = cases.v2_receipt(inputs)
        cur.execute(cases.insert_receipt_sql(cases.sql_literal(v2), 6))
        cur.execute("select input_hash from hdbt_decision_inputs where metric='insight_day' and formula_version=6 and inputs=%s::jsonb",
                    (json.dumps(v2),))
        row = cur.fetchone()
        if row:
            v6_hashes[name] = row[0]
    v6_rule_hashes = insert_v6_rule_cases(cur)
    v7_hashes = {}
    for name in v3_hashes:
        inputs = next(i for n, i, _ in all_cases if n == name)
        v2 = cases.v2_receipt(inputs)
        cur.execute(cases.insert_receipt_sql(cases.sql_literal(v2), 7))
        cur.execute("select input_hash from hdbt_decision_inputs where metric='insight_day' and formula_version=7 and inputs=%s::jsonb",
                    (json.dumps(v2),))
        row = cur.fetchone()
        if row:
            v7_hashes[name] = row[0]
    v7_rule_hashes = insert_v7_rule_cases(cur)
    v8_hashes = {}
    for name in v3_hashes:
        inputs = next(i for n, i, _ in all_cases if n == name)
        v2 = cases.v2_receipt(inputs)
        cur.execute(cases.insert_receipt_sql(cases.sql_literal(v2), 8))
        cur.execute("select input_hash from hdbt_decision_inputs where metric='insight_day' and formula_version=8 and inputs=%s::jsonb",
                    (json.dumps(v2),))
        row = cur.fetchone()
        if row:
            v8_hashes[name] = row[0]
    v8_rule_hashes = insert_v7_rule_cases(cur, 8, NIGHT_FIXTURE_V8)
    cur.execute("insert into hdbt_i_decisions select metric,decision_key,input_hash from hdbt_decision_inputs")
    # receipts of the same day share the decision key; the model is keyed by hash
    with tempfile.TemporaryDirectory(prefix="insight-rules-") as tmp:
        run_dbt(Path(tmp))
    cur.execute("select input_hash, result from hdbt_w_insight")
    published = {h: r for h, r in cur.fetchall()}
    cur.execute("select input_hash, result from hdbt_w_insight_v2")
    published2 = {h: r for h, r in cur.fetchall()}
    cur.execute("select input_hash, result from hdbt_w_insight_v3")
    published3 = {h: r for h, r in cur.fetchall()}
    cur.execute("select input_hash, result from hdbt_w_insight_v4")
    published4 = {h: r for h, r in cur.fetchall()}
    cur.execute("select input_hash, result from hdbt_w_insight_v5")
    published5 = {h: r for h, r in cur.fetchall()}
    cur.execute("select input_hash, result from hdbt_w_insight_v6")
    published6 = {h: r for h, r in cur.fetchall()}
    cur.execute("select input_hash, result from hdbt_w_insight_v7")
    published7 = {h: r for h, r in cur.fetchall()}
    cur.execute("select input_hash, result from hdbt_w_insight_v8")
    published8 = {h: r for h, r in cur.fetchall()}
    failures = []
    for name, inputs, check in all_cases:
        h = next(h for h, ns in names.items() if name in ns)
        try:
            assert h in published, "no result"
            check(published[h])
        except Exception as error:  # report every failing case, not only the first
            failures.append(f"{name}: {type(error).__name__}: {error}")
    assert len(published) == len(names), (len(published), len(names))
    failures += check_v2(all_cases, names, published, v2_inputs, published2)
    failures += check_v2_rules(rule_hashes, published2)
    failures += check_v3(all_cases, v2_inputs, v3_hashes, published2, published3)
    failures += check_v3_rules(v3_rule_hashes, published3)
    failures += check_v4(all_cases, v3_hashes, v4_hashes, published3, published4)
    failures += check_v4_rules(v4_rule_hashes, published4)
    failures += check_v5(all_cases, v3_hashes, v5_hashes, published3, published5)
    failures += check_v5_rules(v5_rule_hashes, published5)
    failures += check_v6(all_cases, v5_hashes, v6_hashes, published5, published6)
    failures += check_v6_rules(v6_rule_hashes, published5, published6)
    failures += check_v7(all_cases, v6_hashes, v7_hashes, published6, published7)
    failures += check_v7_rules(v7_rule_hashes, published7)
    failures += check_v8(all_cases, v7_hashes, v8_hashes, published7, published8)
    failures += check_v7_rules(v8_rule_hashes, published8, 8, NIGHT_FIXTURE_V8)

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
