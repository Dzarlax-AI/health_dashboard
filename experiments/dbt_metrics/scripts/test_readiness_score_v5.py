#!/usr/bin/env python3
"""Golden and paired-removal cases for readiness_score_v5 on a disposable local PostgreSQL 17 cluster.

  python3 test_readiness_score_v5.py --pg-bin /opt/homebrew/opt/postgresql@17/bin \
      --dbt /path/to/dbt --port 55494 --dir /private/tmp/.../pgu2 [--regen]

Inputs and wanted values live in fixtures/golden/readiness_v5_cases.json. The wanted values are
produced (--regen) and re-checked on every run by `reference`, a pure-Python implementation of the
formula written from the plan, independent of the SQL. The macro output must equal the golden
file. The paired tests below compare the 3-component case against the case with one channel removed.
The cluster is created, used and removed here.
"""
import argparse
import json
import math
import os
import shutil
import statistics
import subprocess
import sys
from datetime import date, timedelta
from pathlib import Path

PILOT = Path(__file__).resolve().parents[1]
GOLDEN = PILOT / 'fixtures' / 'golden' / 'readiness_v5_cases.json'
D = date(2026, 3, 31)
COHORT = dict(device='Apple Watch', epoch='e2', method='median')
HRV_COHORT = dict(device='Apple Watch', epoch='e2', method='sdnn')


def iso(offset):
    return (D - timedelta(days=offset)).isoformat()


def nights(values, cohort=COHORT, n=40):
    """values: {days_back: value}"""
    return [dict(date=iso(k), value=v, n=n, coverage_h=7.0, points_version='x', **cohort)
            for k, v in sorted(values.items())]


# 16 baseline nights (days back 7..29, some missing), recent nights 1..6, today 0.
HR_BASE = {7: 54, 8: 55, 9: 53, 11: 56, 12: 54, 13: 52, 15: 55, 16: 57, 18: 53, 19: 54, 21: 56, 22: 55, 24: 53, 26: 54, 28: 55, 29: 56}
HR_RECENT = {1: 53, 2: 52, 3: 54, 5: 51, 6: 52}
HRV_BASE = {7: 40, 8: 44, 9: 38, 11: 42, 12: 41, 13: 45, 15: 39, 16: 43, 18: 40, 19: 42, 21: 44, 22: 41, 24: 39, 26: 42, 28: 43, 29: 40}
HRV_RECENT = {1: 46, 2: 48, 3: 44, 5: 47, 6: 45}
SLEEP = [7.4, 7.0, 7.6, 7.2, 7.1, 7.5, 7.3, 7.2, 7.4, 7.0, 7.3, 7.5, 7.1, 7.2, 7.4, 7.3, 7.0, 7.2, 7.5, 7.1]


def base(**over):
    c = dict(target_date=D.isoformat(), reader='morning',
             night_hr=nights({0: 55, **HR_RECENT, **HR_BASE}),
             night_hrv=nights({0: 41, **HRV_RECENT, **HRV_BASE}, HRV_COHORT, n=5),
             night_hrv_quality='final', sleep=SLEEP, sleep_present=True, low_sleep_quality=False,
             illness='', headline='', hrv_provisional=False, hrv_samples=5)
    c.update(over)
    return c


def build_cases():
    k = {}
    k['full_three'] = base()
    k['drop_hr_only'] = base(night_hr=[])
    k['drop_hrv_only'] = base(night_hrv=[], night_hrv_quality=None)
    k['drop_hr_night_missing_but_history'] = base(night_hr=nights({**HR_RECENT, **HR_BASE}))
    k['drop_hrv_night_missing_but_history'] = base(night_hrv=nights({**HRV_RECENT, **HRV_BASE}, HRV_COHORT), night_hrv_quality=None)
    # HRV n = 3: limited quality, old provisional/sparse receipt fields set; never capped.
    k['hrv_n3_limited'] = base(night_hrv=nights({0: 41, **HRV_RECENT, **HRV_BASE}, HRV_COHORT, n=3),
                               night_hrv_quality='limited', hrv_provisional=True, hrv_samples=3)
    k['hrv_n5_same_values'] = base(night_hrv=nights({0: 41, **HRV_RECENT, **HRV_BASE}, HRV_COHORT, n=5), night_hrv_quality='final')
    k['hrv_high_z_n3_not_capped'] = base(night_hr=nights({0: 49, **HR_RECENT, **HR_BASE}), night_hrv=nights({0: 70, **HRV_RECENT, **HRV_BASE}, HRV_COHORT, n=3),
                                         night_hrv_quality='limited', hrv_provisional=True, hrv_samples=3)
    # baseline boundary: 7 baseline nights present, 6 baseline nights.
    seven = {7: 40, 9: 42, 12: 41, 15: 39, 18: 43, 21: 44, 24: 40}
    k['hrv_baseline_7_nights'] = base(night_hrv=nights({0: 41, **seven}, HRV_COHORT, n=5))
    six = dict(list(seven.items())[:6])
    k['hrv_baseline_6_nights'] = base(night_hrv=nights({0: 41, **six}, HRV_COHORT, n=5))
    # calendar edges: day -29 is baseline, day -30 is outside, day -7 baseline, day -6 recent, day +1 ignored.
    edge = {7: 40, 8: 41, 9: 42, 10: 43, 11: 44, 12: 45, 29: 46}
    k['hr_window_inside_29'] = base(night_hr=nights({0: 44, **edge}))
    k['hr_window_outside_30'] = base(night_hr=nights({0: 44, **edge, 30: 90, -1: 95}))
    # another cohort never enters the baseline: 6 own nights + 10 of another device.
    own = dict(list(HR_BASE.items())[:6])
    other = {k2: v for k2, v in HR_BASE.items() if k2 not in own}
    k['hr_other_cohort_excluded'] = base(night_hr=nights({0: 55, **own}) + nights(other, dict(device='Oura', epoch='e2', method='median')))
    k['hr_other_epoch_excluded'] = base(night_hr=nights({0: 55, **own}) + nights(other, dict(device='Apple Watch', epoch='initial', method='median')))
    k['hr_zero_spread'] = base(night_hr=nights({0: 55, **{kk: 54 for kk in HR_BASE}, **HR_RECENT}))
    k['hrv_zero_spread'] = base(night_hrv=nights({0: 41, **{kk: 42 for kk in HRV_BASE}}, HRV_COHORT, n=5))
    # one or no component left
    k['only_sleep'] = base(night_hr=[], night_hrv=[], night_hrv_quality=None)
    k['only_hr'] = base(night_hrv=[], night_hrv_quality=None, sleep=[])
    k['no_components'] = base(night_hr=[], night_hrv=[], night_hrv_quality=None, sleep=[])
    k['hr_hrv_without_sleep'] = base(sleep=[], sleep_present=False)
    # caps kept from v4 (illness, headline, sleep quality), applied after renormalisation
    k['cap_low_sleep_quality'] = base(low_sleep_quality=True, night_hr=nights({0: 49, **HR_RECENT, **HR_BASE}), night_hrv=nights({0: 55, **HRV_RECENT, **HRV_BASE}, HRV_COHORT, n=5))
    k['cap_illness_high'] = base(illness='high', night_hr=nights({0: 49, **HR_RECENT, **HR_BASE}), night_hrv=nights({0: 55, **HRV_RECENT, **HRV_BASE}, HRV_COHORT, n=5))
    k['cap_illness_moderate'] = base(illness='moderate', night_hr=nights({0: 49, **HR_RECENT, **HR_BASE}), night_hrv=nights({0: 55, **HRV_RECENT, **HRV_BASE}, HRV_COHORT, n=5))
    k['cap_headline_stress'] = base(headline='stress', night_hr=nights({0: 45, **HR_RECENT, **HR_BASE}), night_hrv=nights({0: 70, **HRV_RECENT, **HRV_BASE}, HRV_COHORT, n=5))
    k['drop_hr_cap_headline_stress'] = base(headline='stress', night_hr=[], night_hrv=nights({0: 70, **HRV_RECENT, **HRV_BASE}, HRV_COHORT, n=5))
    k['history_reader_full'] = base(reader='history')
    k['history_reader_no_sleep_present_flag'] = base(reader='history', sleep_present=False)
    k['morning_sleep_not_present'] = base(sleep_present=False)
    k['extreme_low_hr_high_hrv'] = base(night_hr=nights({0: 40, **HR_RECENT, **HR_BASE}), night_hrv=nights({0: 95, **HRV_RECENT, **HRV_BASE}, HRV_COHORT, n=5))
    k['extreme_high_hr_low_hrv'] = base(night_hr=nights({0: 80, **HR_RECENT, **HR_BASE}), night_hrv=nights({0: 10, **HRV_RECENT, **HRV_BASE}, HRV_COHORT, n=5))
    return k


def reference(c):
    """Formula 5 written from the plan: independent of the SQL macro."""
    d0 = date.fromisoformat(c['target_date'])

    def channel(arr):
        arr = arr or []
        today = [r for r in arr if r['date'] == d0.isoformat()]
        if not today:
            return None, 'missing_night_value', None
        t = today[0]
        same = [r for r in arr if (r['device'], r['epoch'], r['method']) == (t['device'], t['epoch'], t['method'])]
        age = lambda r: (d0 - date.fromisoformat(r['date'])).days
        recent = [r['value'] for r in same if 0 <= age(r) <= 6]
        basev = [r['value'] for r in same if 7 <= age(r) <= 29]
        if len(basev) < 7:
            return None, 'insufficient_observations', len(basev)
        m, sd = statistics.mean(basev), statistics.pstdev(basev)
        zt = 0 if sd < 1e-9 else (t['value'] - m) / sd
        zr = 0 if sd < 1e-9 else (statistics.mean(recent) - m) / sd
        return (zt, zr), None, len(basev)

    hr, hr_reason, hr_bn = channel(c['night_hr'])
    hv, hv_reason, hv_bn = channel(c['night_hrv'])
    num = den = 0.0
    used = []
    if hv:
        num += (0.6 * hv[0] + 0.4 * hv[1]) * 0.40
        den += 0.40
        used.append('hrv')
    if hr:
        num += (-0.6 * hr[0] - 0.4 * hr[1]) * 0.25
        den += 0.25
        used.append('rhr')
    sl = c['sleep'] or []
    sz = None
    if len(sl) >= 9 and (c['reader'] == 'history' or c['sleep_present']):
        rec, basev = sl[:7], sl[7:]
        sd = statistics.pstdev(basev)
        raw = 0 if sd < 1e-9 else 0.6 * ((sl[0] - statistics.mean(basev)) / sd) + 0.4 * ((statistics.mean(rec) - statistics.mean(basev)) / sd)
        z = min(1.0, max(-2.5, raw))
        r = statistics.mean(rec)
        z += -1.5 if r < 5 else -1 if r < 5.5 else -0.5 if r < 6 else -1 if r >= 10 else -0.5 if r >= 9.5 else 0
        rsd = statistics.pstdev(rec)
        z += 0 if r < 0.1 else -0.5 if rsd / r * 100 > 25 else -0.25 if rsd / r * 100 > 15 else 0
        sz = z
        num += z * 0.35
        den += 0.35
        used.append('sleep')
    want = dict(rhr_baseline_n=hr_bn, hrv_baseline_n=hv_bn, rhr_skip_reason=hr_reason, hrv_skip_reason=hv_reason,
                components_used=len(used), components_present=sorted(used))
    if len(used) < 2:
        want.update(status='no_components' if not used else 'insufficient_components', raw_score=None, display_score=None,
                    cap_reason=None, confidence=None, components_basis=None)
        return want
    raw = math.floor(min(100, max(0, 70 + 15 * num / den)) + 0.5)
    disp, cap = raw, None
    if c['reader'] == 'morning':
        if c['low_sleep_quality']:
            disp = min(65, max(0, disp - 10))
        if c['illness'] == 'high':
            cap, disp = 'illness_suspicion_high', min(45, disp)
        elif c['illness'] == 'moderate':
            cap, disp = 'illness_suspicion_moderate', min(65, disp)
        elif c['low_sleep_quality']:
            cap, disp = 'sleep_quality_low', min(65, disp)
        elif disp > 65 and c['headline'] in ('stress', 'sleep_debt'):
            cap, disp = c['headline'] + '_headline', min(65, disp)
    want.update(status='calculated', raw_score=raw, display_score=disp, cap_reason=cap,
                confidence=(None if c['reader'] != 'morning' else 'low' if c['illness'] == 'high' else 'provisional' if cap else 'final'),
                components_basis='full' if len(used) == 3 else 'partial')
    return want


def ddl(cases):
    q = lambda s: "'" + s.replace("'", "''") + "'"
    rows = ',\n'.join(f"({q(n)},{q(json.dumps(c))}::jsonb)" for n, c in cases.items())
    return f"""create schema source_data;
create table source_data.readiness_v5_inputs(case_name text primary key, input jsonb not null);
insert into source_data.readiness_v5_inputs values {rows};"""


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('--pg-bin', default='/opt/homebrew/opt/postgresql@17/bin')
    ap.add_argument('--dbt', required=True)
    ap.add_argument('--port', type=int, default=55494)
    ap.add_argument('--dir', required=True)
    ap.add_argument('--regen', action='store_true', help='rewrite the golden file from the Python reference')
    a = ap.parse_args()
    cases = build_cases()
    if a.regen:
        GOLDEN.write_text('{\n' + ',\n'.join(json.dumps(n) + ': ' + json.dumps(dict(input=c, want=reference(c)), sort_keys=True, separators=(',', ':')) for n, c in sorted(cases.items())) + '\n}\n')
        print('golden regenerated:', len(cases), 'cases')
    golden = json.loads(GOLDEN.read_text())
    failed = []
    if set(golden) != set(cases) or any(golden[n]['input'] != json.loads(json.dumps(c)) for n, c in cases.items()):
        failed.append('golden inputs differ from the case builder (run --regen)')
    for n, c in cases.items():
        if n in golden and golden[n]['want'] != reference(c):
            failed.append(f'reference != golden: {n}')
    pg, base_dir = Path(a.pg_bin), Path(a.dir)
    data = base_dir / 'pg'
    env = dict(os.environ, LC_ALL='en_US.UTF-8', PGHOST='127.0.0.1', PGPORT=str(a.port), PGUSER='postgres', DBT_PILOT_PORT=str(a.port))
    psql = lambda sql, db='postgres': subprocess.run([str(pg / 'psql'), '-X', '-q', '-v', 'ON_ERROR_STOP=1', '-d', db, '-At', '-F', '\t', '-c', sql],
                                                     env=env, check=True, capture_output=True, text=True).stdout
    base_dir.mkdir(parents=True, exist_ok=True)
    subprocess.run([str(pg / 'initdb'), '-D', str(data), '-U', 'postgres', '--auth=trust'], env=env, check=True, capture_output=True)
    subprocess.run([str(pg / 'pg_ctl'), '-D', str(data), '-o', f'-p {a.port} -k {base_dir}', '-w', 'start', '-l', str(base_dir / 'pg.log')], env=env, check=True, capture_output=True)
    try:
        psql("create role pilot_dbt login superuser password 'synthetic-only'")
        psql('create database hp_dbt_pilot')
        db = 'hp_dbt_pilot'
        (base_dir / 'fixture.sql').write_text(ddl({n: c for n, c in cases.items()}))
        subprocess.run([str(pg / 'psql'), '-X', '-q', '-v', 'ON_ERROR_STOP=1', '-d', db, '-f', str(base_dir / 'fixture.sql')], env=env, check=True, capture_output=True)
        prof = base_dir / 'profiles'
        prof.mkdir(exist_ok=True)
        shutil.copy(PILOT / 'profiles.yml.example', prof / 'profiles.yml')
        r = subprocess.run([a.dbt, 'run', '--select', 'readiness_score_v5_cases', '--project-dir', str(PILOT), '--profiles-dir', str(prof),
                            '--target-path', str(base_dir / 'target'), '--log-path', str(base_dir / 'logs'),
                            '--vars', '{readiness_score_v5_cases: true}'], env=env, capture_output=True, text=True)
        print(r.stdout[-1500:])
        if r.returncode:
            print(r.stderr[-1500:])
            failed.append('dbt run')
        else:
            out = psql("select case_id, to_jsonb(s) from dbt_output.readiness_score_v5_cases s", db)
            got = {l.split('\t')[0]: json.loads(l.split('\t')[1]) for l in out.splitlines() if l}
            for n, g in golden.items():
                row, bad = got.get(n), []
                if row is None:
                    bad.append('no row')
                else:
                    for key, v in g['want'].items():
                        if row.get(key) != v:
                            bad.append(f'{key}: expected {v!r} got {row.get(key)!r}')
                print(('PASS ' if not bad else 'FAIL ') + n + ('' if not bad else '  ' + '; '.join(bad)))
                if bad:
                    failed.append(n)
            failed += paired(got)
    finally:
        subprocess.run([str(pg / 'pg_ctl'), '-D', str(data), '-m', 'immediate', 'stop'], env=env, capture_output=True)
        shutil.rmtree(base_dir, ignore_errors=True)
    print('\nFAILED: ' + '; '.join(failed) if failed else '\nALL PASSED')
    sys.exit(1 if failed else 0)


def paired(g):
    """Paired removal tests on the macro output: one channel removed, nothing else changes."""
    bad = []
    full, no_hr, no_hrv = g['full_three'], g['drop_hr_only'], g['drop_hrv_only']

    def renorm(contribs, weights):
        return math.floor(min(100, max(0, 70 + 15 * sum(contribs) / sum(weights))) + 0.5)

    def check(name, cond, msg):
        print(('PASS ' if cond else 'FAIL ') + name)
        if not cond:
            bad.append(f'{name}: {msg}')

    check('full_three_label', full['components_used'] == 3 and full['components_basis'] == 'full', 'expected 3 of 3')
    for name, row, kept, w in (('drop_hr_only', no_hr, ('hrv_contribution', 'sleep_contribution'), (0.40, 0.35)),
                               ('drop_hrv_only', no_hrv, ('rhr_contribution', 'sleep_contribution'), (0.25, 0.35))):
        label = f"по {row['components_used']} из {row['components_total']}"
        check(f'{name}_label', label == 'по 2 из 3' and row['components_basis'] == 'partial', label)
        check(f'{name}_no_cap_no_penalty', row['cap_reason'] is None and row['evidence_reason'] is None
              and row['after_evidence'] == row['raw_score'] == row['display_score'] and row['confidence'] == 'final', str(row))
        # the remaining components contribute exactly what they contribute in the full case
        check(f'{name}_same_contributions', all(abs(row[k] - full[k]) < 1e-12 for k in kept), 'contribution changed')
        check(f'{name}_renormalized', row['raw_score'] == renorm([full[k] for k in kept], w), 'score is not the renormalized one')
        check(f'{name}_sleep_penalties_unchanged', row['sleep_duration_penalty'] == full['sleep_duration_penalty']
              and row['sleep_variability_penalty'] == full['sleep_variability_penalty'], 'penalty changed')
    # HRV n = 3 with the old provisional/sparse receipt fields: same score as n = 5, no cap.
    n3, n5 = g['hrv_n3_limited'], g['hrv_n5_same_values']
    check('hrv_n3_not_capped', n3['cap_reason'] is None and n3['display_score'] == n5['display_score'] == n3['raw_score']
          and n3['hrv_quality'] == 'limited' and n3['hrv_night_n'] == 3 and n5['hrv_quality'] == 'final', str(n3))
    hi = g['hrv_high_z_n3_not_capped']
    check('hrv_n3_high_z_above_65', hi['display_score'] > 65 and hi['cap_reason'] is None, f"{hi['display_score']} {hi['cap_reason']}")
    return bad


if __name__ == '__main__':
    main()
