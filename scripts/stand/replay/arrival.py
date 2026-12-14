"""One-use scratch cluster for offline replay. No network listener."""
from contextlib import contextmanager
from pathlib import Path
import shutil
import subprocess
import tempfile


@contextmanager
def scratch(pg):
    root = Path(tempfile.mkdtemp(prefix="health-audit.", dir="/private/tmp"))
    data = root / "db"
    try:
        subprocess.run([pg / "initdb", "-D", data, "-U", "postgres", "-A", "trust",
                        "--no-locale", "-E", "UTF8"], check=True, stdout=subprocess.DEVNULL)
        subprocess.run([pg / "pg_ctl", "-D", data, "-l", root / "log", "-o",
                        f"-k {root} -c listen_addresses='' -p 55789", "-w", "start"],
                       check=True, stdout=subprocess.DEVNULL)
        yield f"host={root} port=55789 user=postgres dbname=postgres sslmode=disable"
    finally:
        if (data / "postmaster.pid").exists():
            subprocess.run([pg / "pg_ctl", "-D", data, "-m", "fast", "-w", "stop"],
                           check=True, stdout=subprocess.DEVNULL)
        shutil.rmtree(root)


def replay(env, pg, workers=False):
    package, test = ("./cmd/server", "TestStandWorker") if workers else ("./internal/handler", "TestStandArrival")
    with scratch(pg) as destination:
        result = subprocess.run(
            ["go", "test", "-tags=stand", package, "-count=1",
             "-timeout=14m", "-run", f"^{test}$", "-v"],
            cwd=Path(__file__).resolve().parents[3], text=True, capture_output=True,
            env=dict(env, HEALTH_DB_TESTS="1", READINESS_TEST_DSN=destination))
    passed = False
    for line in result.stdout.splitlines():
        if line.startswith(f"--- PASS: {test}"):
            passed = True
        if line.startswith(("--- PASS:", "--- FAIL:")) or (
                ("stand_arrival_test.go:" in line and ": arrival " in line) or
                ("stand_worker_test.go:" in line and ": worker " in line)):
            print(line)
    if result.returncode or not passed:
        raise RuntimeError(f"{test} failed or did not run. Raw diagnostics suppressed.")
