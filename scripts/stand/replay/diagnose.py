"""Run a retrospective sensitivity analysis on an offline, read-only stand."""
import argparse
from datetime import date
import json
import os
from pathlib import Path
import subprocess

from arrival import replay
from sleep_checks import render
from prepare import read_metadata, summary
from scenarios import scenarios, weekly_scenarios

if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--socket", type=Path, required=True)
    parser.add_argument("--port", type=int, required=True)
    parser.add_argument("--snapshot", type=date.fromisoformat, required=True)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--comparisons", action="store_true")
    mode.add_argument("--workers", action="store_true")
    mode.add_argument("--arrival", action="store_true")
    mode.add_argument("--gates-only", action="store_true")
    mode.add_argument("--illness-variants", action="store_true")
    mode.add_argument("--illness-sparse", action="store_true")
    mode.add_argument("--illness-weekly", action="store_true")
    mode.add_argument("--illness-seven", action="store_true")
    mode.add_argument("--illness-moderate", action="store_true")
    parser.add_argument("--pg-bin", type=Path, default=Path("/opt/homebrew/opt/postgresql@18/bin"))
    args = parser.parse_args()
    socket = args.socket.resolve(strict=True)
    meta = summary(read_metadata(socket, args.port, 32), args.snapshot)
    # This exploratory analysis uses all available days, including previously
    # examined v5 dates. It cannot be used as holdout evidence.
    start = meta["live_start"]
    if args.comparisons:
        sql = r"""
BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
SET LOCAL search_path=pg_catalog,health;
SET LOCAL TIME ZONE 'Europe/Belgrade';
SET LOCAL statement_timeout='90s';
SELECT count(*)=1 AND bool_and(schema_name='health' AND is_admin AND
 password_hash='stand-disabled-no-login') AND inet_server_addr() IS NULL AS safe
 FROM health_registry.users \gset
\if :safe
""" + render() + (Path(__file__).parent / "chip_check.sql").read_text() + "\n\\endif\nROLLBACK;"
        result = subprocess.run(
            ["psql", "-XAtqw", "-v", "ON_ERROR_STOP=1", "-v", f"start={start}",
             "-v", f"end={args.snapshot}", "-h", str(socket), "-p", str(args.port),
             "-U", "postgres", "-d", "aistack"], input=sql, text=True,
            env={"PATH": "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"}, capture_output=True)
        if result.returncode or not result.stdout.startswith("variation|"):
            raise RuntimeError("Comparison failed. Database diagnostics suppressed.")
        print(result.stdout, end="")
        raise SystemExit(0)
    runs = []
    schedule = weekly_scenarios if args.illness_weekly else scenarios
    for s in schedule(start, args.snapshot):
        if s.delay or s.name == "T9-night-only":
            continue  # arrival and daytime changes have no night-level proxy
        runs.append(dict(name=s.name, removed=sorted(s.removed)))
    if args.illness_seven or args.illness_moderate:
        runs.extend(dict(name=s.name, removed=sorted(s.removed))
                    for s in weekly_scenarios(start, args.snapshot) if s.name != "full")
    variants = args.illness_variants or args.illness_sparse or args.illness_weekly or args.illness_seven or args.illness_moderate
    config = dict(gatesOnly=args.gates_only or variants, illnessVariants=variants,
                  illnessSparse=args.illness_sparse or args.illness_weekly,
                  illnessSeven=args.illness_seven or args.illness_weekly or args.illness_moderate,
                  illnessModerate=args.illness_moderate,
                  socket=str(socket), port=args.port,
                  start=start, end=args.snapshot, runs=runs)
    env = {k: os.environ[k] for k in ("PATH", "HOME", "TMPDIR", "GOCACHE", "GOPATH") if k in os.environ}
    env.update(STAND_NIGHT_CONFIG=json.dumps(config, default=str), GOPROXY="off")
    if args.arrival or args.workers:
        replay(env, args.pg_bin, args.workers)
        raise SystemExit(0)
    subprocess.run(["go", "test", "-tags=stand", "./internal/storage", "-count=1",
                    "-timeout=12m" if variants else "-timeout=6m", "-run", "^TestStandNightSensitivity$", "-v"],
                   cwd=Path(__file__).resolve().parents[3], env=env, check=True)
