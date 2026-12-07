#!/usr/bin/env python3
"""Unit checks for the worker's optional dbt partial-parse cache (no database needed)."""

import contextlib
import json
import os
from pathlib import Path
import sys
import subprocess
import tempfile
import types
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
if "psycopg2" not in sys.modules:
    # The cache never touches the database; stub the driver so the test runs on
    # a bare CI Python.
    stub = types.ModuleType("psycopg2")
    stub.Error = Exception
    stub.extensions = types.ModuleType("psycopg2.extensions")
    stub.extensions.parse_dsn = lambda dsn: {}
    sys.modules["psycopg2"] = stub
    sys.modules["psycopg2.extensions"] = stub.extensions

import tenant_aggregate_worker as worker  # noqa: E402

TENANT = "0123456789abcdef0123456789abcdef"
REAL_REPLACE, REAL_UNLINK = os.replace, os.unlink


def failing_cache_io():
    # Fail only the cache's staged-file calls; temporary-directory cleanup
    # elsewhere keeps working.
    def replace(*args, **kwargs):
        if str(args[0]).startswith(".aggregates.msgpack."):
            raise OSError("replace")
        return REAL_REPLACE(*args, **kwargs)

    def unlink(*args, **kwargs):
        if str(args[0]).startswith(".aggregates.msgpack."):
            raise OSError("unlink")
        return REAL_UNLINK(*args, **kwargs)

    return mock.patch("os.replace", side_effect=replace), mock.patch("os.unlink", side_effect=unlink)


class FakeDbt(subprocess.Popen):
    """Stands in for `dbt build`: writes a passing receipt and parse state, then runs
    a real, trivial child, so the worker's process ownership sees a real exit."""

    def __init__(self, cmd, **_):
        target = Path(cmd[cmd.index("--target-path") + 1])
        target.mkdir(parents=True, exist_ok=True)
        results = [
            {"unique_id": f"model.p.{name}", "status": "success"}
            for name in ("hourly_metrics", "daily_metrics", "step_hour_state", "retained_metric_points")
        ] + [{"unique_id": "test.p.check", "status": "pass"}]
        (target / "run_results.json").write_text(json.dumps({"results": results}))
        (target / "partial_parse.msgpack").write_bytes(b"parse-state")
        super().__init__([sys.executable, "-c", "pass"], start_new_session=True)


class ParseCacheTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.base = Path(os.path.realpath(self.tmp.name))
        self.root = self.base / "cache"
        self.root.mkdir(mode=0o700)

    def tearDown(self):
        self.tmp.cleanup()

    def open(self, root=None, tenant=TENANT):
        with mock.patch.dict(os.environ, {"HEALTH_DBT_PARSE_CACHE_DIR": str(root or self.root)}):
            return worker.ParseCache.open(tenant, "aggregates")

    def test_private_root_round_trip(self):
        cache = self.open()
        self.assertIsNotNone(cache)
        target = self.base / "run1"
        target.mkdir()
        (target / "partial_parse.msgpack").write_bytes(b"state")
        cache.save(target)
        cache.close()
        self.assertEqual(oct((self.root / TENANT).stat().st_mode & 0o777), "0o700")
        self.assertEqual(oct((self.root / TENANT / "aggregates.msgpack").stat().st_mode & 0o777), "0o600")
        cache = self.open()
        fresh = self.base / "run2"
        cache.restore(fresh)
        cache.close()
        self.assertEqual((fresh / "partial_parse.msgpack").read_bytes(), b"state")

    def test_disabled_when_unset_or_relative(self):
        with mock.patch.dict(os.environ, {"HEALTH_DBT_PARSE_CACHE_DIR": ""}):
            self.assertIsNone(worker.ParseCache.open(TENANT, "aggregates"))
        self.assertIsNone(self.open(root="relative/cache"))
        self.assertIsNone(self.open(root=str(self.root) + "/../cache"))
        self.assertIsNone(self.open(tenant="../escape"))

    def test_rejects_shared_root(self):
        self.root.chmod(0o770)
        self.assertIsNone(self.open())
        self.root.chmod(0o1777)
        self.assertIsNone(self.open())

    def test_rejects_symlinked_root_and_ancestor(self):
        link = self.base / "link"
        link.symlink_to(self.root)
        self.assertIsNone(self.open(root=link))
        nested = self.root / "inner"
        nested.mkdir(mode=0o700)
        self.assertIsNotNone(self.open(root=nested))
        self.assertIsNone(self.open(root=link / "inner"))

    def test_rejects_writable_non_sticky_ancestor(self):
        nested = self.root / "inner"
        nested.mkdir(mode=0o700)
        self.root.chmod(0o777)
        self.assertIsNone(self.open(root=nested))
        self.root.chmod(0o1777)
        cache = self.open(root=nested)
        self.assertIsNotNone(cache)
        cache.close()

    def test_rejects_exposed_tenant_directory(self):
        (self.root / TENANT).mkdir(mode=0o700)
        (self.root / TENANT).chmod(0o750)
        self.assertIsNone(self.open())
        (self.root / TENANT).rmdir()
        (self.root / TENANT).symlink_to(self.base)
        self.assertIsNone(self.open())

    def test_restore_ignores_symlinked_state(self):
        cache = self.open()
        secret = self.base / "secret"
        secret.write_bytes(b"not parse state")
        os.symlink(secret, "aggregates.msgpack", dir_fd=cache.fd)
        target = self.base / "run"
        cache.restore(target)
        cache.close()
        self.assertFalse((target / "partial_parse.msgpack").exists())

    def test_save_failure_is_best_effort(self):
        cache = self.open()
        target = self.base / "run"
        target.mkdir()
        (target / "partial_parse.msgpack").write_bytes(b"state")
        failing_replace, failing_unlink = failing_cache_io()
        with failing_replace, failing_unlink as unlink:
            cache.save(target)  # must not raise
        self.assertEqual(len([c for c in unlink.call_args_list if str(c.args[0]).startswith(".aggregates")]), 1)
        cache.close()

    def test_build_publishes_when_cache_replace_and_cleanup_fail(self):
        config = {"user": "health_t_" + TENANT, "password": "synthetic", "host": "h", "dbname": "d", "port": 5432}
        failing_replace, failing_unlink = failing_cache_io()
        with mock.patch.dict(os.environ, {"HEALTH_DBT_PARSE_CACHE_DIR": str(self.root)}), \
                mock.patch.object(worker.subprocess, "Popen", FakeDbt), failing_replace as replace, failing_unlink as unlink:
            worker.build(config, "tenant_schema", ["2026-01-01"], "00000000-0000-4000-8000-000000000001")
        self.assertTrue(any(str(c.args[0]).startswith(".aggregates") for c in replace.call_args_list))
        self.assertTrue(any(str(c.args[0]).startswith(".aggregates") for c in unlink.call_args_list))
        self.assertFalse((self.root / TENANT / "aggregates.msgpack").exists())

    def test_build_passes_run_values_outside_vars(self):
        seen = {}

        class Capture(FakeDbt):
            def __init__(self, cmd, env=None, **kwargs):
                seen["vars"] = json.loads(cmd[cmd.index("--vars") + 1])
                seen["env"] = env
                super().__init__(cmd, **kwargs)

        config = {"user": "health_t_" + TENANT, "password": "synthetic", "host": "h", "dbname": "d", "port": 5432}
        with mock.patch.dict(os.environ, {"HEALTH_DBT_PARSE_CACHE_DIR": str(self.root)}), \
                mock.patch.object(worker.subprocess, "Popen", Capture):
            worker.build(config, "tenant_schema", ["2026-01-01"], "00000000-0000-4000-8000-000000000001")
        self.assertNotIn("affected_dates", seen["vars"])
        self.assertNotIn("tenant_aggregate_attempt", seen["vars"])
        self.assertEqual(json.loads(seen["env"]["HEALTH_DBT_RUN_AFFECTED_DATES"]), ["2026-01-01"])
        self.assertEqual(seen["env"]["HEALTH_DBT_RUN_ATTEMPT"], "00000000-0000-4000-8000-000000000001")
        self.assertEqual((self.root / TENANT / "aggregates.msgpack").read_bytes(), b"parse-state")

    def open_tracking_fds(self, **patches):
        """Open the cache while recording every descriptor os.open returns."""
        opened = []
        real_open = os.open

        def tracking_open(*args, **kwargs):
            fd = real_open(*args, **kwargs)
            opened.append(fd)
            return fd

        with mock.patch("os.open", side_effect=tracking_open):
            with contextlib.ExitStack() as stack:
                for target, side_effect in patches.items():
                    stack.enter_context(mock.patch(target, side_effect=side_effect))
                cache = self.open()
        return cache, opened

    def assert_closed(self, fds):
        self.assertTrue(fds, "expected the cache to acquire descriptors")
        for fd in fds:
            with self.assertRaises(OSError, msg=f"descriptor {fd} leaked"):
                os.fstat(fd)

    def test_fstat_failure_on_tenant_directory_closes_descriptors(self):
        real_fstat = os.fstat
        calls = []
        tenant_call = len(self.root.parts) + 1  # ancestors, root, then tenant dir

        def fstat(fd):
            calls.append(fd)
            if len(calls) == tenant_call:
                raise OSError("fstat")
            return real_fstat(fd)

        cache, opened = self.open_tracking_fds(**{"os.fstat": fstat})
        self.assertIsNone(cache)
        self.assertEqual(len(calls), tenant_call)
        self.assert_closed(opened)

    def test_fstat_failure_during_root_walk_closes_descriptors(self):
        cache, opened = self.open_tracking_fds(**{"os.fstat": OSError("fstat")})
        self.assertIsNone(cache)
        self.assert_closed(opened)

    def test_open_failure_mid_walk_closes_descriptors(self):
        real_open = os.open
        def failing_open(path, *args, **kwargs):
            if path == self.root.name:
                raise OSError("open")
            return real_open(path, *args, **kwargs)
        opened = []
        def tracking(path, *args, **kwargs):
            fd = failing_open(path, *args, **kwargs)
            opened.append(fd)
            return fd
        with mock.patch("os.open", side_effect=tracking):
            self.assertIsNone(self.open())
        self.assert_closed(opened)

    def test_initial_root_open_failure_disables_cache(self):
        real_open = os.open
        def failing_open(path, *args, **kwargs):
            if path == "/":
                raise OSError("open /")
            return real_open(path, *args, **kwargs)
        with mock.patch("os.open", side_effect=failing_open):
            self.assertIsNone(self.open())

    def test_build_proceeds_without_cache_when_validation_fails(self):
        config = {"user": "health_t_" + TENANT, "password": "synthetic", "host": "h", "dbname": "d", "port": 5432}
        real_fstat = os.fstat
        tenant_call = len(self.root.parts) + 1
        calls = []

        def fstat(fd):
            calls.append(fd)
            if len(calls) == tenant_call:
                raise OSError("fstat")
            return real_fstat(fd)

        with mock.patch.dict(os.environ, {"HEALTH_DBT_PARSE_CACHE_DIR": str(self.root)}), \
                mock.patch.object(worker.subprocess, "Popen", FakeDbt), mock.patch("os.fstat", side_effect=fstat):
            worker.build(config, "tenant_schema", ["2026-01-01"], "00000000-0000-4000-8000-000000000001")
        self.assertFalse((self.root / TENANT / "aggregates.msgpack").exists())

    def test_tmpdir_failure_closes_cache_descriptor(self):
        config = {"user": "health_t_" + TENANT, "password": "synthetic", "host": "h", "dbname": "d", "port": 5432}
        acquired = []
        real_open = worker.ParseCache.open.__func__

        def spying_open(cls, tenant, target):
            cache = real_open(cls, tenant, target)
            acquired.append(cache)
            return cache

        with mock.patch.dict(os.environ, {"HEALTH_DBT_PARSE_CACHE_DIR": str(self.root)}), \
                mock.patch.object(worker.ParseCache, "open", classmethod(spying_open)), \
                mock.patch.object(worker.tempfile, "TemporaryDirectory", side_effect=OSError("no tmp")):
            with self.assertRaises(OSError):
                worker.build(config, "tenant_schema", ["2026-01-01"], "00000000-0000-4000-8000-000000000001")
        self.assertIsNotNone(acquired[0])
        self.assert_closed([acquired[0].fd])


class CycleLineTest(unittest.TestCase):
    """The per-poll timing line is extra output: the status line keeps its format."""

    def test_idle_poll_has_no_cycle_line(self):
        worker.cycle_reset()
        self.assertIsNone(worker.cycle_line("idle", 0))

    def test_cycle_line_reports_kind_builds_and_parse_state(self):
        worker.cycle_reset()
        worker.CYCLE.update(kind="bootstrap", dates=16)
        worker.cycle_note_build("aggregates", 2.5, "cold")
        worker.cycle_note_build("decisions", 1.0, "warm")
        line = json.loads(worker.cycle_line("building", 0))
        self.assertEqual(line["event"], "cycle")
        self.assertEqual((line["kind"], line["dates"], line["dbt_builds"]), ("bootstrap", 16, 2))
        self.assertEqual((line["dbt_seconds"], line["dbt_aggregate_seconds"], line["dbt_decision_seconds"]), (3.5, 2.5, 1.0))
        self.assertEqual(line["parse"], "mixed")
        # No key spelled "status": health checks grep the status line only.
        self.assertNotIn('"status"', worker.cycle_line("building", 0))
        worker.CYCLE.clear()


if __name__ == "__main__":
    unittest.main()
