"""Audit the development event schedule without evaluating any health outcomes."""
import argparse
import csv
from datetime import date, datetime
from hashlib import sha256
import json
from pathlib import Path

from prepare import calendar, read_metadata, summary, TZ
from scenarios import scenarios, timeline


def prior_dates(folder):
    # Read only the wake date column. Do not load or compare scores.
    dates = set()
    for name in ("nights_s0.csv", "nights_presweep.csv"):
        with (folder / name).open(newline="") as f:
            reader = csv.reader(f)
            header = next(reader)
            index = header.index("wake_date") if "wake_date" in header else header.index("date")
            dates.update(date.fromisoformat(row[index]) for row in reader)
    return dates


def audit(rows, snapshot, prior):
    result = summary(rows, snapshot)
    entries = list(calendar(rows, snapshot))
    hold = {d for label, d, _, _ in entries if label == "H"}
    dev = [(d, t) for label, d, _, t in entries if label == "dev"]
    if not dev or (dev[-1][0] - dev[0][0]).days + 1 != len(dev):
        raise ValueError("Run each continuous development interval separately")
    start, end = dev[0][0], dev[-1][0]
    if any(t and t.astimezone(TZ).date() > end for _, t in dev):
        raise ValueError("Decision uses a time beyond the development period")
    receipts = [(datetime.fromisoformat(r["received"]), i) for i, r in enumerate(rows)
                if "received" in r and datetime.fromisoformat(r["received"]).astimezone(TZ).date() <= end]
    if not receipts:
        raise ValueError("No receipt stream")
    result["prior_H_dates"] = len(hold & prior) if prior is not None else None
    if result["prior_H_dates"]:
        result["descriptive_only"] = True
    result["dev_A"] = sum(label == "dev" and kind == "A" for label, _, kind, _ in entries)
    result["dev_mornings_with_time"] = sum(t is not None for _, t in dev)
    result["dev_receipts"] = len(receipts)
    result["schedule_only"] = True
    digest = sha256()
    counts = {}
    for run in scenarios(start, end):
        digest.update(run.name.encode())
        for d in sorted(run.removed):
            digest.update(d.isoformat().encode())
        delivered = 0
        counts[run.name] = []
        for stamp, event, key in timeline(receipts, dev, run):
            digest.update(f"{stamp.isoformat()} {event} {key}\n".encode())
            if event == "receipt":
                delivered += 1
            else:
                counts[run.name].append(delivered)
    result["schedule_hash"] = digest.hexdigest()
    result["schedules"] = len(counts)
    result["delayed_mornings"] = {}
    for name in ("T5", "T6"):
        pairs = list(zip(counts["full"], counts[name], strict=True))
        if any(late > full for full, late in pairs):
            raise ValueError("Future receipt exposed")
        result["delayed_mornings"][name] = sum(late < full for full, late in pairs)
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--socket", type=Path, required=True)
    parser.add_argument("--port", type=int, required=True)
    parser.add_argument("--snapshot", type=date.fromisoformat, required=True)
    parser.add_argument("--prior-v5", type=Path)
    args = parser.parse_args()
    rows = read_metadata(args.socket, args.port, 32)
    prior = prior_dates(args.prior_v5) if args.prior_v5 else None
    print(json.dumps(audit(rows, args.snapshot, prior), default=str, sort_keys=True))
