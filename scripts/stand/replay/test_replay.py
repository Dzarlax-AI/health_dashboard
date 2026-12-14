import unittest
from datetime import date, datetime, timedelta
from dataclasses import replace

from prepare import TZ, DAY, days, live_start, morning, windows
from scenarios import scenarios, Sample, timeline, weekly_scenarios

START = date(2026, 3, 23)
END = START + 167 * DAY
RUNS = {s.name: s for s in scenarios(START, END)}


class Protocol(unittest.TestCase):
    def test_weekly_masks(self):
        runs = list(weekly_scenarios(START, END))
        self.assertEqual(len(runs), 5)
        self.assertFalse(runs[0].removed)
        for run in runs[1:]:
            kept = sorted(set(days(START, END)) - run.removed)
            count = 2 if run.name.startswith("two") else 3
            self.assertEqual(len(kept), count * 24)
            self.assertEqual(any(b - a == DAY for a, b in zip(kept, kept[1:])),
                             run.name.endswith("together"))

    def test_live(self):
        timely = set(days(START + 4 * DAY, START + 13 * DAY))
        self.assertEqual(live_start(timely, END, START), START)
        with self.assertRaises(ValueError):
            live_start(timely, START + 12 * DAY, START)
        with self.assertRaises(ValueError):
            live_start(set(sorted(timely)[:-1]), END, START)

    def test_windows(self):
        for n in range(1, 370):
            end = START + (n-1)*DAY
            periods = list(windows(START, end, [(START, None)]))
            self.assertEqual([d for _, a, b in periods for d in days(a,b)], list(days(START,end)))
            if n < 84:
                self.assertEqual(periods, [('dev', START, end)])
            else:
                self.assertEqual(periods[2][1].weekday(), 0)
                self.assertEqual(periods[2][2].weekday(), 6)
                self.assertEqual((periods[1][2]-periods[1][1]).days, 6)
        with self.assertRaises(ValueError):
            list(windows(START, END, [(START, START+DAY), (START+DAY, END)]))

    def test_morning_precedence(self):
        t = datetime(2026,3,23,8,tzinfo=TZ)
        self.assertEqual(morning(START,{START:t},{START:t+DAY}),('A', t))
        self.assertEqual(morning(START,{}, {START:t}), ('B_delivery', t))
        self.assertEqual(morning(START,{START+DAY:t+DAY}, {}), ('B_unknown',None))
        self.assertEqual(morning(START+7*DAY,{START:t,START+5*DAY:t+5*DAY},{}),
                         ('B_median', t+7*DAY))
        self.assertEqual(morning(START+29*DAY,{START:t},{}), ('B_unknown',None))

    def test_masks(self):
        self.assertEqual(len(RUNS),52)
        self.assertEqual(list(RUNS.values()),list(scenarios(START,END)))
        self.assertEqual(len(RUNS['T1-1'].removed),50)
        self.assertEqual(len(RUNS['T2-20'].removed),84)
        self.assertEqual(len(RUNS['T3'].removed),48)
        self.assertFalse(RUNS['T4-0'].removed & RUNS['T4-1'].removed)
        for i in range(1,4):
            self.assertEqual(len(RUNS[f'T7-{i}'].removed),21)

    def test_weekend_and_dst(self):
        for hour in (20,21,22):
            s = Sample(datetime(2026,3,27,hour,tzinfo=TZ),True,'heart_rate',70,'a','b')
            self.assertEqual(RUNS['T3'].transform(s), s if hour<21 else None)
        for hour in (1,3,10,11,12):
            s = Sample(datetime(2026,3,29,hour,tzinfo=TZ),True,'heart_rate',70,'a','b')
            self.assertEqual(RUNS['T9-day-only'].transform(s), None if hour<11 else s)
            self.assertEqual(RUNS['T9-night-only'].transform(s), s if hour<11 else None)
            phone = replace(s,wearable=False)
            self.assertTrue(all(run.transform(phone)==phone for run in RUNS.values()))

    def test_device(self):
        s = Sample(datetime(2026,7,1,8,tzinfo=TZ),True,'heart_rate_variability',40,'a','b')
        result = RUNS['T8'].transform(s)
        self.assertEqual(result.value,50)
        self.assertNotEqual(result.epoch,s.epoch)
        self.assertEqual(RUNS['T8'].transform(replace(s,metric='resting_heart_rate')).value,43)

    def test_as_of(self):
        t = datetime(2026,3,23,8,tzinfo=TZ)
        receipts = [(t,2),(t,1),(t+timedelta(seconds=1),3)]
        for name, expected in [('full',[1,2,START,3]),('T5',[START,1,2,3]),('T6',[START,1,2,3])]:
            self.assertEqual([k for _,_,k in timeline(receipts,[(START,t)],RUNS[name])],expected)
        with self.assertRaises(ValueError):
            list(timeline([],[(END+DAY,t)],RUNS['full']))

    def test_audit_metadata(self):
        from audit import audit
        end = START + 263*DAY
        rows = [dict(first=START.isoformat(), first_point=START.isoformat(),
                     last=end.isoformat(),zones_ok=True),
                dict(epoch=START.isoformat(),end=None)]
        for d in days(START,end):
            t = datetime.combine(d,datetime.min.time(),TZ)
            rows.extend([dict(received=t.isoformat()),dict(timely=d.isoformat()),
                         dict(report=d.isoformat(),at=(t+timedelta(hours=8)).isoformat())])
        a = audit(rows,end,{START+200*DAY})
        self.assertEqual(a['prior_H_dates'],1)
        self.assertTrue(a['descriptive_only'])
        self.assertEqual(a['schedules'],52)
        self.assertEqual(a['dev_A'],168)
        self.assertEqual(a['dev_receipts'],168)
        self.assertEqual(a['delayed_mornings']['T6'],168)
        self.assertEqual(a['schedule_hash'],audit(rows,end,set())['schedule_hash'])

    def test_delayed_cutoff_equivalence_across_dst(self):
        # For a uniform delay of the live stream, comparing UTC instants
        # keeps the same receipt at equality even across a clock change.
        from datetime import timezone
        for month, day in [(3, 29), (10, 25)]:
            morning_at = datetime(2026, month, day, 8, tzinfo=TZ)
            for delay in (1, 3):
                run = replace(RUNS["T5"], end=START + 263*DAY, delay=delay)
                cutoff = morning_at.astimezone(timezone.utc) - delay*DAY
                for offset in (-1, 0, 1):
                    at = cutoff + timedelta(microseconds=offset)
                    self.assertEqual(run.arrival(at) <= morning_at, at <= cutoff)

    def test_sleep_stand_uses_production_macros(self):
        from sleep_checks import render
        sql = render()
        self.assertNotIn("{{", sql)
        self.assertIn("duration_factor*continuity_factor*structure_factor", sql)
        self.assertIn("hours>=5.0/60", sql)
        self.assertIn("long_bouts", sql)
