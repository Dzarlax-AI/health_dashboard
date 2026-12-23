#!/usr/bin/env python3
"""Split the internal/storage DB test package into deterministic shards.

Every storage DB test shares one schema under a package-level mutex and many
flip package globals, so the package cannot run tests in parallel inside one
process. Instead each shard is a separate test process on its own disposable
database (READINESS_TEST_DSN); the tests themselves are unchanged.

Work items are the package's top-level tests, except that the few tests in
SPLITS, which alone would outlast a whole shard, are cut into units by subtest
name: one unit per listed leaf pattern plus a "rest" unit that runs the test
with every listed pattern skipped, so a new subtest always lands in some unit.
A test in QUARANTINE (scripts/storage-test-quarantine.txt) is not run.

Assignment is a stable longest-processing-time split: items are sorted by
their recorded duration (scripts/storage-test-durations.tsv, slowest first,
ties by key) and each goes to the currently lightest shard (ties: lowest
shard index). An item without a recorded duration weighs DEFAULT_SECONDS.
The plan depends only on the test list, the two files and N, so every CI job
computes the same plan.

A shard runs its whole tests in one process with an anchored -run regex and
each unit in its own process.

Commands:
  list                    print every top-level test in the package
  plan N                  print "<shard>\t<seconds>\t<item>" for all items
  check N                 verify the shards cover every test exactly once
                          (split tests through their units) and that each
                          shard's regex selects exactly its whole tests
  run N --dsn DSN [--shards SPEC]
                          create one database per selected shard on the
                          server at DSN, run those shards in parallel and
                          report per-shard result and time (SPEC: "all",
                          "3" or "0,1,4-5")
                          --tests FILE keeps only the tests named in FILE, one
                          per line, or all of them when it says "all"
  choose --tests FILE     print the CI outputs for that choice: tests= and
                          jobs=, with no more work per job than in a full run.
                          A choice of over half the work becomes "all": then
                          main need not repeat it
  durations FILE...       merge shard .durations.tsv files (or verbose logs)
                          into the durations file
"""

from __future__ import annotations

import argparse
import concurrent.futures
import json
import math
import os
import re
import subprocess
import sys
import tempfile
import time
import urllib.parse
from dataclasses import dataclass, field
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
PKG = "./internal/storage"
PKG_DIR = ROOT / "internal" / "storage"
DURATIONS = ROOT / "scripts" / "storage-test-durations.tsv"
QUARANTINE = ROOT / "scripts" / "storage-test-quarantine.txt"
DEFAULT_SECONDS = 1.0
TIMEOUT = os.environ.get("STORAGE_SHARD_TIMEOUT", "30m")
RESULT_RE = re.compile(r"^--- (PASS|FAIL|SKIP): (Test\S*) \(([0-9.]+)s\)")

# Tests that alone outlast a shard, cut by subtest name. depth is the subtest
# level the patterns apply to (1 = direct subtests). Each pattern is anchored
# at the start of the (rewritten, spaces become _) subtest name; the "rest"
# unit runs everything the patterns leave out. A unit repeats the test's own
# setup, so only cut where the subtests dominate.
SPLITS: dict[str, tuple[int, list[tuple[str, str]]]] = {
    # lanes{1,3}/<version bump>: one shared fixture, ~1 min per bump in CI.
    "TestSelectiveRunMatchesFullRecomputeForEverySingleVersionBump": (2, [
        ("acute", "acute_"),
        ("aggregates-auxiliary", "ag|au"),
        ("chronic", "chronic_"),
        ("energy", "energy"),
        ("passive", "passive_"),
        ("recovery", "recovery_"),
    ]),
    # Each subtest is one full arm compared against a reference arm that
    # every unit recomputes first.
    "TestMaintenancePhaseChunksMatchPerDate": (1, [
        ("chunk-1", "chunk=1$"),
        ("chunk-7", "chunk=7$"),
    ]),
    "TestRepairHistoricalDependenciesChunksMatchPerDate": (1, [
        ("chunk-1", "chunk=1$"),
    ]),
}


def die(msg: str) -> None:
    print(f"storage-test-shards: {msg}", file=sys.stderr)
    sys.exit(2)


@dataclass
class Item:
    key: str                   # whole test name, or "<test>/<unit label>"
    test: str                  # top-level test it belongs to
    run: str | None = None     # unit only: -run pattern
    skip: str | None = None    # unit only: -skip pattern
    seconds: float = 0.0


@dataclass
class Shard:
    index: int
    items: list[Item] = field(default_factory=list)

    @property
    def whole(self) -> list[str]:
        return [it.test for it in self.items if it.run is None]

    @property
    def units(self) -> list[Item]:
        return [it for it in self.items if it.run is not None]

    @property
    def seconds(self) -> float:
        return sum(it.seconds for it in self.items)


_LIST_BINARY: Path | None = None


def go_list(run: str = ".*") -> list[str]:
    # One compile, then the test binary lists (the same matcher as -run).
    global _LIST_BINARY
    if _LIST_BINARY is None:
        _LIST_BINARY = Path(tempfile.mkdtemp(prefix="storage-list-")) / "storage.test"
        subprocess.run(["go", "test", "-c", "-o", str(_LIST_BINARY), PKG], cwd=ROOT, check=True)
    env = dict(os.environ)
    env.pop("HEALTH_DB_TESTS", None)  # listing never needs a database
    out = subprocess.run(
        [str(_LIST_BINARY), "-test.list", run],
        cwd=PKG_DIR, env=env, check=True, capture_output=True, text=True,
    ).stdout
    names = [line for line in out.splitlines() if re.match(r"^(Test|Fuzz|Example)", line)]
    # Fuzz seed corpora and examples also run under -run; the package has none
    # today, and a regex built from Test names would silently skip them.
    other = [n for n in names if not n.startswith("Test")]
    if other:
        die(f"package has non-Test entries the shards do not cover: {other}")
    return sorted(names)


def load_durations() -> dict[str, float]:
    durations: dict[str, float] = {}
    if DURATIONS.exists():
        for line in DURATIONS.read_text().splitlines():
            if line and not line.startswith("#"):
                name, seconds = line.split("\t")
                durations[name] = float(seconds)
    return durations


def load_quarantine() -> list[str]:
    if not QUARANTINE.exists():
        return []
    names = []
    for line in QUARANTINE.read_text().splitlines():
        line = line.split("#", 1)[0].strip()
        if line:
            names.append(line)
    return sorted(names)


def unit_items(test: str) -> list[Item]:
    depth, parts = SPLITS[test]
    prefix = f"^{re.escape(test)}$" + "/" * depth
    items = [Item(f"{test}/{label}", test, run=f"{prefix}^(?:{pattern})") for label, pattern in parts]
    every = "|".join(pattern for _, pattern in parts)
    items.append(Item(f"{test}/rest", test, run=f"^{re.escape(test)}$", skip=f"{prefix}^(?:{every})"))
    return items


def work_items(tests: list[str]) -> list[Item]:
    quarantined = set(load_quarantine())
    items: list[Item] = []
    for test in tests:
        if test in quarantined:
            continue
        items.extend(unit_items(test) if test in SPLITS else [Item(test, test)])
    return items


def plan(n: int, tests: list[str] | None = None) -> list[Shard]:
    if n < 1:
        die("shard count must be at least 1")
    tests = go_list() if tests is None else tests
    durations = load_durations()
    items = work_items(tests)
    for it in items:
        it.seconds = durations.get(it.key, DEFAULT_SECONDS)
    items.sort(key=lambda it: (-it.seconds, it.key))
    shards = [Shard(i) for i in range(n)]
    loads = [0.0] * n
    for it in items:
        i = min(range(n), key=lambda k: (loads[k], k))
        shards[i].items.append(it)
        loads[i] += it.seconds
    for shard in shards:
        shard.items.sort(key=lambda it: it.key)
    return shards


FULL_JOBS = 8  # CI jobs of a full run


def chosen_tests(path: Path | None) -> list[str] | None:
    names = path.read_text().split() if path else ["all"]
    if names == ["all"]:
        return None
    unknown = sorted(set(names) - set(go_list()))
    if unknown:
        die(f"not tests of the package: {unknown[:10]}")
    return sorted(set(names))


def cmd_choose(path: Path) -> int:
    names = path.read_text().split()
    jobs = FULL_JOBS
    if names != ["all"]:
        durations = load_durations()
        mine = sum(durations.get(it.key, DEFAULT_SECONDS) for it in work_items(names))
        share = mine / max(sum(durations.values()), 1.0)
        if share > 0.5:
            names = ["all"]
        else:
            jobs = max(1, math.ceil(share * FULL_JOBS))
    print(f"tests={' '.join(names)}")
    print(f"jobs={json.dumps(list(range(jobs)))}")
    return 0


def regex_for(names: list[str]) -> str:
    return "^(" + "|".join(re.escape(n) for n in names) + ")$"


def parse_spec(spec: str, n: int) -> list[int]:
    if spec == "all":
        return list(range(n))
    picked: list[int] = []
    for part in spec.split(","):
        lo, _, hi = part.partition("-")
        picked.extend(range(int(lo), int(hi or lo) + 1))
    for i in picked:
        if not 0 <= i < n:
            die(f"shard index {i} outside 0..{n - 1}")
    return sorted(set(picked))


def cmd_check(n: int) -> int:
    tests = go_list()
    quarantined = load_quarantine()
    for name in list(SPLITS) + quarantined:
        if name not in tests:
            die(f"{name} is split or quarantined but is not a test of the package")
    if set(SPLITS) & set(quarantined):
        die(f"split and quarantined: {sorted(set(SPLITS) & set(quarantined))}")
    shards = plan(n, tests)
    seen: dict[str, int] = {}
    covered: set[str] = set()
    for shard in shards:
        for it in shard.items:
            if it.key in seen:
                die(f"{it.key} is in shards {seen[it.key]} and {shard.index}")
            seen[it.key] = shard.index
            covered.add(it.test)
    for test in SPLITS:
        want = {it.key for it in unit_items(test)}
        if not want <= set(seen):
            die(f"units of {test} missing from the plan: {sorted(want - set(seen))}")
    expected = set(tests) - set(quarantined)
    if covered != expected:
        die(f"shards do not match the test list: missing={sorted(expected - covered)} "
            f"extra={sorted(covered - expected)}")
    # The regex is what actually selects tests: ask go which tests it matches.
    for shard in shards:
        names = sorted(shard.whole)
        selected = go_list(regex_for(names)) if names else []
        if selected != names:
            die(f"shard {shard.index} regex selects {len(selected)} tests, expected {len(names)}: "
                f"{sorted(set(selected) ^ set(names))[:10]}")
    known = load_durations()
    keys = {it.key for s in shards for it in s.items}
    unknown = sorted(keys - set(known))
    stale = sorted(set(known) - keys)
    for shard in shards:
        print(f"shard {shard.index}: {len(shard.whole)} tests + {len(shard.units)} units, "
              f"~{shard.seconds / 60:.1f} min estimated")
    print(f"ok: {len(expected)} tests in {n} shards, each exactly once "
          f"({len(SPLITS)} split into units); {len(quarantined)} quarantined: {' '.join(quarantined) or '-'}; "
          f"{len(unknown)} items without a recorded duration, {len(stale)} stale durations")
    return 0


def with_database(dsn: str, database: str) -> str:
    parts = urllib.parse.urlsplit(dsn)
    if parts.scheme not in ("postgres", "postgresql"):
        die("--dsn must be a postgres:// URL")
    # A dbname query parameter would win over the path; drop it.
    query = urllib.parse.urlencode(
        [(k, v) for k, v in urllib.parse.parse_qsl(parts.query, keep_blank_values=True) if k != "dbname"])
    return urllib.parse.urlunsplit(parts._replace(path="/" + database, query=query))


def psql(admin_dsn: str, sql: str) -> None:
    subprocess.run([os.environ.get("PSQL", "psql"), admin_dsn, "-v", "ON_ERROR_STOP=1", "-qAtc", sql],
                   check=True)


def parse_results(text: str) -> tuple[dict[str, float], list[str]]:
    times: dict[str, float] = {}
    failed: list[str] = []
    for line in text.splitlines():
        m = RESULT_RE.match(line)
        if m:
            times[m.group(2)] = float(m.group(3))
            if m.group(1) == "FAIL":
                failed.append(m.group(2))
    return times, failed


@dataclass
class Result:
    index: int
    ok: bool
    minutes: float
    reported: int
    expected: int
    failed: list[str]


def run_shard(binary: Path, shard: Shard, dsn: str, out_dir: Path) -> Result:
    env = dict(os.environ, HEALTH_DB_TESTS="1", READINESS_TEST_DSN=dsn)
    log = out_dir / f"shard-{shard.index}.log"
    invocations: list[tuple[Item | None, list[str]]] = []
    if shard.whole:
        invocations.append((None, ["-test.run", regex_for(shard.whole)]))
    for unit in shard.units:
        args = ["-test.run", unit.run]
        if unit.skip:
            args += ["-test.skip", unit.skip]
        invocations.append((unit, args))
    durations: dict[str, float] = {}
    failed: list[str] = []
    reported = 0
    ok = True
    start = time.monotonic()
    with log.open("w") as fh:
        for unit, args in invocations:
            fh.write(f"### {unit.key if unit else f'{len(shard.whole)} whole tests'}: {' '.join(args)}\n")
            fh.flush()
            t0 = time.monotonic()
            # Tests read fixtures relative to the package directory, as under go test.
            proc = subprocess.run(
                [str(binary), *args, "-test.count=1", "-test.v", f"-test.timeout={TIMEOUT}"],
                cwd=PKG_DIR, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
            )
            fh.write(proc.stdout)
            fh.flush()
            times, bad = parse_results(proc.stdout)
            failed += [f"{unit.key} ({b})" if unit else b for b in bad]
            if unit is None:
                durations.update(times)
                reported += len(times)
                missing = set(shard.whole) - set(times)
            else:
                durations[unit.key] = time.monotonic() - t0
                reported += int(unit.test in times)
                missing = set() if unit.test in times else {unit.key}
            if proc.returncode != 0 or missing:
                ok = False
                if missing:
                    failed += [f"{m} (not reported)" for m in sorted(missing)]
    (out_dir / f"shard-{shard.index}.durations.tsv").write_text(
        "".join(f"{k}\t{v:.2f}\n" for k, v in sorted(durations.items())))
    return Result(shard.index, ok, (time.monotonic() - start) / 60, reported,
                  len(shard.whole) + len(shard.units), failed)


def cmd_run(n: int, spec: str, dsn: str, out_dir: Path, keep: bool, tests: Path | None = None) -> int:
    shards = plan(n, chosen_tests(tests))
    picked = [shards[i] for i in parse_spec(spec, n)]
    # The binary runs from the package directory: keep every path absolute.
    out_dir = out_dir.resolve()
    out_dir.mkdir(parents=True, exist_ok=True)
    binary = out_dir / "storage.test"
    t0 = time.monotonic()
    subprocess.run(["go", "test", "-c", "-o", str(binary), PKG], cwd=ROOT, check=True)
    print(f"compiled in {time.monotonic() - t0:.0f}s; logs in {out_dir}", flush=True)
    quarantined = load_quarantine()
    if quarantined:
        print(f"quarantined, not run: {' '.join(quarantined)}")
        if os.environ.get("GITHUB_ACTIONS"):
            print(f"::warning::quarantined storage tests not run: {' '.join(quarantined)}")
    admin = with_database(dsn, "postgres")
    # Names are unique to this invocation, so an overlapping run on the same
    # server never drops or reuses them; cleanup touches only what this run
    # created.
    run_id = f"{os.getpid()}_{int(time.time())}"
    dbs = {s.index: f"health_storage_shard_{run_id}_{s.index}" for s in picked}
    created: list[str] = []

    def drop_created() -> None:
        for db in created:
            psql(admin, f'DROP DATABASE IF EXISTS "{db}" WITH (FORCE)')

    try:
        for db in dbs.values():
            psql(admin, f'CREATE DATABASE "{db}"')
            created.append(db)
    except BaseException:
        drop_created()
        raise

    def one(shard: Shard) -> Result:
        print(f"  shard {shard.index}/{n}: {len(shard.whole)} tests + {len(shard.units)} units, "
              f"~{shard.seconds / 60:.1f} min estimated", flush=True)
        r = run_shard(binary, shard, with_database(dsn, dbs[shard.index]), out_dir)
        print(f"  shard {shard.index}/{n} done: {'ok' if r.ok else 'FAILED'} in {r.minutes:.1f} min", flush=True)
        return r

    start = time.monotonic()
    try:
        with concurrent.futures.ThreadPoolExecutor(max_workers=len(picked)) as pool:
            results = list(pool.map(one, picked))
    finally:
        if keep:
            print(f"kept databases: {' '.join(created)}")
        else:
            drop_created()
    wall = (time.monotonic() - start) / 60

    if os.environ.get("GITHUB_ACTIONS"):
        for r in results:
            print(f"::group::shard {r.index} log")
            print((out_dir / f"shard-{r.index}.log").read_text(errors="replace"))
            print("::endgroup::")
    print("\nshard  result  items  failed  minutes")
    for r in results:
        print(f"{r.index:>5}  {'ok' if r.ok else 'FAIL':>6}  {r.reported:>5}  {len(r.failed):>6}  {r.minutes:>7.1f}")
        for name in r.failed:
            print(f"         FAIL {name}")
    print(f"\nwall {wall:.1f} min for {len(picked)} of {n} shards")
    return 0 if all(r.ok for r in results) else 1


def cmd_durations(files: list[Path]) -> int:
    merged = load_durations()
    for f in files:
        text = f.read_text(errors="replace")
        if f.suffix == ".tsv":
            for line in text.splitlines():
                if line and not line.startswith("#"):
                    name, seconds = line.split("\t")
                    merged[name] = float(seconds)
        else:
            merged.update(parse_results(text)[0])
    keys = {it.key for it in work_items(go_list())}
    merged = {k: v for k, v in merged.items() if k in keys}
    header = ("# Recorded duration (seconds) of each internal/storage DB test or split unit\n"
              "# in CI; used only to balance scripts/storage-test-shards.py. Refresh from the\n"
              "# storage-shard-durations-* CI artifacts with\n"
              "#   scripts/storage-test-shards.py durations <files>\n")
    DURATIONS.write_text(header + "".join(f"{k}\t{v:.2f}\n" for k, v in sorted(merged.items())))
    print(f"wrote {len(merged)} durations to {DURATIONS.relative_to(ROOT)}")
    return 0


def main() -> int:
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = p.add_subparsers(dest="cmd", required=True)
    sub.add_parser("list")
    for name in ("plan", "check"):
        sub.add_parser(name).add_argument("n", type=int)
    r = sub.add_parser("run")
    r.add_argument("n", type=int)
    r.add_argument("--dsn", required=True, help="postgres:// URL of a disposable server; needs CREATE DATABASE")
    r.add_argument("--shards", default="all")
    r.add_argument("--out", type=Path, default=None)
    r.add_argument("--tests", type=Path, default=None)
    r.add_argument("--keep", action="store_true", help="keep the shard databases")
    sub.add_parser("choose").add_argument("--tests", type=Path, required=True)
    r = sub.add_parser("durations")
    r.add_argument("files", type=Path, nargs="+")
    a = p.parse_args()

    if a.cmd == "list":
        print("\n".join(go_list()))
        return 0
    if a.cmd == "plan":
        for shard in plan(a.n):
            for it in shard.items:
                print(f"{shard.index}\t{it.seconds:.2f}\t{it.key}")
        return 0
    if a.cmd == "check":
        return cmd_check(a.n)
    if a.cmd == "run":
        out = a.out or Path(tempfile.mkdtemp(prefix="storage-shards-"))
        return cmd_run(a.n, a.shards, a.dsn, out, a.keep, a.tests)
    if a.cmd == "choose":
        return cmd_choose(a.tests)
    if a.cmd == "durations":
        return cmd_durations(a.files)
    return 2


if __name__ == "__main__":
    sys.exit(main())
