"""Offline T1–T9 transformations. Inputs must already be classified by source."""
from dataclasses import dataclass, replace
from datetime import date, datetime, timedelta, timezone
from random import Random

from prepare import DAY, days


@dataclass(frozen=True)
class Sample:
    local: datetime
    wearable: bool
    metric: str
    value: float
    source: str
    epoch: str


@dataclass(frozen=True)
class Scenario:
    name: str
    start: date
    end: date
    removed: frozenset = frozenset()
    delay: int = 0

    def arrival(self, received):
        if received.tzinfo is None:
            raise ValueError("Receipt timezone required")
        instant = received.astimezone(timezone.utc)
        if self.start <= received.date() <= self.end:
            instant += timedelta(days=self.delay)
        return instant

    def transform(self, sample):
        if sample.local.tzinfo is None:
            raise ValueError("Local offset required")
        if not sample.wearable:
            return sample
        d = sample.local.date()
        hour = sample.local.hour
        night = hour >= 21 or hour < 11
        wake = d + DAY if hour >= 21 else d
        if not self.start <= wake <= self.end:
            return sample
        if night and wake in self.removed:
            return None
        if self.name == 'T9-night-only' and not night:
            return None
        if self.name == 'T8' and wake >= self.start + ((self.end - self.start).days + 1) // 2 * DAY:
            value = sample.value
            if sample.metric == 'heart_rate_variability':
                value *= 1.25
            elif sample.metric == 'resting_heart_rate':
                value += 3
            return replace(sample, source='stand-device', epoch='stand-epoch', value=value)
        return sample


def scenarios(start, end):
    dates = list(days(start, end))
    n = len(dates)
    if n < 84:
        raise ValueError("A 21-day gap at 75% needs 84 dev days")
    yield Scenario('full', start, end)
    for code, fraction in [('T1', .30), ('T2', .50)]:
        for seed in range(1, 21):
            removed = Random(seed).sample(dates, round(n * fraction))
            yield Scenario(f'{code}-{seed}', start, end, frozenset(removed))
    yield Scenario('T3', start, end, frozenset(d for d in dates if d.weekday() >= 5))
    for parity in range(2):
        yield Scenario(f'T4-{parity}', start, end, frozenset(dates[parity::2]))
    yield Scenario('T5', start, end, delay=1)
    yield Scenario('T6', start, end, delay=3)
    for quarter in range(1, 4):
        i = n * quarter // 4
        yield Scenario(f'T7-{quarter}', start, end, frozenset(dates[i:i + 21]))
    yield Scenario('T8', start, end)
    yield Scenario('T9-night-only', start, end)
    yield Scenario('T9-day-only', start, end, frozenset(dates))


def timeline(receipts, decisions, scenario):
    """Merge receipt and morning streams, retaining original IDs to order ties."""
    events = [(scenario.arrival(t), 0, key) for t, key in receipts]
    for day, at in decisions:
        if not scenario.start <= day <= scenario.end:
            raise ValueError("Decision outside development range")
        if at is not None:
            if at.tzinfo is None:
                raise ValueError("Missing decision offset")
            events.append((at.astimezone(timezone.utc), 1, day))
    for at, kind, key in sorted(events):
        yield at, 'morning' if kind else 'receipt', key


def weekly_scenarios(start, end):
    """Supplemental masks, kept separate from the protocol's T1-T9."""
    yield Scenario("full", start, end)
    for name, weekdays in (("two_spaced", {0, 3}), ("two_together", {5, 6}),
                           ("three_spaced", {0, 2, 4}), ("three_together", {4, 5, 6})):
        removed = frozenset(d for d in days(start, end) if d.weekday() not in weekdays)
        yield Scenario(name, start, end, removed)
