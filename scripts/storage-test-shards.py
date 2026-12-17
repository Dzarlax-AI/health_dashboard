#!/usr/bin/env python3
"""Split the internal/storage DB test package into deterministic shards.

Every storage DB test shares one schema under a package-level mutex and many
flip package globals, so the package cannot run tests in parallel inside one
process. Instead each shard is a separate `go test` process on its own
disposable database (READINESS_TEST_DSN), which needs no test changes.

Assignment is a stable longest-processing-time split: tests are sorted by
their recorded duration (scripts/storage-test-durations.tsv, slowest first,
ties by name) and each goes to the currently lightest shard (ties: lowest
shard index). A test without a recorded duration weighs DEFAULT_SECONDS.
The plan depends only on the test list, the durations file and N, so every
CI job computes the same plan.

Commands:
  list                  print every top-level test in the package
  plan N                print "<shard>\t<seconds>\t<test>" for all tests
  regex N I             print the anchored -run regex of shard I (0-based)
  check N               verify the shards partition the full test list and
                        that each shard's regex selects exactly its tests
  run N I [--dsn DSN]   compile the package and run shard I; writes the
                        shard's measured durations next to its log
  local N --dsn DSN     create N databases on one server, run all shards in
                        parallel, report per-shard result and time
  durations LOG...      merge "--- PASS/FAIL" timings from verbose logs into
                        the durations file
"""

from __future__ import annotations

import argparse
import concurrent.futures
import os
import re
import subprocess
import sys
import tempfile
import time
import urllib.parse
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
PKG = "./internal/storage"
PKG_DIR = ROOT / "internal" / "storage"
DURATIONS = ROOT / "scripts" / "storage-test-durations.tsv"
DEFAULT_SECONDS = 1.0
SHARD_TIMEOUT = os.environ.get("STORAGE_SHARD_TIMEOUT", "30m")
RESULT_RE = re.compile(r"^--- (PASS|FAIL|SKIP): (Test\S*) \(([0-9.]+)s\)")


def die(msg: str) -> None:
    print(f"storage-test-shards: {msg}", file=sys.stderr)
    sys.exit(2)


def go_list(run: str = ".*") -> list[str]:
    env = dict(os.environ)
    env.pop("HEALTH_DB_TESTS", None)  # listing never needs a database
    out = subprocess.run(
        ["go", "test", "-list", run, PKG],
        cwd=ROOT, env=env, check=True, capture_output=True, text=True,
    ).stdout
    names = [line for line in out.splitlines() if re.match(r"^(Test|Fuzz|Example)", line)]
    # Fuzz seed corpora and examples also run under -run; the package has none
    # today, and a shard regex built from Test names would silently skip them.
    other = [n for n in names if not n.startswith("Test")]
    if other:
        die(f"package has non-Test entries the shards do not cover: {other}")
    return sorted(names)


def load_durations() -> dict[str, float]:
    durations: dict[str, float] = {}
    if DURATIONS.exists():
        for line in DURATIONS.read_text().splitlines():
            if not line or line.startswith("#"):
                continue
            name, seconds = line.split("\t")
            durations[name] = float(seconds)
    return durations


def plan(n: int, tests: list[str] | None = None) -> list[list[tuple[str, float]]]:
    if n < 1:
        die("shard count must be at least 1")
    tests = go_list() if tests is None else tests
    durations = load_durations()
    weighted = sorted(
        ((t, durations.get(t, DEFAULT_SECONDS)) for t in tests),
        key=lambda item: (-item[1], item[0]),
    )
    shards: list[list[tuple[str, float]]] = [[] for _ in range(n)]
    loads = [0.0] * n
    for name, seconds in weighted:
        i = min(range(n), key=lambda k: (loads[k], k))
        shards[i].append((name, seconds))
        loads[i] += seconds
    for shard in shards:
        shard.sort()
    return shards


def regex_for(names: list[str]) -> str:
    if not names:
        return "^$"  # an empty shard selects nothing
    return "^(" + "|".join(re.escape(n) for n in names) + ")$"


def shard_index(n: int, i: int) -> None:
    if not 0 <= i < n:
        die(f"shard index {i} outside 0..{n - 1}")


def cmd_check(n: int) -> int:
    tests = go_list()
    shards = plan(n, tests)
    seen: dict[str, int] = {}
    for i, shard in enumerate(shards):
        for name, _ in shard:
            if name in seen:
                die(f"{name} is in shards {seen[name]} and {i}")
            seen[name] = i
    missing = sorted(set(tests) - set(seen))
    extra = sorted(set(seen) - set(tests))
    if missing or extra:
        die(f"shards do not match the test list: missing={missing} extra={extra}")
    # The regex is what actually selects tests: ask go which tests it matches.
    for i, shard in enumerate(shards):
        names = [name for name, _ in shard]
        selected = go_list(regex_for(names)) if names else []
        if selected != names:
            die(f"shard {i} regex selects {len(selected)} tests, expected {len(names)}: "
                f"{sorted(set(selected) ^ set(names))[:10]}")
    known = load_durations()
    stale = sorted(set(known) - set(tests))
    unknown = [t for t in tests if t not in known]
    for i, shard in enumerate(shards):
        print(f"shard {i}: {len(shard)} tests, ~{sum(s for _, s in shard) / 60:.1f} min estimated")
    print(f"ok: {len(tests)} tests in {n} shards, each exactly once"
          f" ({len(unknown)} without a recorded duration, {len(stale)} stale durations)")
    return 0


def with_database(dsn: str, database: str) -> str:
    parts = urllib.parse.urlsplit(dsn)
    if parts.scheme not in ("postgres", "postgresql"):
        die("--dsn must be a postgres:// URL")
    return urllib.parse.urlunsplit(parts._replace(path="/" + database))


def compile_binary(out: Path) -> None:
    subprocess.run(["go", "test", "-c", "-o", str(out), PKG], cwd=ROOT, check=True)


def run_binary(binary: Path, names: list[str], log: Path | None, env: dict[str, str]) -> int:
    args = [str(binary), "-test.run", regex_for(names), "-test.count=1", "-test.v",
            f"-test.timeout={SHARD_TIMEOUT}"]
    # Tests read fixtures relative to the package directory, as under go test.
    if log is None:
        return subprocess.run(args, cwd=PKG_DIR, env=env).returncode
    with log.open("w") as fh:
        return subprocess.run(args, cwd=PKG_DIR, env=env, stdout=fh, stderr=subprocess.STDOUT).returncode


def parse_results(log: Path) -> tuple[dict[str, float], list[str]]:
    times: dict[str, float] = {}
    failed: list[str] = []
    for line in log.read_text(errors="replace").splitlines():
        m = RESULT_RE.match(line)
        if m:
            times[m.group(2)] = float(m.group(3))
            if m.group(1) == "FAIL":
                failed.append(m.group(2))
    return times, failed


def write_times(path: Path, times: dict[str, float]) -> None:
    path.write_text("".join(f"{k}\t{v:.2f}\n" for k, v in sorted(times.items())))


def cmd_run(n: int, i: int, dsn: str | None, out_dir: Path) -> int:
    shard_index(n, i)
    names = [name for name, _ in plan(n)[i]]
    out_dir.mkdir(parents=True, exist_ok=True)
    binary = out_dir / "storage.test"
    compile_binary(binary)
    env = dict(os.environ, HEALTH_DB_TESTS="1")
    if dsn:
        env["READINESS_TEST_DSN"] = dsn
    log = out_dir / f"shard-{i}.log"
    print(f"shard {i}/{n}: {len(names)} tests", flush=True)
    start = time.monotonic()
    # Stream to the job log and keep a copy for timings.
    with log.open("w") as fh:
        proc = subprocess.Popen(
            [str(binary), "-test.run", regex_for(names), "-test.count=1", "-test.v",
             f"-test.timeout={SHARD_TIMEOUT}"],
            cwd=PKG_DIR, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
        )
        assert proc.stdout is not None
        for line in proc.stdout:
            sys.stdout.write(line)
            fh.write(line)
        code = proc.wait()
    elapsed = time.monotonic() - start
    times, failed = parse_results(log)
    write_times(out_dir / f"shard-{i}.durations.tsv", times)
    unaccounted = sorted(set(names) - set(times))
    print(f"shard {i}/{n}: exit {code} in {elapsed / 60:.1f} min; "
          f"{len(times)}/{len(names)} tests reported, {len(failed)} failed")
    if failed:
        print("failed: " + " ".join(failed))
    if code == 0 and unaccounted:
        print(f"::error::shard {i} did not report {len(unaccounted)} tests: {unaccounted[:10]}")
        return 1
    return code


def psql(admin_dsn: str, sql: str) -> None:
    subprocess.run([os.environ.get("PSQL", "psql"), admin_dsn, "-v", "ON_ERROR_STOP=1", "-qAtc", sql],
                   check=True)


def cmd_local(n: int, dsn: str, out_dir: Path, keep: bool) -> int:
    shards = plan(n)
    out_dir.mkdir(parents=True, exist_ok=True)
    binary = out_dir / "storage.test"
    t0 = time.monotonic()
    compile_binary(binary)
    print(f"compiled in {time.monotonic() - t0:.0f}s; logs in {out_dir}", flush=True)
    admin = with_database(dsn, "postgres")
    dbs = [f"health_storage_shard_{i}" for i in range(n)]
    for db in dbs:
        psql(admin, f'DROP DATABASE IF EXISTS "{db}" WITH (FORCE)')
        psql(admin, f'CREATE DATABASE "{db}"')

    def one(i: int) -> tuple[int, int, float, dict[str, float], list[str]]:
        env = dict(os.environ, HEALTH_DB_TESTS="1", READINESS_TEST_DSN=with_database(dsn, dbs[i]))
        log = out_dir / f"shard-{i}.log"
        start = time.monotonic()
        code = run_binary(binary, [name for name, _ in shards[i]], log, env)
        elapsed = time.monotonic() - start
        times, failed = parse_results(log)
        write_times(out_dir / f"shard-{i}.durations.tsv", times)
        print(f"  shard {i} done: exit {code}, {elapsed / 60:.1f} min", flush=True)
        return i, code, elapsed, times, failed

    start = time.monotonic()
    with concurrent.futures.ThreadPoolExecutor(max_workers=n) as pool:
        results = sorted(pool.map(one, range(n)))
    wall = time.monotonic() - start
    if not keep:
        for db in dbs:
            psql(admin, f'DROP DATABASE IF EXISTS "{db}" WITH (FORCE)')

    worst = 0
    total_test_seconds = 0.0
    print("\nshard  exit  tests  failed  minutes")
    for i, code, elapsed, times, failed in results:
        total_test_seconds += sum(times.values())
        missing = len(shards[i]) - len(times)
        print(f"{i:>5}  {code:>4}  {len(times):>5}  {len(failed):>6}  {elapsed / 60:>7.1f}"
              + (f"  ({missing} not reported)" if missing else ""))
        for name in failed:
            print(f"         FAIL {name}")
        if code != 0 or missing:
            worst = 1
    print(f"\nwall {wall / 60:.1f} min for {sum(len(s) for s in shards)} tests; "
          f"sum of test times {total_test_seconds / 60:.1f} min")
    return worst


def cmd_durations(logs: list[Path]) -> int:
    merged = load_durations()
    for log in logs:
        if log.suffix == ".tsv":
            for line in log.read_text().splitlines():
                name, seconds = line.split("\t")
                merged[name] = float(seconds)
        else:
            merged.update(parse_results(log)[0])
    tests = set(go_list())
    merged = {k: v for k, v in merged.items() if k in tests}
    header = ("# Recorded duration (seconds) of each internal/storage DB test; used only to\n"
              "# balance scripts/storage-test-shards.py. Refresh with\n"
              "#   scripts/storage-test-shards.py durations <shard logs or .durations.tsv>\n")
    DURATIONS.write_text(header + "".join(f"{k}\t{v:.2f}\n" for k, v in sorted(merged.items())))
    print(f"wrote {len(merged)} durations to {DURATIONS.relative_to(ROOT)}")
    return 0


def main() -> int:
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = p.add_subparsers(dest="cmd", required=True)
    sub.add_parser("list")
    for name in ("plan", "check"):
        sub.add_parser(name).add_argument("n", type=int)
    r = sub.add_parser("regex")
    r.add_argument("n", type=int)
    r.add_argument("i", type=int)
    r = sub.add_parser("run")
    r.add_argument("n", type=int)
    r.add_argument("i", type=int)
    r.add_argument("--dsn", help="defaults to READINESS_TEST_DSN / libpq env")
    r.add_argument("--out", type=Path, default=None)
    r = sub.add_parser("local")
    r.add_argument("n", type=int)
    r.add_argument("--dsn", required=True, help="postgres:// URL of a disposable server (superuser)")
    r.add_argument("--out", type=Path, default=None)
    r.add_argument("--keep", action="store_true", help="keep the shard databases")
    r = sub.add_parser("durations")
    r.add_argument("logs", type=Path, nargs="+")
    a = p.parse_args()

    if a.cmd == "list":
        print("\n".join(go_list()))
        return 0
    if a.cmd == "plan":
        for i, shard in enumerate(plan(a.n)):
            for name, seconds in shard:
                print(f"{i}\t{seconds:.2f}\t{name}")
        return 0
    if a.cmd == "regex":
        shard_index(a.n, a.i)
        print(regex_for([name for name, _ in plan(a.n)[a.i]]))
        return 0
    if a.cmd == "check":
        return cmd_check(a.n)
    if a.cmd == "run":
        out = a.out or Path(tempfile.mkdtemp(prefix="storage-shard-"))
        return cmd_run(a.n, a.i, a.dsn, out)
    if a.cmd == "local":
        out = a.out or Path(tempfile.mkdtemp(prefix="storage-shards-"))
        return cmd_local(a.n, a.dsn, out, a.keep)
    if a.cmd == "durations":
        return cmd_durations(a.logs)
    return 2


if __name__ == "__main__":
    sys.exit(main())
