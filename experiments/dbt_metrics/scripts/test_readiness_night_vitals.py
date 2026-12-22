#!/usr/bin/env python3
"""Fixture cases for readiness_night_vitals_v1 on a disposable local PostgreSQL 17 cluster.

  python3 test_readiness_night_vitals.py --pg-bin /opt/homebrew/opt/postgresql@17/bin \
      --dbt /path/to/dbt --port 55493 --dir /private/tmp/.../pgu1

The cluster is created, used and removed here. Each case owns one wake date; the expected values
are computed below from the fixture definition (hand-written windows), independently of the SQL.
"""
import argparse
import json
import os
import shutil
import statistics
import subprocess
import sys
import tempfile
from datetime import datetime, timedelta, timezone
from pathlib import Path

PILOT = Path(__file__).resolve().parents[1]
UTC = timezone.utc


def T(wd, hhmm, day=0):
    """Instant at HH:MM UTC on wake date + day (day=-1: the evening before)."""
    d = datetime.strptime(wd, '%Y-%m-%d').replace(tzinfo=UTC) + timedelta(days=day)
    h, m = hhmm.split(':')
    return d.replace(hour=int(h), minute=int(m))


def txt(t, off=0):
    """Stored date text: local wall time with the numeric offset. off in minutes or a function of t."""
    o = off(t) if callable(off) else off
    sign = '+' if o >= 0 else '-'
    loc = t + timedelta(minutes=o)
    return f"{loc:%Y-%m-%d %H:%M:%S} {sign}{abs(o) // 60:02d}{abs(o) % 60:02d}"


def q(v):
    return 'null' if v is None else "'" + str(v).replace("'", "''") + "'"


class Fx:
    def __init__(self):
        self.nights, self.eps, self.pts, self.hrv_rows, self.expect = [], [], [], [], []
        self.hr_log = {}   # case -> list of (source, t, qty, quality)
        self.hrv_log = {}  # case -> list of (source, qty, included)

    def night(self, wd, owner='AutoSleep', complete='complete', plausible='plausible', cover=None):
        self.nights.append((wd, owner, complete, plausible, cover))

    def ep(self, wd, eid, start, end, owner='AutoSleep', state='complete'):
        self.eps.append((wd, eid, start, end, owner, state))

    def stage(self, owner, stage, start, hours, off=0):
        self.pts.append(('sleep_' + stage, txt(start, off), hours, 'hr', owner, 'ok', 'live'))

    def stages(self, owner, start, plan, off=0):
        t = start
        for stage, h in plan:
            self.stage(owner, stage, t, h, off)
            t += timedelta(hours=h)

    def hr(self, case, src, start, end, step=5, fn=None, off=0, quality='ok', dup_off=None, every=1):
        t, i = start, 0
        while t < end:
            v = fn(t, i) if fn else 50 + (i % 7)
            self.pts.append(('heart_rate', txt(t, off), v, 'count/min', src, quality, 'live'))
            self.hr_log.setdefault(case, []).append((src, t, v, quality))
            if dup_off is not None and i % every == 0:
                self.pts.append(('heart_rate', txt(t, dup_off), v, 'count/min', src, quality, 'live'))
            t += timedelta(minutes=step)
            i += 1

    def hr_point(self, case, src, t, v, off=0, quality='ok'):
        self.pts.append(('heart_rate', txt(t, off), v, 'count/min', src, quality, 'live'))
        self.hr_log.setdefault(case, []).append((src, t, v, quality))

    def hrv(self, case, src, t, v, inc, kind='timestamp', end=None, method='sdnn', quality='ok', off=0,
            channel='sample', contract=False, status_reason=None):
        # contract=True: the observation comes from a receipt of the live JSON metrics contract.
        d = txt(t, off)
        self.hrv_rows.append((d, src, v, quality, 'ms', method, channel, kind, t, end if kind == 'interval' else None, contract))
        self.hrv_log.setdefault(case, []).append((src, v, inc))

    def case(self, name, wd, win=None, hr_src=None, hrv_src=None, **extra):
        e = dict(extra)
        hr_win = win or []
        pts = {}
        for src, t, v, quality in self.hr_log.get(name, []):
            if quality == 'ok' and src == hr_src and any(lo <= t < hi for lo, hi in hr_win):
                pts.setdefault(t, set()).add(v)
        vals = [next(iter(s)) for s in pts.values() if len(s) == 1]
        if hr_src is not None:
            e.update(hr_value=statistics.median(vals), hr_n=len(vals), hr_source=hr_src,
                     hr_reason=None, hr_device_differs_from_owner=hr_src != extra.get('owner_source', 'AutoSleep'))
        hv = [v for src, v, inc in self.hrv_log.get(name, []) if inc and src == hrv_src]
        if hrv_src is not None:
            e.update(hrv_value=statistics.median(hv), hrv_n=len(hv), hrv_source=hrv_src, hrv_reason=None,
                     hrv_quality='final' if len(hv) >= 4 else 'limited')
        if win is not None:
            e['window_hours'] = sum((hi - lo).total_seconds() for lo, hi in win) / 3600
        self.expect.append((name, wd, e))


def std_plan():
    return [('core', 2.0), ('deep', 1.5), ('core', 2.0), ('rem', 1.5), ('awake', 0.25), ('core', 0.75)]


def build():
    f = Fx()
    n = 0

    def wd():
        nonlocal n
        n += 1
        return (datetime(2026, 3, 31) + timedelta(days=n)).strftime('%Y-%m-%d')   # 03-02 ..

    def full(name, d, owner='AutoSleep', start='22:30', end='06:30'):
        """Staged standard night, owner AutoSleep. Returns the asleep window."""
        s, e = T(d, start, -1), T(d, end)
        f.night(d, owner)
        f.ep(d, name, s, e, owner)
        f.stages(owner, s, std_plan())
        return [(s, T(d, '05:30')), (T(d, '05:45'), e)]

    def inside(win):
        return lambda t, i: 50 + (i % 7) if any(lo <= t < hi for lo, hi in win) else 90

    # 1 baseline: every exclusion rule of the plan at once.
    d = wd(); nm = 'baseline_clean_night'
    win = full(nm, d)
    f.hr(nm, 'Apple Watch', T(d, '20:00', -1), T(d, '14:00'), 5, inside(win))
    for m in ('23:01', '01:01'):
        f.hr_point(nm, 'Apple Watch', T(d, m, -1 if m > '12:00' else 0), 120, quality='suspect')
    for h, v in (('23:30', 34), ('00:30', 36), ('02:30', 40), ('04:30', 44)):
        f.hrv(nm, 'Apple Watch', T(d, h, -1 if h > '12:00' else 0), v, True)
    f.hrv(nm, 'Apple Watch', T(d, '03:00'), 38, True, 'interval', T(d, '03:05'))
    f.hrv(nm, 'Apple Watch', T(d, '22:20', -1), 90, False, 'interval', T(d, '22:40', -1))  # crosses boundary
    f.hrv(nm, 'Apple Watch', T(d, '01:10'), 90, False, method='rmssd')
    f.hrv(nm, 'Apple Watch', T(d, '01:20'), 90, False, quality='suspect')
    f.hrv(nm, 'Apple Watch', T(d, '05:35'), 90, False)    # inside the awake gap
    f.hrv(nm, 'Apple Watch', T(d, '14:00'), 90, False)    # daytime
    f.case(nm, d, win, 'Apple Watch', 'Apple Watch', night_reason=None, window_basis='staged', n_segments=1,
           window_hour_slots=8, hr_hours_hit=8, hr_epoch='e2', hr_method='median',
           hr_cohort='Apple Watch | e2 | median', hrv_cohort='Apple Watch | e2 | sdnn', hrv_n=5, hrv_value=38,
           hrv_quality='final', hr_device_differs_from_owner=True, anchor_episode_id=nm)

    # 2 split night + a day nap after waking
    d = wd(); nm = 'split_night_plus_day_nap'
    a0, a1, b0, b1 = T(d, '22:30', -1), T(d, '02:30'), T(d, '03:00'), T(d, '06:30')
    f.night(d); f.ep(d, 'A', a0, a1); f.ep(d, 'B', b0, b1); f.ep(d, 'nap', T(d, '14:00'), T(d, '15:00'))
    f.stage('AutoSleep', 'core', a0, 4); f.stage('AutoSleep', 'core', b0, 3.5); f.stage('AutoSleep', 'core', T(d, '14:00'), 1)
    f.hr(nm, 'Apple Watch', T(d, '20:00', -1), T(d, '16:00'), 5, lambda t, i: 55 + (i % 5) if not (T(d, '14:00') <= t < T(d, '15:00')) else 99)
    f.case(nm, d, [(a0, a1), (b0, b1)], 'Apple Watch', None, night_reason=None, n_segments=2, anchor_episode_id='A',
           window_basis='staged')

    # 3 gap tests (anchor 22:30-06:30, earlier sleep of 1 h ending `gap` minutes before the anchor)
    def gap_case(nm, gap, expect):
        d = wd(); a0, a1 = T(d, '22:30', -1), T(d, '06:30')
        n0 = a0 - timedelta(minutes=gap + 60)
        f.night(d); f.ep(d, 'anchor', a0, a1, ); f.ep(d, 'earlier', n0, n0 + timedelta(hours=1))
        f.stage('AutoSleep', 'core', a0, 8); f.stage('AutoSleep', 'core', n0, 1)
        f.hr(nm, 'Apple Watch', n0 - timedelta(hours=1), T(d, '09:00'), 5)
        f.hrv(nm, 'Apple Watch', T(d, '01:00'), 30, True); f.hrv(nm, 'Apple Watch', T(d, '02:00'), 31, True)
        f.hrv(nm, 'Apple Watch', T(d, '03:00'), 32, True)
        if expect == 'joined':
            f.case(nm, d, [(n0, n0 + timedelta(hours=1)), (a0, a1)], 'Apple Watch', 'Apple Watch', night_reason=None, n_segments=2)
        elif expect == 'separate':
            f.case(nm, d, [(a0, a1)], 'Apple Watch', 'Apple Watch', night_reason=None, n_segments=1)
        else:
            f.case(nm, d, None, night_reason='ambiguous_segment', hr_value=None, hr_reason='ambiguous_segment',
                   hrv_value=None, hrv_reason='ambiguous_segment', window_hours=None)
    gap_case('evening_nap_gap_90min', 90, 'ambiguous')
    gap_case('evening_nap_gap_110min_under_2h', 110, 'ambiguous')
    gap_case('gap_exactly_60min_joined', 60, 'joined')
    gap_case('gap_61min_ambiguous', 61, 'ambiguous')
    gap_case('gap_exactly_3h_ambiguous', 180, 'ambiguous')
    gap_case('gap_181min_separate_sleep', 181, 'separate')

    # overlapping episodes with overlapping stage rows
    d = wd(); nm = 'overlapping_episodes'
    s, e = T(d, '22:30', -1), T(d, '06:30')
    f.night(d); f.ep(d, 'E1', s, T(d, '04:00')); f.ep(d, 'E2', T(d, '03:00'), e)
    f.stage('AutoSleep', 'core', s, 5.5); f.stage('AutoSleep', 'core', T(d, '03:00'), 3.5)
    f.hr(nm, 'Apple Watch', s, e, 5)
    f.case(nm, d, [(s, e)], 'Apple Watch', None, night_reason=None, n_segments=2, window_hours=8, hr_n=96)

    # DST: repeated autumn hour (Europe/Belgrade 2026-10-25), elapsed 8 h
    nm = 'dst_autumn_repeated_hour'; d = '2026-10-25'
    s, e = datetime(2026, 10, 24, 21, 30, tzinfo=UTC), datetime(2026, 10, 25, 5, 30, tzinfo=UTC)
    off = lambda t: 120 if t < datetime(2026, 10, 25, 1, 0, tzinfo=UTC) else 60
    f.night(d); f.ep(d, nm, s, e); f.stage('AutoSleep', 'core', s, 8, off)
    f.hr(nm, 'Apple Watch', s, e, 5, off=off)
    f.case(nm, d, [(s, e)], 'Apple Watch', None, hr_n=96, window_hour_slots=8, hr_hours_hit=8, hr_coverage=1.0)

    # DST: spring gap (2026-03-29), elapsed 7 h although the local clock shows 8
    nm = 'dst_spring_gap'; d = '2026-03-29'
    s, e = datetime(2026, 3, 28, 22, 0, tzinfo=UTC), datetime(2026, 3, 29, 5, 0, tzinfo=UTC)
    off = lambda t: 60 if t < datetime(2026, 3, 29, 1, 0, tzinfo=UTC) else 120
    f.night(d); f.ep(d, nm, s, e); f.stage('AutoSleep', 'core', s, 7, off)
    f.hr(nm, 'Apple Watch', s, e, 5, off=off)
    f.case(nm, d, [(s, e)], 'Apple Watch', None, hr_n=84, window_hour_slots=7, hr_hours_hit=7, hr_coverage=1.0)

    # travel across midnight: the stored offset changes from +0100 to +0900
    d = wd(); nm = 'travel_midnight_offset_change'
    s, e = T(d, '21:00', -1), T(d, '05:00')
    off = lambda t: 60 if t < T(d, '00:00') else 540
    f.night(d); f.ep(d, nm, s, e); f.stage('AutoSleep', 'core', s, 8, off)
    f.hr(nm, 'Apple Watch', s, e, 5, off=off)
    f.hr_point(nm, 'Apple Watch', e + timedelta(minutes=1), 99, off=off)  # one minute after the window
    f.case(nm, d, [(s, e)], 'Apple Watch', None, hr_n=96, window_hour_slots=8)

    # ambiguous stage labels: deep and awake overlap core; awake wins
    d = wd(); nm = 'overlapping_stage_labels_awake_wins'
    s, e = T(d, '22:30', -1), T(d, '06:30')
    f.night(d); f.ep(d, nm, s, e)
    f.stage('AutoSleep', 'core', s, 8); f.stage('AutoSleep', 'deep', T(d, '02:00'), 1); f.stage('AutoSleep', 'awake', T(d, '02:30'), 0.25)
    win = [(s, T(d, '02:30')), (T(d, '02:45'), e)]
    f.hr(nm, 'Apple Watch', s, e, 5)
    f.case(nm, d, win, 'Apple Watch', None, night_reason=None, window_basis='staged', window_hours=7.75)

    # coarse sources: only sleep_unspecified (60 % of the episode) or no stages at all
    for nm, stg in (('source_only_unspecified', True), ('source_without_stages', False)):
        d = wd(); s, e = T(d, '22:30', -1), T(d, '06:30')
        f.night(d); f.ep(d, nm, s, e)
        if stg:
            f.stage('AutoSleep', 'unspecified', s, 5)
        f.hr(nm, 'Apple Watch', s, e, 5)
        f.case(nm, d, [(s, e)], 'Apple Watch', None, night_reason=None, window_basis='whole_episode', hr_n=96, window_hours=8)

    # duplicate instants (UTC and local renderings of one observation)
    d = wd(); nm = 'duplicate_instants'
    s, e = T(d, '22:30', -1), T(d, '06:30')
    f.night(d); f.ep(d, nm, s, e)
    f.hr(nm, 'Apple Watch', s, e, 5, dup_off=120, every=10)
    for h, v, dup in (('00:00', 30, True), ('02:00', 34, True), ('04:00', 38, False)):
        f.hrv(nm, 'Apple Watch', T(d, h), v, True)
        if dup:
            d_ = txt(T(d, h), 120)
            f.hrv_rows.append((d_, 'Apple Watch', v, 'ok', 'ms', 'sdnn', 'sample', 'timestamp', T(d, h), None, False))
    f.case(nm, d, [(s, e)], 'Apple Watch', 'Apple Watch', hr_n=96, hrv_n=3, hrv_quality='limited')

    # conflicting values at one instant: both points are dropped
    d = wd(); nm = 'conflicting_values'
    s, e = T(d, '22:30', -1), T(d, '06:30')
    f.night(d); f.ep(d, nm, s, e)
    f.hr(nm, 'Apple Watch', s, e, 5)
    for k in range(5):
        t = s + timedelta(minutes=5 * (3 + 4 * k))
        f.hr_point(nm, 'Apple Watch', t, 77, off=120)
    for h, v in (('00:00', 30), ('01:00', 32), ('02:00', 34), ('03:00', 36)):
        f.hrv(nm, 'Apple Watch', T(d, h), v, h != '03:00')
    f.hrv(nm, 'Apple Watch', T(d, '03:00'), 99, False, off=120)
    f.case(nm, d, [(s, e)], 'Apple Watch', 'Apple Watch', hr_n=91, hrv_n=3, hrv_quality='limited')

    # mixed devices: the watch wins while sufficient; a non-Apple watch beats a ring
    for nm, a, b in (('mixed_devices_apple_watch_first', 'Apple Watch', 'Oura Ring'),
                     ('mixed_devices_other_watch_before_ring', 'Garmin Fenix', 'Oura Ring')):
        d = wd(); s, e = T(d, '22:30', -1), T(d, '06:30')
        f.night(d); f.ep(d, nm, s, e)
        f.hr(nm, a, s, e, 6); f.hr(nm, b, s, e, 4)
        for i, h in enumerate(('23:30', '00:30', '01:30')):
            f.hrv(nm, a, T(d, h, -1 if i == 0 else 0), 30 + i, True)
        for i, h in enumerate(('23:40', '00:40', '01:40', '02:40', '03:40')):
            f.hrv(nm, b, T(d, h, -1 if i == 0 else 0), 50 + i, True)
        f.case(nm, d, [(s, e)], a, a, hr_cohort=f'{a} | e2 | median')

    # sparse Apple Watch + sufficient ring: the ring is taken and owns the cohort
    d = wd(); nm = 'sparse_apple_watch_sufficient_ring'
    s, e = T(d, '22:30', -1), T(d, '06:30')
    f.night(d); f.ep(d, nm, s, e)
    f.hr(nm, 'Apple Watch', s, e, 40, lambda t, i: 45)
    f.hr(nm, 'Oura Ring', s, e, 5)
    f.hrv(nm, 'Apple Watch', T(d, '00:00'), 20, True); f.hrv(nm, 'Apple Watch', T(d, '01:00'), 21, True)
    for i, h in enumerate(('23:30', '00:30', '01:30', '02:30')):
        f.hrv(nm, 'Oura Ring', T(d, h, -1 if i == 0 else 0), 40 + i, True)
    f.case(nm, d, [(s, e)], 'Oura Ring', 'Oura Ring', hr_cohort='Oura Ring | e2 | median',
           hrv_cohort='Oura Ring | e2 | sdnn', hr_n=96, hrv_n=4)

    # HRV counts and the outlier
    for nm, vals in (('hrv_n2_no_value', [35, 38]), ('hrv_n3_limited', [35, 36, 145]),
                     ('hrv_n4_with_145_outlier', [34, 36, 38, 145])):
        d = wd(); s, e = T(d, '22:30', -1), T(d, '06:30')
        f.night(d); f.ep(d, nm, s, e)
        f.hr(nm, 'Apple Watch', s, e, 5)
        for i, v in enumerate(vals):
            f.hrv(nm, 'Apple Watch', T(d, f'0{i + 1}:00'), v, True)
        if len(vals) < 3:
            f.case(nm, d, [(s, e)], 'Apple Watch', None, hrv_value=None, hrv_n=None, hrv_reason='insufficient_hrv')
        else:
            f.case(nm, d, [(s, e)], 'Apple Watch', 'Apple Watch')

    # Production-shaped live HRV: no method, no identifier (method unknown, channel live_unattributed) of the
    # live JSON metrics contract counts as SDNN; explicit rmssd, a receipt of another contract, a conflicting
    # duplicate instant and a bad quality stay out.
    d = wd(); nm = 'hrv_unattributed_live_counts_as_sdnn'
    s, e = T(d, '22:30', -1), T(d, '06:30')
    f.night(d); f.ep(d, nm, s, e)
    f.hr(nm, 'Alexey Ultra', s, e, 5)
    for i, (h, v) in enumerate((('23:30', 40), ('00:30', 42), ('01:30', 44), ('02:30', 46))):
        f.hrv(nm, 'Alexey Ultra', T(d, h, -1 if i == 0 else 0), v, True, method='unknown', channel='live_unattributed', contract=True, off=60)
    f.hrv(nm, 'Alexey Ultra', T(d, '03:30'), 99, False, method='rmssd', channel='explicit_live_receipt', contract=True)
    f.hrv(nm, 'Alexey Ultra', T(d, '03:40'), 99, False, method='unknown', channel='live_unattributed', contract=False)
    f.hrv(nm, 'Alexey Ultra', T(d, '03:50'), 99, False, method='unknown', channel='live_unattributed', contract=True, quality='suspect')
    for v in (60, 80):   # one instant, two renderings, two values: both dropped
        f.hrv(nm, 'Alexey Ultra', T(d, '04:00'), v, False, method='unknown', channel='live_unattributed', contract=True, off=0 if v == 60 else 60)
    f.case(nm, d, [(s, e)], 'Alexey Ultra', 'Alexey Ultra', hr_n=96, hrv_n=4, hrv_cohort='Alexey Ultra | e2 | sdnn')

    # short nights: 2.5 h has no heart-rate value (HRV rule is n >= 3 only), exactly 3 h has one
    for nm, a, b, reason in (('night_2h30_short', '02:00', '04:30', 'short_night'), ('night_exactly_3h', '03:00', '06:00', None)):
        d = wd(); s, e = T(d, a), T(d, b)
        f.night(d); f.ep(d, nm, s, e)
        f.hr(nm, 'Apple Watch', s, e, 5)
        for i in range(3):
            f.hrv(nm, 'Apple Watch', s + timedelta(minutes=20 + 40 * i), 30 + i, True)
        if reason:
            f.case(nm, d, [(s, e)], None, 'Apple Watch', hr_value=None, hr_n=None, hr_reason=reason, window_hours=2.5)
        else:
            f.case(nm, d, [(s, e)], 'Apple Watch', 'Apple Watch', hr_n=36, window_hour_slots=3)

    # two halves, stages in both: attributed per segment, awake gap excluded
    d = wd(); nm = 'two_halves_both_staged'
    h1, h2 = (T(d, '22:30', -1), T(d, '01:30')), (T(d, '02:15'), T(d, '06:30'))
    f.night(d); f.ep(d, 'H1', *h1); f.ep(d, 'H2', *h2)
    f.stage('AutoSleep', 'core', h1[0], 3)
    f.stages('AutoSleep', h2[0], [('core', 2), ('deep', 1), ('awake', .25), ('rem', 1)])
    f.hr(nm, 'Apple Watch', T(d, '20:00', -1), T(d, '09:00'), 5)
    win = [h1, (T(d, '02:15'), T(d, '05:15')), (T(d, '05:30'), T(d, '06:30'))]
    f.case(nm, d, win, 'Apple Watch', None, night_reason=None, n_segments=2, window_basis='staged')

    d = wd(); nm = 'segment_without_stage_attribution'
    f.night(d); f.ep(d, 'H1', T(d, '22:30', -1), T(d, '01:30')); f.ep(d, 'H2', T(d, '02:15'), T(d, '06:30'))
    f.stage('AutoSleep', 'core', T(d, '22:30', -1), 3); f.stage('AutoSleep', 'deep', T(d, '23:00', -1), .5)
    f.hr(nm, 'Apple Watch', T(d, '22:30', -1), T(d, '06:30'), 5)
    f.case(nm, d, None, night_reason='partial_stage_attribution', hr_value=None, hr_reason='partial_stage_attribution',
           hrv_reason='partial_stage_attribution')

    d = wd(); nm = 'both_sides_fit_16h_not_together'
    x = (T(d, '10:00'), T(d, '17:00')); l = (T(d, '03:30'), T(d, '09:30')); r = (T(d, '17:30'), T(d, '23:30'))
    f.night(d); f.ep(d, 'X', *x); f.ep(d, 'L', *l); f.ep(d, 'R', *r)
    f.hr(nm, 'Apple Watch', T(d, '03:00'), T(d, '23:59'), 5)
    f.case(nm, d, None, night_reason='segment_cap_conflict', hr_value=None, hr_reason='segment_cap_conflict',
           hrv_reason='segment_cap_conflict', n_segments=3)

    # epochs: unknown (gap in the catalogue) and initial
    for nm, d in (('epoch_unknown_own_cohort', '2026-02-10'), ('epoch_initial', '2026-01-20')):
        s, e = T(d, '22:30', -1), T(d, '06:30')
        f.night(d); f.ep(d, nm, s, e)
        f.hr(nm, 'Apple Watch', s, e, 5)
        for i in range(3):
            f.hrv(nm, 'Apple Watch', T(d, f'0{i + 1}:00'), 30 + i, True)
        ep_ = 'unknown' if 'unknown' in nm else 'initial'
        f.case(nm, d, [(s, e)], 'Apple Watch', 'Apple Watch', hr_epoch=ep_, hrv_epoch=ep_,
               hr_cohort=f'Apple Watch | {ep_} | median')

    # provisional night: the partial night row before the noon commitment, no episodes yet; the episodes
    # come from the owner's stage intervals inside the covered interval (gap > 30 min splits a session)
    wd()   # leave a day free: the previous case writes heart rate until 23:59 of its date
    d = wd(); nm = 'provisional_partial_night_from_stages'
    s, e = T(d, '22:30', -1), T(d, '06:30')
    f.night(d, complete='partial', cover=(T(d, '10:00', -1), T(d, '10:00')))
    f.stages('AutoSleep', s, std_plan())
    f.stage('AutoSleep', 'core', T(d, '08:00', -1), 1)     # before the covered interval: ignored
    win = [(s, T(d, '05:30')), (T(d, '05:45'), e)]
    f.hr(nm, 'Apple Watch', T(d, '20:00', -1), T(d, '09:00'), 5, inside(win))
    for h, v in (('23:30', 34), ('00:30', 36), ('02:30', 40)):
        f.hrv(nm, 'Apple Watch', T(d, h, -1 if h > '12:00' else 0), v, True)
    f.hrv(nm, 'Apple Watch', T(d, '05:35'), 90, False)    # inside the awake interval
    f.case(nm, d, win, 'Apple Watch', 'Apple Watch', night_reason=None, window_basis='staged', n_segments=1,
           anchor_episode_id='provisional:1', hrv_n=3, hrv_quality='limited')

    # a provisional night whose stages have a 45-minute hole is two sessions joined by the 60-minute rule
    d = wd(); nm = 'provisional_two_sessions_joined'
    a0, a1, b0, b1 = T(d, '22:30', -1), T(d, '02:30'), T(d, '03:15'), T(d, '06:30')
    f.night(d, complete='partial', cover=(T(d, '10:00', -1), T(d, '10:00')))
    f.stage('AutoSleep', 'core', a0, 4); f.stage('AutoSleep', 'core', b0, 3.25)
    f.hr(nm, 'Apple Watch', a0, b1, 5)
    f.case(nm, d, [(a0, a1), (b0, b1)], 'Apple Watch', None, night_reason=None, n_segments=2, window_basis='staged')

    # stored episodes win over the stage points of a partial night
    d = wd(); nm = 'partial_night_with_stored_episode'
    s, e = T(d, '22:30', -1), T(d, '06:30')
    f.night(d, complete='partial', cover=(T(d, '10:00', -1), T(d, '10:00'))); f.ep(d, nm, s, e)
    f.stage('AutoSleep', 'core', s, 8)
    f.hr(nm, 'Apple Watch', s, e, 5)
    f.case(nm, d, [(s, e)], 'Apple Watch', None, night_reason=None, n_segments=1, anchor_episode_id=nm)

    # no covered interval: no provisional episodes
    d = wd(); nm = 'partial_night_without_cover'
    f.night(d, complete='partial'); f.stages('AutoSleep', T(d, '22:30', -1), std_plan())
    f.case(nm, d, None, night_reason='no_complete_episode', n_segments=0)

    # a complete night without episodes stays without a value (history is not rebuilt from stages)
    d = wd(); nm = 'complete_night_without_episodes'
    f.night(d, cover=(T(d, '10:00', -1), T(d, '10:00'))); f.stages('AutoSleep', T(d, '22:30', -1), std_plan())
    f.hr(nm, 'Apple Watch', T(d, '22:30', -1), T(d, '06:30'), 5)
    f.case(nm, d, None, night_reason='no_complete_episode', n_segments=0)

    # ineligible nights
    d = wd(); nm = 'night_implausible'
    f.night(d, plausible='implausible'); f.ep(d, nm, T(d, '22:30', -1), T(d, '06:30'))
    f.case(nm, d, None, night_reason='night_not_eligible')
    # complete night of the watch, stored episode of the ring (the app sends the longest sleeper's):
    # the owner's stages give the window
    d = wd(); nm = 'episodes_of_another_source'
    s, e = T(d, '22:30', -1), T(d, '06:30')
    f.night(d, 'Apple Watch', cover=(T(d, '10:00', -1), T(d, '10:00')))
    f.ep(d, nm, T(d, '21:30', -1), T(d, '07:30'), 'RingConn')
    f.stages('Apple Watch', s, std_plan()); f.stage('RingConn', 'core', T(d, '21:30', -1), 10)
    f.hr(nm, 'Apple Watch', T(d, '20:00', -1), T(d, '09:00'), 5)
    f.case(nm, d, [(s, T(d, '05:30')), (T(d, '05:45'), e)], 'Apple Watch', None, owner_source='Apple Watch',
           night_reason=None, window_basis='staged', n_segments=1)

    d = wd(); nm = 'no_complete_episode'
    f.night(d); f.ep(d, nm, T(d, '22:30', -1), T(d, '06:30'), state='partial')
    f.case(nm, d, None, night_reason='no_complete_episode', n_segments=0)
    return f


def ddl(f):
    out = ["""
create schema source_data;
create table source_data.completed_night_sleep(wake_date text primary key, duration_hours double precision not null default 8,
  source text not null, source_epoch text not null, capture_completeness text not null, duration_assessment text not null,
  covered_interval_start timestamptz, covered_interval_end timestamptz);
create table source_data.completed_sleep_episode(episode_id text not null, wake_date text not null, source text not null,
  source_epoch text not null, start_at timestamptz not null, end_at timestamptz not null, capture_state text not null);
create table source_data.metric_points(metric_name text not null, date text not null, qty real, units text,
  source text, quality text not null default 'ok', origin text not null default 'live');
create table source_data.source_epochs(epoch_id text primary key, kind text not null, start_date text not null, end_date text, confirmed boolean not null);
create table source_data.hrv_point(date text not null, source text not null, qty real, quality text not null, unit text not null,
  method text not null, channel text not null, time_kind text not null, start_at timestamptz, end_at timestamptz,
  live_contract_receipt boolean not null default false);
create table source_data.readiness_night_vitals_expected(case_name text primary key, wake_date text not null, expected jsonb not null);
insert into source_data.source_epochs values ('initial','source_epoch','2014-01-01','2026-01-31',true),
  ('e2','source_epoch','2026-02-15',null,true);
"""]
    ins = lambda sql, rows: out.append(sql + ',\n'.join(rows) + ';')
    ins("insert into source_data.completed_night_sleep(wake_date,source,source_epoch,capture_completeness,duration_assessment,covered_interval_start,covered_interval_end) values ",
        [f"({q(w)},{q(o)},'oe',{q(c)},{q(p)},{q(cv[0].isoformat() if cv else None)},{q(cv[1].isoformat() if cv else None)})"
         for w, o, c, p, cv in f.nights])
    ins("insert into source_data.completed_sleep_episode values ",
        [f"({q(i)},{q(w)},{q(o)},'oe',{q(s.isoformat())},{q(e.isoformat())},{q(st)})" for w, i, s, e, o, st in f.eps])
    ins("insert into source_data.metric_points(metric_name,date,qty,units,source,quality,origin) values ",
        [f"({q(m)},{q(d)},{v},{q(u)},{q(s)},{q(ql)},{q(o)})" for m, d, v, u, s, ql, o in f.pts])
    ins("insert into source_data.hrv_point values ",
        [f"({q(d)},{q(s)},{v},{q(ql)},{q(u)},{q(m)},{q(c)},{q(k)},{q(st.isoformat())},{q(en.isoformat() if en else None)},{'true' if lc else 'false'})"
         for d, s, v, ql, u, m, c, k, st, en, lc in f.hrv_rows])
    ins("insert into source_data.readiness_night_vitals_expected values ",
        [f"({q(n)},{q(w)},{q(json.dumps(e))}::jsonb)" for n, w, e in f.expect])
    return '\n'.join(out)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument('--pg-bin', default='/opt/homebrew/opt/postgresql@17/bin')
    ap.add_argument('--dbt', required=True)
    ap.add_argument('--port', type=int, default=55493)
    ap.add_argument('--dir', required=True)
    a = ap.parse_args()
    pg, base = Path(a.pg_bin), Path(a.dir)
    data = base / 'pg'
    env = dict(os.environ, LC_ALL='en_US.UTF-8', PGHOST='127.0.0.1', PGPORT=str(a.port), PGUSER='postgres', DBT_PILOT_PORT=str(a.port))
    psql = lambda sql, db='postgres': subprocess.run([str(pg / 'psql'), '-X', '-q', '-v', 'ON_ERROR_STOP=1', '-d', db, '-At', '-F', '\t', '-c', sql],
                                                     env=env, check=True, capture_output=True, text=True).stdout
    f = build()
    base.mkdir(parents=True, exist_ok=True)
    subprocess.run([str(pg / 'initdb'), '-D', str(data), '-U', 'postgres', '--auth=trust'], env=env, check=True, capture_output=True)
    subprocess.run([str(pg / 'pg_ctl'), '-D', str(data), '-o', f'-p {a.port} -k {base}', '-w', 'start', '-l', str(base / 'pg.log')], env=env, check=True, capture_output=True)
    failed = []
    try:
        psql("create role pilot_dbt login superuser password 'synthetic-only'")
        psql('create database hp_dbt_pilot')
        db = 'hp_dbt_pilot'
        sqlfile = base / 'fixture.sql'
        sqlfile.write_text(ddl(f))
        subprocess.run([str(pg / 'psql'), '-X', '-q', '-v', 'ON_ERROR_STOP=1', '-d', db, '-f', str(sqlfile)], env=env, check=True, capture_output=True)
        prof = base / 'profiles'
        prof.mkdir(exist_ok=True)
        shutil.copy(PILOT / 'profiles.yml.example', prof / 'profiles.yml')
        common = ['--project-dir', str(PILOT), '--profiles-dir', str(prof), '--target-path', str(base / 'target'),
                  '--log-path', str(base / 'logs'), '--vars', '{sleep_duration_reference: true, semantic_shadow: true, hrv_point_live_contract: true, semantic_timezone: Europe/Belgrade, readiness_night_vitals_cases: true}']
        for step in (['run', '--select', '+readiness_night_vitals_v1'],
                     ['test', '--select', 'readiness_night_vitals_v1', 'readiness_night_vitals_cases']):
            r = subprocess.run([a.dbt, *step, *common], env=env, capture_output=True, text=True)
            print(r.stdout[-3500:])
            if r.returncode:
                print('dbt', step[0], 'FAILED', r.stderr[-1500:])
                failed.append('dbt ' + step[0])

        def rows():
            out = psql("select wake_date, to_jsonb(v) from dbt_output.readiness_night_vitals_v1 v", db)
            return {l.split('\t')[0]: json.loads(l.split('\t')[1]) for l in out.splitlines() if l}
        got = rows()
        print('\nPer-case results')
        for name, wd, exp in f.expect:
            m = got.get(wd)
            bad = []
            if m is None:
                bad.append('no row')
            else:
                for k, v in exp.items():
                    g = m.get(k)
                    ok = (isinstance(v, (int, float)) and not isinstance(v, bool) and isinstance(g, (int, float)) and abs(g - v) < 1e-6) or g == v
                    if not ok:
                        bad.append(f'{k}: expected {v!r} got {g!r}')
            print(('PASS ' if not bad else 'FAIL ') + name + ('' if not bad else '  ' + '; '.join(bad)))
            if bad:
                failed.append(name)

        # I1: adding daytime points leaves the completed night untouched; a window change alters points_version.
        night1 = f.expect[0][1]
        base_row = got[night1]
        psql(f"insert into source_data.metric_points(metric_name,date,qty,units,source) values "
             f"('heart_rate','{night1} 12:00:00 +0000',99,'count/min','Apple Watch'),('heart_rate','{night1} 15:00:00 +0000',99,'count/min','Apple Watch');"
             f"insert into source_data.hrv_point values ('{night1} 12:00:00 +0000','Apple Watch',200,'ok','ms','sdnn','sample','timestamp','{night1} 12:00:00+00',null,false)", db)
        after = rows()[night1]
        keys = [k for k in base_row if k.startswith(('hr_', 'hrv_')) or k in ('window_start', 'window_end', 'window_hours')]
        same = all(base_row[k] == after[k] for k in keys)
        print(('PASS ' if same else 'FAIL ') + 'invariant_day_points_leave_night_unchanged')
        if not same:
            failed.append('I1')
        psql("update source_data.completed_sleep_episode set end_at = end_at - interval '10 minutes' where episode_id='baseline_clean_night'", db)
        moved = rows()[night1]
        ok = moved['hr_points_version'] != base_row['hr_points_version']
        print(('PASS ' if ok else 'FAIL ') + 'invariant_window_change_changes_points_version')
        if not ok:
            failed.append('points_version')
    finally:
        subprocess.run([str(pg / 'pg_ctl'), '-D', str(data), '-m', 'immediate', 'stop'], env=env, capture_output=True)
        shutil.rmtree(base, ignore_errors=True)
    print('\nFAILED: ' + ', '.join(failed) if failed else '\nALL PASSED')
    sys.exit(1 if failed else 0)


if __name__ == '__main__':
    main()
