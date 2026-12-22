#!/usr/bin/env python3
"""Maintain published hourly and daily dbt aggregates for one enrolled Health tenant."""

import argparse
import contextlib
import hashlib
from datetime import date
import json
import os
from pathlib import Path
import re
import signal
import ssl
import stat
import subprocess
import sys
import tempfile
import threading
import time
import uuid

import psycopg2
from psycopg2.extensions import parse_dsn

PROJECT = Path(__file__).resolve().parents[1]
FORMULA = "aggregate_serving_v6"
SCHEMA_VERSION = 48
SCHEMA_CHECKSUM = "8a777cf53e33b6c76970dce89abd5e68fd2715891e6caa4885edf4734364b1da"
RUN_APPLICATION = "hdbt-run-"
SURVIVED = "dbt_backend_survived"
JOURNAL = "_cache_maintenance_v1"
POINTS = "metric_name,date,source,qty,quality,health_record_id,origin,units,id,received_at,source_snapshot_at"
DAILY = (
    "date,hrv_avg,rhr_avg,sleep_total,sleep_deep,sleep_rem,sleep_core,sleep_awake,"
    "sleep_unspecified,steps,calories,exercise_min,spo2_avg,vo2_avg,resp_avg"
)
STEPS = "('step_count','__healthkit_archive_sample:step_count')"
WORK = (
    "hdbt_i_publish,hdbt_i_calendar,hdbt_i_points,hdbt_i_records,hdbt_i_repairs,hdbt_i_daily_withdrawals,"
    "hdbt_w_points,hdbt_w_step,hdbt_w_hourly,hdbt_w_daily"
)
DECISION_MODELS = ["worker_energy_decisions", "hdbt_readiness_decisions", "worker_today_decisions", "worker_insight_decisions",
                   "worker_insight_decisions_v2", "worker_insight_decisions_v3", "worker_insight_decisions_v4", "worker_insight_decisions_v5", "worker_insight_decisions_v6",
                   "worker_insight_decisions_v7", "worker_insight_decisions_v8"]
# The (metric, formula_version) pairs this release computes, each with the
# relation its dbt model stages results in. This constant, not any row in the
# database, decides which formula versions run: the queue trigger accepts every
# version of a decision metric (contract v30), and a queued receipt of a pair
# missing here is blocked as 'unsupported_formula' without delaying supported
# receipts. A new version of a formula is one entry here, its own dbt model
# (listed in DECISION_MODELS, filtering `formula_version = N`) and, for
# insight_day, its own entry in INSIGHT_INTEGRITY (insight_day/2: V30-2,
# insight_day/3: V30b, insight_day/4: partial day, insight_day/5: night series, insight_day/6: no max_jump on night keys,
# insight_day/7: night keys judged against the readiness night baseline,
# insight_day/8: stale night baseline; readiness/7: floored heart-rate spread and baseline freshness;
# energy_bank/6: no stage factor, normalised drain, pending target-day activity, morning capacity;
# readiness/8: formula 7 without the long-sleep penalty, today's night counted once in the sleep z;
# readiness/9: the arithmetic of 8 on the nights of one device).
SUPPORTED_FORMULAS = {
    ("energy_bank", 5): "hdbt_w_energy",
    ("energy_bank", 6): "hdbt_w_energy",
    ("readiness", 3): "hdbt_w_readiness",
    ("readiness", 4): "hdbt_w_readiness",
    ("readiness", 5): "hdbt_w_readiness",
    ("readiness", 6): "hdbt_w_readiness",
    ("readiness", 7): "hdbt_w_readiness",
    ("readiness", 8): "hdbt_w_readiness",
    ("readiness", 9): "hdbt_w_readiness",
    ("today_decision", 1): "hdbt_w_today",
    ("insight_day", 1): "hdbt_w_insight",
    ("insight_day", 2): "hdbt_w_insight_v2",
    ("insight_day", 3): "hdbt_w_insight_v3",
    ("insight_day", 4): "hdbt_w_insight_v4",
    ("insight_day", 5): "hdbt_w_insight_v5",
    ("insight_day", 6): "hdbt_w_insight_v6",
    ("insight_day", 7): "hdbt_w_insight_v7",
    ("insight_day", 8): "hdbt_w_insight_v8",
}
UNSUPPORTED_FORMULA = "unsupported_formula"
SUPPORTED_PAIRS_SQL = ",".join(f"('{metric}',{version})" for metric, version in SUPPORTED_FORMULAS)
STAGED_SQL = " union all ".join(
    f"select metric,decision_key,input_hash,formula_version,result from {table}"
    for table in dict.fromkeys(SUPPORTED_FORMULAS.values())
)
# insight_day is calculated by dbt alone: its receipt carries no reference
# result, so the worker checks the integrity of the result against the receipt
# inputs. Each failed check blocks the receipt with its own reason. `s` is the
# staged result row and `j` the receipt (inputs); both are single rows here.
def insight_policy_revision(raw):
    """hex sha256 of "insight_models_v2", a newline and the canonical JSON of the
    insight_policy block of metric_presentation.yml: the only part the insight_*
    dbt models read. Canonical JSON: sorted keys, no whitespace, shortest
    round-trip numbers, ASCII escapes only for control characters. Identical to
    dbtmetrics.InsightPolicyRevision in Go (shared test vector)."""
    import yaml

    doc = yaml.safe_load(raw)
    policy = next(m for m in doc["models"] if m["name"] == "semantic_metric_presentation_v1"
                  )["config"]["meta"]["health_presentation"]["insight_policy"]
    text = json.dumps(policy, sort_keys=True, separators=(",", ":"), ensure_ascii=False)
    return hashlib.sha256(b"insight_models_v2\n" + text.encode()).hexdigest()


def insight_policy_rev():
    """policy_rev of the policy this image computes with. A receipt of another
    revision is never computed here: dbt would apply this image's thresholds
    under the other revision's immutable hash."""
    return insight_policy_revision((PROJECT / "models" / "metric_presentation.yml").read_bytes())


INSIGHT_INTEGRITY_TEMPLATE = """case
    when s.result->>'schema' is distinct from 'insight_day/{version}' then 'schema'
    when jsonb_typeof(s.result->'findings') is distinct from 'array'
      or jsonb_array_length(s.result->'findings')>3 then 'too_many_findings'
    when s.result#>>'{verdict,mode}' is distinct from coalesce(j.inputs->>'mode','unknown') then 'mode_mismatch'
    when coalesce(s.result#>'{verdict,readiness_echo}','null'::jsonb) is distinct from
         (case when jsonb_typeof(j.inputs->'readiness')='number' then j.inputs->'readiness' else 'null'::jsonb end)
      then 'readiness_echo'
    when s.result->>'policy_rev' is distinct from j.inputs->>'policy_rev' then 'policy_rev'
    when s.result#>>'{verdict,reason_finding_id}' is not null and not exists (
        select from jsonb_array_elements(s.result->'findings') f
        where f->>'finding_key'=s.result#>>'{verdict,reason_finding_id}') then 'reason_not_in_findings'
    when jsonb_typeof(s.result->'monitor') is distinct from 'array'
      or (select array_agg(m->>'key' order by o) from jsonb_array_elements(s.result->'monitor') with ordinality t(m,o))
         is distinct from array['resting_hr','hrv','respiratory_rate','wrist_temp','spo2','sleep_duration'] then 'monitor_keys'
    end"""
# One integrity check per supported insight_day formula version (the schema
# string names the version, so a /1 result never passes as /2 and back).
# insight_day/3 and /4 results also carry the presentation block (the verdict rules
# and the values dbt derives from them): a result without it is blocked.
# The fields every presentation block must carry, with the JSON kinds each may
# have; the same list as presentationFields in internal/insight/presentation.go
# (the Go decoder rejects a block that misses any of them).
PRESENTATION_FIELDS = [
    ("day_parts,morning_until_hour", "number"), ("day_parts,day_until_hour", "number"),
    ("stand_in,same_mode_only", "boolean"), ("stand_in,drop_kinds", "array"),
    ("stand_in,drop_on_readiness_mismatch", "boolean"), ("stand_in,drop_modes", "array"),
    ("preliminary,cap_modes", "object"), ("preliminary,mode", "string null"), ("preliminary,action_id", "string null"),
    ("night,default_wake_min", "number"), ("night,bedtime_min", "number null"), ("night,past_from_min", "number null"),
    ("update,rules", "array"), ("update,fallback", "string"),
    ("update,facts,sleep_today_milli", "number null"), ("update,facts,readiness", "number null"),
]
PRESENTATION_UPDATE_TESTS = ("finding_appeared", "fact_changed")


def _presentation_element_checks():
    """Conditions on what the arrays and maps of the block hold (the field kinds are checked apart)."""
    def arr(path):
        x = "s.result#>'{presentation,%s}'" % path
        return "case when jsonb_typeof(%s) = 'array' then %s else '[]'::jsonb end" % (x, x)
    checks = [
        "exists (select from jsonb_array_elements(%s) e where jsonb_typeof(e) is distinct from 'string')" % arr(path)
        for path in ("stand_in,drop_kinds", "stand_in,drop_modes")]
    cap = "s.result#>'{presentation,preliminary,cap_modes}'"
    checks.append(
        "exists (select from jsonb_each(case when jsonb_typeof(%s) = 'object' then %s else '{}'::jsonb end) c"
        " where jsonb_typeof(c.value) is distinct from 'string')" % (cap, cap))
    tests = ", ".join("'%s'" % t for t in PRESENTATION_UPDATE_TESTS)
    checks.append(
        "exists (select from jsonb_array_elements(%s) e where not (jsonb_typeof(e) = 'object'"
        " and coalesce(jsonb_typeof(e->'reason'), '') = 'string' and e->>'reason' <> ''"
        " and coalesce(jsonb_typeof(e->'key'), '') = 'string' and e->>'key' <> ''"
        " and coalesce(jsonb_typeof(e->'test'), '') = 'string' and e->>'test' in (%s)"
        " and coalesce(jsonb_typeof(e->'null_changes'), 'boolean') = 'boolean'))" % (arr("update,rules"), tests))
    return checks


INSIGHT_INTEGRITY_V3_EXTRA = (
    "\n    when jsonb_typeof(s.result->'presentation') is distinct from 'object'\n      or "
    + "\n      or ".join(
        "coalesce(jsonb_typeof(s.result#>'{presentation,%s}'), 'missing') not in (%s)"
        % (path, ", ".join("'%s'" % kind for kind in kinds.split()))
        for path, kinds in PRESENTATION_FIELDS)
    + "\n      or " + "\n      or ".join(_presentation_element_checks())
    + " then 'presentation'\n    end")
INSIGHT_INTEGRITY = {
    version: INSIGHT_INTEGRITY_TEMPLATE.replace("{version}", str(version))
    for metric, version in SUPPORTED_FORMULAS if metric == "insight_day"
}
for _version in (3, 4, 5, 6, 7, 8):  # /4 to /8 carry the same presentation block as /3
    INSIGHT_INTEGRITY[_version] = INSIGHT_INTEGRITY[_version].removesuffix("end") + INSIGHT_INTEGRITY_V3_EXTRA.lstrip("\n")
INSIGHT_INTEGRITY_ALL = "case j.formula_version " + " ".join(
    f"when {version} then ({sql})" for version, sql in INSIGHT_INTEGRITY.items()) + " end"
STOP = threading.Event()
active_connection = None


def cancel_on_shutdown(read_fd):
    # CPython can defer the Python signal handler while its main thread waits
    # inside libpq. The low-level signal handler writes this byte immediately.
    os.read(read_fd, 1)
    request_stop()
    while (conn := active_connection) is not None and not conn.closed:
        try:
            conn.cancel()
        except psycopg2.Error:
            return
        time.sleep(0.1)


# Per-cycle timing, reported as one extra JSON line ("event": "cycle") before the
# status line. It only observes, except the keys capture() leaves for once():
# `backfill_pending`, `dirty_flood` and `bootstrap_limit` (the batch was sized by the planner).
CYCLE = {}


def cycle_reset():
    CYCLE.clear()
    CYCLE.update(started=time.monotonic(), kind="none", dates=0, receipts=0, stale=0, dbt_builds=0,
                 dbt_seconds=0.0, dbt_aggregate_seconds=0.0, dbt_decision_seconds=0.0, parse="n/a",
                 decision_seconds=0.0, decision_results="", batch_limit=0, replay_limit=0, dirty_flood=False,
                 replay_builds=0, replay_published=0, replay_blocked={}, replay_deferred=0, replay_requeued=0,
                 replay_stop="")


def cycle_note_build(target, seconds, parse):
    CYCLE["dbt_builds"] = CYCLE.get("dbt_builds", 0) + 1
    CYCLE["dbt_seconds"] = round(CYCLE.get("dbt_seconds", 0.0) + seconds, 3)
    key = "dbt_decision_seconds" if target == "decisions" else "dbt_aggregate_seconds"
    CYCLE[key] = round(CYCLE.get(key, 0.0) + seconds, 3)
    seen = CYCLE.get("parse", "n/a")
    CYCLE["parse"] = parse if seen in ("n/a", parse) else "mixed"


def cycle_line(result, failures, backlog=None):
    """The cycle line for the finished poll, or None when the worker did no work."""
    if not CYCLE or (CYCLE.get("kind") == "none" and not CYCLE.get("receipts") and not CYCLE.get("dbt_builds")
                     and not CYCLE.get("replay_blocked") and not CYCLE.get("replay_requeued")):
        return None
    line = {"event": "cycle", "result": result, "kind": CYCLE["kind"], "dates": CYCLE["dates"],
            "receipts": CYCLE["receipts"], "stale": CYCLE["stale"], "dbt_builds": CYCLE["dbt_builds"],
            "dbt_seconds": CYCLE["dbt_seconds"], "dbt_aggregate_seconds": CYCLE["dbt_aggregate_seconds"],
            "dbt_decision_seconds": CYCLE["dbt_decision_seconds"], "parse": CYCLE["parse"],
            "decision_seconds": CYCLE["decision_seconds"],
            "batch_limit": CYCLE["batch_limit"], "replay_limit": CYCLE["replay_limit"],
            "dirty_flood": bool(CYCLE.get("dirty_flood")),
            # Replay outcomes, counts only: builds, matched and published receipts, blocked
            # ones per reason, unsupported ones queued again, deferred ones (another insight
            # policy revision; latest count), and why the poll's replay stopped.
            "replay_builds": CYCLE.get("replay_builds", 0), "replay_published": CYCLE.get("replay_published", 0),
            "replay_blocked": CYCLE.get("replay_blocked") or {}, "replay_deferred": CYCLE.get("replay_deferred", 0),
            "replay_requeued": CYCLE.get("replay_requeued", 0), "replay_stop": CYCLE.get("replay_stop", ""),
            "total_seconds": round(time.monotonic() - CYCLE["started"], 3), "failures": failures}
    return json.dumps(line)


class WorkerError(Exception):
    """Safe, fixed diagnostic category for a failed poll."""


def setting(name, default, pattern):
    value = os.getenv(name, default)
    if not re.fullmatch(pattern, value):
        raise WorkerError("configuration")
    return value


def dbt_session_options(schema, application):
    # dbt-postgres passes its own `options` (the search_path) to libpq, and
    # libpq then ignores PGOPTIONS. The profile therefore leaves search_path and
    # application_name empty and every dbt session gets them, plus the timeouts,
    # through PGOPTIONS. The names are fixed or validated, so none contain spaces.
    statement = setting("HEALTH_DBT_STATEMENT_TIMEOUT", "20min", r"[1-9][0-9]{0,8}(ms|s|min)")
    lock = setting("HEALTH_DBT_LOCK_TIMEOUT", "30s", r"[1-9][0-9]{0,8}(ms|s|min)")
    return (
        f"-c search_path={schema},pg_catalog -c statement_timeout={statement} "
        f"-c lock_timeout={lock} -c application_name={application}"
    )


def grace_seconds(name, default):
    return float(setting(name, default, r"[0-9]{1,3}(\.[0-9])?"))


# Every shutdown step shares one monotonic deadline that starts when cleanup
# starts: the signal graces and the SIGKILL settle, then the backend reaper, then
# the best-effort status write. The deadline must stay below Compose's 60 s
# stop_grace_period, so it is capped at 50 s.
KILL_SETTLE = 2.0
REAPER_RESERVE = 6.0
STATUS_RESERVE = 3.0
STATUS_MIN = 2.0  # write_status_by starts only with this much left: below the reserve
SHUTDOWN_DEADLINE_MAX = 50.0
DRAIN_SETTLE = 2.0


def shutdown_deadline_seconds():
    budget = float(setting("HEALTH_DBT_SHUTDOWN_DEADLINE_SECONDS", "45", r"[0-9]{1,2}(\.[0-9])?"))
    if not KILL_SETTLE + REAPER_RESERVE + STATUS_RESERVE <= budget <= SHUTDOWN_DEADLINE_MAX:
        raise WorkerError("configuration")
    return budget


def shutdown_graces():
    """Return (SIGINT grace, SIGTERM grace, shutdown deadline), validated together."""
    graces = (
        grace_seconds("HEALTH_DBT_SIGINT_GRACE_SECONDS", "8"),
        grace_seconds("HEALTH_DBT_SIGTERM_GRACE_SECONDS", "4"),
    )
    budget = shutdown_deadline_seconds()
    if sum(graces) + KILL_SETTLE + REAPER_RESERVE + STATUS_RESERVE > budget:
        raise WorkerError("configuration")
    return (*graces, budget)


PR_SET_CHILD_SUBREAPER = 36
_subreaper = None


def child_subreaper():
    """On Linux, make this process the reaper of every orphaned dbt descendant (once).

    Then no dbt process can leave the worker's process tree, and a descendant's PID
    cannot be reused until the worker itself reaps it. Returns False elsewhere or
    if the kernel refuses; ownership then falls back to the process group.
    """
    global _subreaper
    if _subreaper is None:
        _subreaper = False
        if sys.platform.startswith("linux") and Path("/proc/self/stat").exists():
            try:
                import ctypes

                libc = ctypes.CDLL(None, use_errno=True)
                _subreaper = libc.prctl(PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) == 0
            except (OSError, AttributeError):
                _subreaper = False
    return _subreaper


def proc_table():
    """pid -> (state, ppid, pgrp) for every visible process (Linux /proc)."""
    table = {}
    for entry in os.scandir("/proc"):
        if not entry.name.isdigit():
            continue
        try:
            raw = Path(entry.path, "stat").read_text()
        except OSError:
            continue  # exited between scandir and read
        fields = raw[raw.rindex(")") + 2:].split()
        table[int(entry.name)] = (fields[0], int(fields[1]), int(fields[2]))
    return table


class OwnedTree:
    """The dbt process tree of one build, and how to drain it.

    Linux with the child subreaper: the leader is never reaped before the tree has
    drained, so its PID, which is also the process group and session id, stays
    allocated to this run and `killpg` cannot reach another group. Orphans come
    back to the worker as direct children, which only the worker reaps, so their
    PIDs are stable too. Ownership is every descendant of the worker except the
    subtrees of children that existed before the build (none in production; the
    worker runs one subprocess at a time). A descendant that left the group is
    signalled only once it is a direct child: SIGKILL on its parents makes it one.

    Elsewhere (macOS development, or a kernel that refused the subreaper) this is
    best effort: the leader is reaped as soon as it exits and the numeric group id
    is signalled until it is empty, so a reused id or a process that left the
    group cannot be ruled out.
    """

    def __init__(self, proc, preexisting=frozenset()):
        self.proc, self.pgid = proc, proc.pid
        self.linux = child_subreaper()
        self.preexisting = preexisting
        self.status = None

    @staticmethod
    def children_before():
        if not child_subreaper():
            return frozenset()
        me = os.getpid()
        return frozenset(pid for pid, (_, ppid, _) in proc_table().items() if ppid == me)

    def exited(self):
        """True once the leader exited. On Linux the leader stays unreaped."""
        if not self.linux:
            return self.proc.poll() is not None
        if self.status is None:
            info = os.waitid(os.P_PID, self.pgid, os.WEXITED | os.WNOHANG | os.WNOWAIT)
            if info is not None and info.si_pid:
                self.status = info.si_status if info.si_code == os.CLD_EXITED else -info.si_status
        return self.status is not None

    def returncode(self):
        return self.status if self.linux else self.proc.returncode

    def _owned(self):
        table, me = proc_table(), os.getpid()
        children = {}
        for pid, (_, ppid, _) in table.items():
            children.setdefault(ppid, []).append(pid)
        owned, todo = {}, [p for p in children.get(me, []) if p not in self.preexisting]
        while todo:
            pid = todo.pop()
            owned[pid] = table[pid]
            todo.extend(children.get(pid, []))
        return owned

    def _scan_live(self):
        """One consistent scan: (any owned process alive, owned zombie direct children).

        /proc is read entry by entry, so a process that forks and exits during the
        read could hide its new child. The scan only counts as proof of an empty
        tree if the namespace's last allocated PID did not move across it (no
        process was created meanwhile); otherwise it is repeated. If that counter
        is unreadable, two consecutive empty scans are required instead.
        """
        me = os.getpid()
        empty_before = False
        for _ in range(50):
            before = last_pid()
            owned = self._owned()
            after = last_pid()
            alive = any(state not in "ZX" for state, _, _ in owned.values())
            zombies = [pid for pid, (state, ppid, _) in owned.items()
                       if state in "ZX" and ppid == me and pid != self.pgid]
            if alive:
                return True, zombies
            if before is not None and before == after:
                return False, zombies
            if before is None and empty_before:
                return False, zombies
            empty_before = True
        return True, []  # never quiet enough to prove it: treat as alive

    def live(self):
        """Whether any owned process other than a zombie is left; reaps owned zombies."""
        if not self.linux:
            self.proc.poll()  # a zombie leader would keep the group alive
            try:
                os.killpg(self.pgid, 0)
            except ProcessLookupError:
                return False
            except PermissionError:
                return True
            return True
        alive, zombies = self._scan_live()
        for pid in zombies:  # reaped only after the decision, never the leader
            with contextlib.suppress(ChildProcessError):
                os.waitpid(pid, os.WNOHANG)
        return alive

    def signal(self, sig):
        if not self.linux:
            with contextlib.suppress(ProcessLookupError):
                os.killpg(self.pgid, sig)
            return
        # Safe: the leader is unreaped, so this group id is still this run's.
        with contextlib.suppress(ProcessLookupError):
            os.killpg(self.pgid, sig)
        me = os.getpid()
        for pid, (state, ppid, pgrp) in self._owned().items():
            if ppid == me and pgrp != self.pgid and state not in "ZX":
                with contextlib.suppress(ProcessLookupError):
                    os.kill(pid, sig)  # an unreaped direct child: its PID is ours

    def settle(self, deadline, resignal=None):
        while self.live():
            if time.monotonic() >= deadline:
                return False
            if resignal is not None and self.linux:
                # A process can become a direct child (and so signallable) only once
                # its parent has died, which may happen during this very phase. Off
                # Linux the group signal already reached every process it can.
                self.signal(resignal)
            time.sleep(0.05)
        return True

    def stop(self, graces, deadline):
        """SIGINT (dbt cancels its queries) -> SIGTERM -> SIGKILL until nothing owned is
        alive, whether or not the leader already exited. True once drained."""
        for sig, grace in zip((signal.SIGINT, signal.SIGTERM), graces):
            if not self.live():
                return True
            self.signal(sig)
            if self.settle(min(time.monotonic() + grace, deadline - KILL_SETTLE)):
                return True
        self.signal(signal.SIGKILL)
        return self.settle(min(time.monotonic() + KILL_SETTLE, deadline), resignal=signal.SIGKILL)

    def finish(self, keep_leader=False):
        """Reap owned zombies, and the leader unless `keep_leader`; never blocks.

        An unverified run keeps its leader unreaped, so its group id stays pinned
        for the retry that must still clean it up.
        """
        if not keep_leader:
            self.proc.poll()
        if self.linux:
            self.live()


def last_pid():
    try:
        return int(Path("/proc/sys/kernel/ns_last_pid").read_text())
    except (OSError, ValueError):
        return None


_inflight = {}
_inflight_lock = threading.Lock()


def bounded(deadline, function, *args, key=None):
    """Run `function` in a daemon thread; give up at `deadline` (monotonic).

    libpq timeouts are relative and per step (connect_timeout per address, a peer
    that acknowledges TCP but never answers a query is not bounded at all), so the
    absolute deadline is enforced here. A call that overruns is abandoned, with its
    connection, in its thread. Returns (finished, value); re-raises its error.

    With a `key`, at most one call per key is ever outstanding: while an abandoned
    call for the key is still blocked, a new request waits for it (up to its own
    deadline) instead of starting another, so a silent peer cannot pile up threads
    and connections across retries. The old call's result is never reused.
    """
    if key is not None:
        with _inflight_lock:
            previous = _inflight.get(key)
        if previous is not None and previous.is_alive():
            previous.join(max(0.0, deadline - time.monotonic()))
            if previous.is_alive():
                return False, None
    box = {}

    def run():
        try:
            box["value"] = function(*args)
        except BaseException as error:  # noqa: BLE001 - handed to the caller
            box["error"] = error
        finally:
            if key is not None:
                with _inflight_lock:
                    if _inflight.get(key) is threading.current_thread():
                        del _inflight[key]

    thread = threading.Thread(target=run, daemon=True)
    if key is not None:
        with _inflight_lock:
            _inflight[key] = thread
    thread.start()
    thread.join(max(0.0, deadline - time.monotonic()))
    if thread.is_alive():
        return False, None
    if "error" in box:
        raise box["error"]
    return True, box["value"]


BACKENDS = """from pg_stat_activity where application_name=%s and datname=current_database()
    and usename=current_user and pid<>pg_backend_pid()"""


def short_connection(config, deadline, application, search_path="pg_catalog"):
    remaining = deadline - time.monotonic()
    query_ms = int(min(3.0, max(0.5, remaining / 3)) * 1000)
    return psycopg2.connect(
        **config,
        connect_timeout=max(2, int(min(5, remaining / 3))),
        application_name=application,
        options=f"-c search_path={search_path} -c lock_timeout={query_ms}ms -c statement_timeout={query_ms}",
        keepalives=1,
        keepalives_idle=1,
        keepalives_interval=1,
        keepalives_count=1,
        tcp_user_timeout=query_ms,
    ), query_ms / 1000


def _reap(config, application, deadline):
    conn, query = short_connection(config, deadline, "health-dbt-reaper")
    try:
        conn.autocommit = True
        action = "pg_cancel_backend"
        with conn.cursor() as cur:
            while True:
                cur.execute(f"select pid, {action}(pid) {BACKENDS}", (application,))
                if not cur.fetchall():
                    return 0
                # Leave room for the final count, which is itself bounded by statement_timeout.
                if time.monotonic() >= deadline - query - 0.2:
                    cur.execute(f"select count(*) {BACKENDS}", (application,))
                    return cur.fetchone()[0]
                action = "pg_terminate_backend"
                time.sleep(0.2)
    finally:
        with contextlib.suppress(Exception):
            conn.close()


def reap_backends(config, application, deadline):
    """Cancel, then terminate, this run's backends until `deadline` (monotonic).

    Returns how many remain, or None if that is unknown (no connection, an error,
    or no answer by the deadline).
    """
    if deadline - time.monotonic() < 3:  # libpq's shortest connect_timeout plus one query
        return None
    try:
        finished, remaining = bounded(deadline, _reap, config, application, deadline, key=("reap", application))
    except Exception:
        return None
    return remaining if finished else None


def _write_status(config, schema, deadline, category):
    conn, _ = short_connection(config, deadline, "health-dbt-worker", f"pg_catalog,{schema}")
    try:
        # Autocommit: if the reply is lost, no open transaction is left holding the
        # hdbt_state row lock that publication needs.
        conn.autocommit = True
        with conn.cursor() as cur:
            cur.execute(
                "update hdbt_state set heartbeat_at=now(),last_status=%s where singleton and shadow_enabled",
                (category,),
            )
    finally:
        with contextlib.suppress(Exception):
            conn.close()


def write_status_by(config, schema, deadline, category):
    """Best-effort status write on its own short connection, abandoned at `deadline`."""
    if deadline - time.monotonic() < STATUS_MIN:
        return False
    try:
        # One status write at a time: a blocked one is waited for, never duplicated.
        return bounded(deadline, _write_status, config, schema, deadline, category, key=("status",))[0]
    except Exception:
        return False


# The run whose cleanup could not be verified, as (tree, config, application). No
# new dbt build starts until a retry verifies it gone: its processes keep their
# pinned group, its backends keep their tag, and the next build must not inherit
# them as "preexisting".
unverified = None


def cleanup(tree, config, application, graces, budget):
    """Drain the owned tree, then always reap this run's backends, within one deadline.

    Raises WorkerError(SURVIVED) unless both are verified clean: a signalling error
    counts as unverified, as does a reaper that cannot tell. The error carries the
    deadline (for the status write) and the diagnostic fields, and the run is kept
    in `unverified` for the next attempt.
    """
    global unverified
    deadline = time.monotonic() + budget
    clean, signalling = False, None
    try:
        clean = tree.stop(graces, deadline - REAPER_RESERVE - STATUS_RESERVE)
    except Exception as error:
        signalling = type(error).__name__
    finally:
        remaining = reap_backends(config, application, deadline - STATUS_RESERVE)
        if not clean or remaining != 0:
            unverified = (tree, config, application)
            detail = {"processes_drained": clean, "backends_left": remaining}
            if signalling:
                detail["signalling_error"] = signalling
            raise survived(deadline, detail)
        if unverified is not None and unverified[0] is tree:
            unverified = None


def signal_deadline():
    """The absolute shutdown deadline once a stop was requested, else None."""
    if stop_requested_at is None:
        return None
    try:
        budget = shutdown_deadline_seconds()
    except WorkerError:
        budget = SHUTDOWN_DEADLINE_MAX
    return stop_requested_at + budget


def status_deadline(deadline):
    """A status-write deadline never extends past the shutdown deadline of a stop;
    once that has passed, the write is skipped."""
    limit = signal_deadline()
    return deadline if limit is None else min(deadline, limit)


def survived(deadline, detail):
    error = WorkerError(SURVIVED)
    error.deadline, error.detail = status_deadline(deadline), detail
    return error


def finish_tree(tree, keep_leader):
    """tree.finish(), where any failure counts as unverified cleanup."""
    global unverified
    try:
        tree.finish(keep_leader=keep_leader)
    except Exception as error:
        unverified = unverified or (tree, None, None)
        raise survived(time.monotonic() + STATUS_RESERVE,
                       {"processes_drained": False, "finalization_error": type(error).__name__}) from None


def clear_unverified(graces, budget):
    """Retry the cleanup of an unverified run; raise SURVIVED while it stays unverified."""
    global unverified
    if unverified is None:
        return
    tree, config, application = unverified
    if config is None:  # only finalization failed: the processes must still be shown gone
        try:
            drained = tree.stop(graces, time.monotonic() + budget - STATUS_RESERVE)
        except Exception as error:
            raise survived(time.monotonic() + STATUS_RESERVE,
                           {"processes_drained": False, "signalling_error": type(error).__name__}) from None
        if not drained:
            raise survived(time.monotonic() + STATUS_RESERVE, {"processes_drained": False})
    else:
        cleanup(tree, config, application, graces, budget)
    finish_tree(tree, keep_leader=False)
    unverified = None


class Debounce:
    """Turn a burst of dirty-date notifications into one run.

    `mark` is the newest dirty generation while the tenant is in steady state
    (published, nothing backfilling) and None otherwise. A run starts once the
    mark has been quiet for `quiet` seconds, or `cap` seconds after the first
    pending observation, whichever comes first. quiet=0 disables the delay.

    A pending batch waits once: after its run starts, retries (a stale
    publication, a failed build) go straight through until a run publishes
    (`published()`) or the queue drains. While waiting, `wake` is the seconds
    until the window can end, so the caller need not sleep a full poll.
    """

    def __init__(self, quiet, cap):
        self.quiet, self.cap = quiet, max(cap, quiet)
        self.first = self.last = self.seen = None
        self.bypass = False
        self.wake = None

    def ready(self, mark, now):
        if self.quiet <= 0 or mark is None:
            self.first, self.bypass = None, False
            return True
        if self.bypass:
            return True
        if self.first is None:
            self.first = self.last = now
            self.seen = mark
        elif mark != self.seen:
            self.seen, self.last = mark, now
        if now - self.last >= self.quiet or now - self.first >= self.cap:
            self.first, self.bypass = None, True
            return True
        self.wake = max(0.1, min(self.quiet - (now - self.last), self.cap - (now - self.first)))
        return False

    def published(self):
        self.bypass = False


def idle_poll_seconds():
    return float(setting("HEALTH_DBT_IDLE_POLL_SECONDS", "5", r"[1-9][0-9]{0,2}"))


def next_delay(result, failures, debounce, idle):
    if failures:
        return min(300, 5 * 2**failures)
    if result == "building":
        # Bootstrap or a replay backlog remains: go straight to the next poll. The
        # loop still checks the stop flag between polls and between builds.
        return 0
    if result == "stale":
        # The source moved while a batch was building; retry soon (a bootstrap is
        # usually waiting), not after a full idle interval.
        return min(1.0, idle)
    if result == "debouncing" and debounce is not None and debounce.wake:
        return min(idle, debounce.wake)
    return idle


def debounce_from_environment():
    pattern = r"[0-9]{1,3}(\.[0-9])?"
    quiet = float(setting("HEALTH_DBT_DEBOUNCE_QUIET_SECONDS", "5", pattern))
    cap = float(setting("HEALTH_DBT_DEBOUNCE_MAX_SECONDS", "30", pattern))
    return Debounce(quiet, cap)


# Work limits. Steady state (dirty dates from sync) keeps the small batch so a
# sync reaches the dashboard quickly. A bootstrap (first enrollment, FORMULA
# change) has nothing waiting on it but its own completion, so it takes larger
# batches; the size adapts downwards (see BootstrapPlanner).
DEFAULT_BOOTSTRAP_BATCH = 64
DEFAULT_BOOTSTRAP_REPLAY = 256
# Decision replay of a receipt backlog: builds repeat inside one poll until this
# many seconds have passed (see DecisionReplay). Dirty aggregate dates are checked
# before every replay build, so they wait at most one build, not one budget.
DEFAULT_REPLAY_BUDGET = 30
# More dirty dates than this at once (an import, a dedup, a fresh enrollment of a
# just-imported profile) is a flood: its batches take the bootstrap size. A normal
# sync dirties a few dates and keeps the steady batch.
DEFAULT_DIRTY_FLOOD = 64
DEFAULT_BOOTSTRAP_FLOOR = 4
DEFAULT_THREADS = 1
BUILD_DEADLINE_SECONDS = 1800
# dbt error texts of a statement that was too big for its limits. Lock timeouts,
# connection loss, permission and SQL errors are deliberately absent: they are
# not a sign that the batch is too large.
SIZE_FAILURE = re.compile(
    r"canceling statement due to statement timeout|out of memory|could not resize shared memory segment"
    r"|no space left on device|temporary file size exceeds|temp_file_limit",
    re.IGNORECASE,
)


def bounded_int(name, default, low, high, category="configuration"):
    raw = os.getenv(name)
    if raw is None or raw == "":
        return default
    if not re.fullmatch(r"[0-9]{1,4}", raw) or not low <= int(raw) <= high:
        raise WorkerError(category)
    return int(raw)


class Limits:
    """Per-poll limits. `steady` is the dirty-date batch; `bootstrap` (adaptive, see
    BootstrapPlanner) applies to an inventory backfill without dirty dates and to a
    dirty flood (more than `dirty_flood` dirty dates). Replay builds take between
    `replay` and `bootstrap_replay` receipts, by backlog depth (see DecisionReplay),
    and repeat within one poll for at most `replay_budget` seconds."""

    def __init__(self, steady, replay, bootstrap, bootstrap_replay, floor, stale_shrink, threads,
                 replay_budget=DEFAULT_REPLAY_BUDGET, dirty_flood=DEFAULT_DIRTY_FLOOD):
        self.steady, self.replay = steady, replay
        self.bootstrap, self.bootstrap_replay = bootstrap, bootstrap_replay
        self.floor, self.stale_shrink, self.threads = floor, stale_shrink, threads
        self.replay_budget, self.dirty_flood = replay_budget, dirty_flood


def limits_from_environment():
    steady = bounded_int("HEALTH_DBT_BATCH_DAYS", 16, 1, 366, "batch_size")
    bootstrap = bounded_int("HEALTH_DBT_BOOTSTRAP_BATCH_DAYS", DEFAULT_BOOTSTRAP_BATCH, 1, 366)
    replay = bounded_int("HEALTH_DBT_REPLAY_BATCH", 16, 1, 366)
    # Receipts, not dates: a replay build is bounded by the replay budget, not by a year.
    bootstrap_replay = bounded_int("HEALTH_DBT_BOOTSTRAP_REPLAY_BATCH", DEFAULT_BOOTSTRAP_REPLAY, 1, 4096)
    floor = bounded_int("HEALTH_DBT_BOOTSTRAP_MIN_BATCH_DAYS", min(DEFAULT_BOOTSTRAP_FLOOR, bootstrap), 1, 366)
    if floor > bootstrap:
        raise WorkerError("configuration")
    return Limits(
        # The largest replay build is never below the steady one (a rehearsal that sets
        # HEALTH_DBT_BOOTSTRAP_REPLAY_BATCH=1 keeps the steady replay cap, as before).
        steady, replay, bootstrap, max(replay, bootstrap_replay), floor,
        bounded_int("HEALTH_DBT_BOOTSTRAP_STALE_SHRINK", 2, 1, 20),
        dbt_threads(),
        bounded_int("HEALTH_DBT_REPLAY_BUDGET_SECONDS", DEFAULT_REPLAY_BUDGET, 1, 600),
        bounded_int("HEALTH_DBT_DIRTY_FLOOD_DAYS", DEFAULT_DIRTY_FLOOD, 1, 9999),
    )


def dbt_threads():
    return bounded_int("HEALTH_DBT_THREADS", DEFAULT_THREADS, 1, 8)


class BootstrapPlanner:
    """The adaptive bootstrap batch size.

    It only ever shrinks, in halving steps bounded below by `limits.floor`:
    after `stale_shrink` consecutive stale publications (the source moved under a
    build, and a stale attempt discards the whole batch), and after one confirmed
    size failure (a dbt statement timeout, out of memory or a build deadline whose
    cleanup was verified, or a statement timeout or resource error of the batch-sized
    capture or publication SQL on the control connection). Any published batch,
    bootstrap or dirty, ends the stale streak. It resets when
    the inventory queue is empty. Configuration, authorization, integrity and
    unverified-cleanup failures never reach it.
    """

    def __init__(self, limits):
        self.limits = limits
        self.size = limits.bootstrap
        self.stale = 0

    def reset(self):
        self.size, self.stale = self.limits.bootstrap, 0

    def published(self):
        self.stale = 0

    def stale_attempt(self):
        self.stale += 1
        if self.stale >= self.limits.stale_shrink:
            self.stale = 0
            self.shrink("stale")

    def size_failure(self, reason):
        self.stale = 0
        self.shrink(reason)

    def shrink(self, reason):
        smaller = max(self.limits.floor, self.size // 2)
        if smaller < self.size:
            print(json.dumps({"event": "bootstrap_batch_shrunk", "from": self.size, "to": smaller,
                              "reason": reason}), flush=True)
            self.size = smaller


def size_failure_reason(results_path):
    """'statement_timeout' (or another size category) when dbt's own results show
    that a statement exceeded a size limit, else None. Unreadable results: None."""
    try:
        results = json.loads(Path(results_path).read_text())["results"]
    except (OSError, ValueError, KeyError, TypeError):
        return None
    for result in results:
        if result.get("status") in ("error", "fail"):
            match = SIZE_FAILURE.search(str(result.get("message") or ""))
            if match:
                return "statement_timeout" if "timeout" in match.group(0).lower() else "resources"
    return None


# SQLSTATEs of a statement that ran out of a resource: insufficient_resources,
# disk_full (also a shared-memory segment that cannot grow) and out_of_memory.
# configuration_limit_exceeded (53400) counts only for temp_file_limit. Lock
# timeouts (55P03), a cancel on shutdown (57014 "user request"), connection loss
# and every other error are not a sign that the batch is too large.
RESOURCE_SQLSTATES = frozenset({"53000", "53100", "53200"})


def database_size_failure(error):
    """The size category of a failed batch-sized statement on the control
    connection, or None. Only confirmed resource errors count, never while
    the worker is stopping (its own cancel looks like a timeout)."""
    if STOP.is_set() or not isinstance(error, psycopg2.Error):
        return None
    code = getattr(error, "pgcode", None) or ""
    message = str(getattr(error, "pgerror", None) or error)
    if code == "57014":
        return "statement_timeout" if "statement timeout" in message.lower() else None
    if code in RESOURCE_SQLSTATES or (code == "53400" and SIZE_FAILURE.search(message)):
        return "resources"
    return None


def steady_dirty_mark(cur):
    cur.execute(
        """select s.shadow_enabled and s.initialized and s.formula_id=%s and s.ready
            and not exists(select from hdbt_backfill), (select max(generation) from hdbt_dirty)
        from hdbt_state s where s.singleton""",
        (FORMULA,),
    )
    row = cur.fetchone()
    return row[1] if row and row[0] else None


def configuration():
    schema = os.environ["HEALTH_DBT_TENANT_SCHEMA"]
    tenant = uuid.UUID(os.environ["HEALTH_DBT_TENANT_ID"])
    if (
        not re.fullmatch(r"[a-z][a-z0-9_]{0,62}", schema)
        or schema.startswith("pg_")
        or schema in ("public", "information_schema", "health_registry")
    ):
        raise WorkerError("configuration")
    path = Path(os.environ["HEALTH_DBT_TENANT_DSN_FILE"])
    if not path.is_absolute() or not path.is_file() or path.stat().st_size > 8192:
        raise WorkerError("secret_file")
    if stat.S_IMODE(path.stat().st_mode) & 0o222 and not (os.statvfs(path).f_flag & os.ST_RDONLY):
        raise WorkerError("writable_secret")
    config = parse_dsn(path.read_text().strip())
    allowed = {"host", "port", "user", "dbname", "password", "sslmode", "sslrootcert", "sslcert", "sslkey"}
    if (
        set(config) - allowed
        or not all(config.get(k) for k in ("host", "user", "dbname", "password"))
        or config["user"] != "health_t_" + tenant.hex
    ):
        raise WorkerError("credential_scope")
    if config.get("sslmode") == "verify-full" and "sslrootcert" not in config:
        # pgx uses the system roots by default; libpq otherwise expects a
        # per-user root.crt. Pin the same trust bundle for capture and dbt.
        roots = ssl.get_default_verify_paths().cafile
        if not roots:
            raise WorkerError("system_ca_unavailable")
        config["sslrootcert"] = roots
    config["port"] = int(config.get("port", "5432"))
    batch = bounded_int("HEALTH_DBT_BATCH_DAYS", 16, 1, 366, "batch_size")
    return schema, str(tenant), config, batch


def authorize(cur, schema, tenant):
    cur.execute(
        """select exists(select from pg_roles r join pg_namespace n on r.oid=n.nspowner
        join pg_class m on m.relnamespace=n.oid and m.relowner=r.oid and m.relname='__tenant_identity'
        where n.nspname=%s and m.relkind='r' and r.rolname=current_user and session_user=current_user
        and r.rolcanlogin and not (r.rolsuper or r.rolcreatedb or r.rolcreaterole or r.rolbypassrls or r.rolreplication)
        and not has_database_privilege(current_database(),'CREATE')
        and not exists(select from pg_auth_members where member=r.oid)
        and not exists(select from pg_class protected where protected.relnamespace=n.oid
            and (starts_with(protected.relname,'hdbt_') or protected.relname in
                 ('__tenant_identity','metric_points','health_records','daily_scores','hourly_metrics','settings'))
            and protected.relkind in ('r','v','m','p','f')
            and (protected.relowner<>r.oid or protected.relkind<>'r' or exists
                (select from aclexplode(coalesce(protected.relacl,acldefault('r',r.oid))) grant_entry
                 where grant_entry.grantee<>r.oid)))
        and not exists(select from aclexplode(coalesce(n.nspacl,acldefault('n',r.oid))) a where a.grantee<>r.oid)
        and not exists(select from pg_namespace peer join pg_class marker on marker.relnamespace=peer.oid
            where marker.relname='__tenant_identity' and peer.oid<>n.oid and has_schema_privilege(peer.oid,'USAGE')))""",
        (schema,),
    )
    if not cur.fetchone()[0]:
        raise WorkerError("tenant_acl")
    cur.execute(f'set search_path to pg_catalog,"{schema}"')
    cur.execute(
        "select count(*)=1 and bool_and(singleton and tenant_id=%s::uuid and schema_contract_version=%s and schema_contract_checksum=%s) from __tenant_identity",
        (tenant, SCHEMA_VERSION, SCHEMA_CHECKSUM),
    )
    if not cur.fetchone()[0]:
        raise WorkerError("tenant_identity")


def watermark(cur, lock=False):
    stmt = "select value::jsonb from settings where key=%s" + (" for share" if lock else "")
    cur.execute(stmt, (JOURNAL,))
    row = cur.fetchone()
    if row is None:
        return None
    state = row[0]
    number = state.get("generation") if isinstance(state, dict) else None
    if (
        not isinstance(state, dict)
        or state.get("version") != 1
        or type(number) is not int
        or not 0 <= number < 2**64
    ):
        raise WorkerError("journal_format")
    return number


def initialize(cur):
    # Raw source and legacy-only dates both participate. This inventory is made
    # once per enrollment or formula change; normal syncs read only the dirty queue.
    cur.execute(
        """delete from hdbt_backfill;
        insert into hdbt_backfill
        with recursive point_days(day) as (
            (select substring(date,1,10) from metric_points order by 1 limit 1)
            union all select following.day from point_days p cross join lateral
                (select substring(date,1,10) as day from metric_points
                 where substring(date,1,10)>p.day order by 1 limit 1) following
        ), hour_days(day) as (
            (select substring(hour,1,10) from hourly_metrics order by 1 limit 1)
            union all select following.day from hour_days h cross join lateral
                (select substring(hour,1,10) as day from hourly_metrics
                 where substring(hour,1,10)>h.day order by 1 limit 1) following
        )
        select day from point_days union select day from hour_days union select date from daily_scores
          union select date from hdbt_daily_metrics union select date from hdbt_daily_withdrawals;
        update hdbt_state set initialized=true,ready=false,formula_id=%s,source_generation=null,
            bootstrap_cursor='',bootstrap_end=coalesce((select max(date) from hdbt_backfill),''),
            last_status='bootstrap',heartbeat_at=clock_timestamp()""",
        (FORMULA,),
    )


def date_window(days, radius):
    return sorted(
        {
            date.fromordinal(n).isoformat()
            for day in days
            for n in range(
                max(date.min.toordinal(), day.toordinal() - radius),
                min(date.max.toordinal(), day.toordinal() + radius) + 1,
            )
        }
    )


def capture(cur, batch, attempt, bootstrap_batch=None, flood=None):
    cur.execute("set transaction isolation level repeatable read")
    generation = watermark(cur)
    cur.execute("""select shadow_enabled,initialized,formula_id,enrollment_epoch,ready,source_generation
                   from hdbt_state where singleton""")
    enabled, initialized, formula, epoch, ready, checkpoint = cur.fetchone()
    if not enabled:
        return "disabled"
    if generation is None:
        return "waiting_journal"
    if checkpoint is not None and generation < checkpoint:
        raise WorkerError("journal_regressed")
    if not initialized or formula != FORMULA:
        initialize(cur)
    # Dirty dates always win and keep the steady batch: a sync must not wait behind a
    # large bootstrap batch. The bootstrap size applies to a poll that has the
    # inventory backfill and no dirty date, and to a dirty flood: more than `flood`
    # dirty dates at once (an import or a dedup). A flood changes only the batch
    # size, never which dates are taken or in which order; a sync that lands in a
    # flood waits behind it either way and is reached sooner with larger batches.
    # A flood stays under the planner even after it has shrunk to the steady batch or
    # below, so a flood batch that keeps hitting a size limit keeps shrinking to the
    # floor instead of retrying the same dates.
    depth_limit = (flood or 0) + 1
    cur.execute("select exists(select from hdbt_backfill), (select count(*) from"
                " (select 1 from hdbt_dirty limit %s) d)", (depth_limit,))
    backfill_pending, dirty_depth = cur.fetchone()
    dirty_pending = dirty_depth > 0
    flooded = flood is not None and dirty_depth > flood
    CYCLE["backfill_pending"] = backfill_pending
    CYCLE["dirty_flood"] = flooded
    limit = batch
    if bootstrap_batch is not None and (
            (backfill_pending and not dirty_pending) or flooded):
        limit = bootstrap_batch
        CYCLE["bootstrap_limit"] = True
    CYCLE["batch_limit"] = limit
    cur.execute(
        """select date from (
            (select date,0 as priority from hdbt_dirty order by date limit %s) union all
            (select date,1 as priority from hdbt_backfill order by date limit %s)
        ) pending group by date order by min(priority),date limit %s""",
        (limit, limit, limit),
    )
    core = [r[0] for r in cur.fetchall()]
    if not core:
        if ready and generation == checkpoint:
            cur.execute(
                "update hdbt_state set last_status='idle',heartbeat_at=now() where singleton and heartbeat_at<now()-interval '1 minute'"
            )
            return "idle"
        return generation, epoch, []
    # Cycle log only: which queue the batch came from (bootstrap = inventory backfill).
    cur.execute("select exists(select from hdbt_backfill where date=any(%s)), exists(select from hdbt_dirty where date=any(%s))",
                (core, core))
    from_backfill, from_dirty = cur.fetchone()
    CYCLE["kind"] = "+".join(k for k, on in (("bootstrap", from_backfill), ("dirty_aggregate", from_dirty)) if on) or "aggregate"
    try:
        days = [date.fromisoformat(d) for d in core]
    except ValueError:
        raise WorkerError("unsupported_calendar_date") from None
    neighborhood = date_window(days, 2)
    halo = date_window(days, 4)
    cur.execute(
        """insert into hdbt_work_lease values(true,%s::uuid)
        on conflict(singleton) do update set attempt=excluded.attempt""",
        (attempt,),
    )
    cur.execute("truncate " + WORK)
    cur.execute("insert into hdbt_i_publish select unnest(%s::text[])", (core,))
    cur.execute(
        """insert into hdbt_i_calendar
        select date from hdbt_i_publish union select distinct substring(date,1,10) from metric_points
            where substring(date,1,10)=any(%s) union select date from daily_scores where date=any(%s)
            union select distinct substring(hour,1,10) from hourly_metrics where substring(hour,1,10)=any(%s)
            union select date from hdbt_daily_metrics where date=any(%s)""",
        (neighborhood, neighborhood, neighborhood, neighborhood),
    )
    cur.execute(
        f"""insert into hdbt_i_points select {POINTS} from metric_points
        where substring(date,1,10)=any(%s) and (metric_name in {STEPS} or substring(date,1,10) in
            (select date from hdbt_i_calendar))""",
        (halo,),
    )
    cur.execute(f"""insert into hdbt_w_points select * from hdbt_step_inputs
            where substring(date,1,10) in (select date from hdbt_i_calendar except select date from hdbt_backfill);
        insert into hdbt_w_points select * from hdbt_i_points where substring(date,1,10) not in
            (select date from hdbt_i_calendar);
        insert into hdbt_i_records select id,content_type from health_records where id in
            (select health_record_id from hdbt_i_points union select health_record_id from hdbt_w_points);
        insert into hdbt_i_repairs select point_date,source from hdbt_step_repairs
            where substring(point_date,1,10) in (select date from hdbt_i_calendar);
        insert into hdbt_i_daily_withdrawals select date,metric_name from hdbt_daily_withdrawals
            where date in (select date from hdbt_i_calendar);
        insert into hdbt_w_daily select * from hdbt_daily_metrics
            where date in (select date from hdbt_i_calendar except select date from hdbt_backfill);
        insert into hdbt_w_daily select {DAILY} from daily_scores where date in (select date from hdbt_i_calendar)
            on conflict do nothing;
        insert into hdbt_w_step select * from hdbt_step_state
            where substring(hour,1,10) in (select date from hdbt_i_calendar except select date from hdbt_backfill);
        insert into hdbt_w_step select hour,source,avg_val,min_val,max_val,sample_count,false,null
            from hourly_metrics where metric_name='step_count' and substring(hour,1,10) in
                (select date from hdbt_i_calendar except
                    (select date from hdbt_daily_metrics except select date from hdbt_backfill))
            on conflict do nothing;""")
    return generation, epoch, core


def tenant_id(config):
    # configuration() pins the login to health_t_<tenant uuid hex>.
    return config["user"].removeprefix("health_t_")


DIRECTORY_FLAGS = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | getattr(os, "O_CLOEXEC", 0)


def close_quietly(fd):
    try:
        os.close(fd)
    except OSError:
        pass


def open_private_root(root):
    """Open the cache root by walking it without following symlinks.

    Every ancestor must be owned by root or the worker and not writable by
    others unless sticky; the root itself must be the worker's own directory
    with no group/other write access. Afterwards only descriptor-relative
    operations are used, so nobody else can swap a path component. Any
    OSError returns None and closes every descriptor acquired so far.
    """
    path = Path(root)
    if not path.is_absolute() or any(part in (".", "..") for part in path.parts[1:]):
        return None
    euid = os.geteuid()
    fd = None
    try:
        fd = os.open("/", DIRECTORY_FLAGS)
        for name in path.parts[1:]:
            info = os.fstat(fd)
            if info.st_uid not in (0, euid) or (info.st_mode & 0o022 and not info.st_mode & stat.S_ISVTX):
                return None
            parent, fd = fd, None
            try:
                fd = os.open(name, DIRECTORY_FLAGS, dir_fd=parent)
            finally:
                close_quietly(parent)
        info = os.fstat(fd)
        if info.st_uid != euid or info.st_mode & 0o022:
            return None
        root_fd, fd = fd, None
        return root_fd
    except OSError:
        return None
    finally:
        if fd is not None:
            close_quietly(fd)


class ParseCache:
    """One tenant's saved dbt partial-parse state for one dbt target.

    HEALTH_DBT_PARSE_CACHE_DIR is optional and must be a private per-worker
    directory, such as the container's own tmpfs. The cache only saves parse
    time: dbt discards the saved state and parses in full when its version, the
    --vars, profile connection settings, dbt_project.yml or any project file
    checksum differ. Any doubt about the directory disables the cache; it
    never fails a poll.
    """

    def __init__(self, directory_fd, name):
        self.fd = directory_fd
        self.name = name

    @classmethod
    def open(cls, tenant, target):
        root = os.getenv("HEALTH_DBT_PARSE_CACHE_DIR", "")
        if not root or not re.fullmatch(r"[0-9a-f]{32}", tenant):
            return None
        root_fd = open_private_root(root)
        if root_fd is None:
            return None
        fd = None
        try:
            try:
                os.mkdir(tenant, 0o700, dir_fd=root_fd)
            except FileExistsError:
                pass
            fd = os.open(tenant, DIRECTORY_FLAGS, dir_fd=root_fd)
            info = os.fstat(fd)
            if info.st_uid != os.geteuid() or stat.S_IMODE(info.st_mode) & 0o077:
                return None
            cache, fd = cls(fd, f"{target}.msgpack"), None
            return cache
        except OSError:
            return None
        finally:
            close_quietly(root_fd)
            if fd is not None:
                close_quietly(fd)

    def close(self):
        close_quietly(self.fd)

    def restore(self, target_dir):
        # Each invocation keeps its own target directory, so run_results.json
        # is never shared; only a private copy of the saved state is seeded.
        try:
            source = os.open(self.name, os.O_RDONLY | os.O_NOFOLLOW, dir_fd=self.fd)
            with os.fdopen(source, "rb") as handle:
                data = handle.read()
            target_dir.mkdir(exist_ok=True)
            (target_dir / "partial_parse.msgpack").write_bytes(data)
        except OSError:
            return

    def save(self, target_dir):
        # Best effort throughout: a cache problem never fails a published run.
        staged = f".{self.name}.{uuid.uuid4().hex}"
        try:
            data = (target_dir / "partial_parse.msgpack").read_bytes()
            out = os.open(staged, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=self.fd)
            with os.fdopen(out, "wb") as handle:
                handle.write(data)
            os.replace(staged, self.name, src_dir_fd=self.fd, dst_dir_fd=self.fd)
        except OSError:
            try:
                os.unlink(staged, dir_fd=self.fd)
            except OSError:
                pass


def dbt_profile(config, schema):
    return dict(
        config,
        type="postgres",
        schema=schema,
        threads=dbt_threads(),
        # Empty: PGOPTIONS carries both (see dbt_session_options).
        search_path="",
        application_name="",
        password="{{ env_var('DBT_ENV_SECRET_TENANT_PASSWORD') }}",
    )


def build(config, schema, dates, attempt, target="aggregates"):
    decisions = target == "decisions"
    *graces, budget = shutdown_graces()  # a bad setting must fail before dbt starts
    clear_unverified(graces, stop_budget(budget))  # never start dbt while an earlier run may survive
    if STOP.is_set():
        raise WorkerError("build_interrupted")
    # Only run-invariant values go into --vars: dbt discards its partial-parse
    # state whenever they change. Per-run dates and the lease attempt travel in
    # the environment and are read by the macros only while executing.
    variables = dict(
        tenant_aggregate_worker=True,
        hdbt_decision_worker=decisions,
        semantic_source_schema=schema,
        verified_step_withdrawals=True,
    )
    if decisions:
        variables["insight_policy_rev"] = insight_policy_rev()
    if target == "native_catalog":
        from native_catalog_vars import native_catalog_vars
        variables = native_catalog_vars(schema)
        selectors = ["metric_read_v1"]
    elif decisions:
        selectors = DECISION_MODELS
    else:
        selectors = ["+daily_metrics"]
    profile = dbt_profile(config, schema)
    cache = ParseCache.open(tenant_id(config), target)
    # The descriptor's cleanup is registered before anything else can fail.
    with (
        contextlib.closing(cache) if cache else contextlib.nullcontext(),
        tempfile.TemporaryDirectory(prefix="health-dbt-") as temp,
    ):
        path = Path(temp)
        (path / "profiles.yml").write_text(
            json.dumps({"health_dbt_metrics_pilot": {"target": "tenant", "outputs": {"tenant": profile}}})
        )
        env = {k: os.environ[k] for k in ("PATH", "LD_LIBRARY_PATH", "LANG", "TMPDIR") if k in os.environ}
        application = RUN_APPLICATION + str(uuid.UUID(attempt))
        env.update(
            PGOPTIONS=dbt_session_options(schema, application),
            HOME=temp,
            DBT_SEND_ANONYMOUS_USAGE_STATS="false",
            DBT_ENV_SECRET_TENANT_PASSWORD=config["password"],
            HEALTH_DBT_RUN_AFFECTED_DATES=json.dumps(dates),
            HEALTH_DBT_RUN_ATTEMPT=str(uuid.UUID(attempt)),
        )
        if cache:
            cache.restore(path / "target")
            parse = "warm" if (path / "target" / "partial_parse.msgpack").exists() else "cold"
        else:
            parse = "disabled"
        build_started = time.monotonic()
        preexisting = OwnedTree.children_before()
        if STOP.is_set():
            raise WorkerError("build_interrupted")  # nothing started, nothing to clean
        proc = subprocess.Popen(
            [
                "dbt",
                "run" if target == "native_catalog" else "build",
                "--profiles-dir",
                temp,
                "--project-dir",
                str(PROJECT),
                "--target-path",
                str(path / "target"),
                "--log-path",
                str(path / "logs"),
                "--select",
                *selectors,
                "--vars",
                json.dumps(variables),
            ],
            env=env,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            start_new_session=True,
        )
        tree = OwnedTree(proc, preexisting)
        accepted = False
        try:
            deadline = time.monotonic() + BUILD_DEADLINE_SECONDS
            while not tree.exited():
                if STOP.wait(0.25):
                    raise WorkerError("build_interrupted")
                if time.monotonic() >= deadline:
                    error = WorkerError("build_interrupted")
                    error.size_failure = "build_deadline"  # honoured only once cleanup is verified
                    raise error
            if tree.returncode():
                error = WorkerError("dbt_build")
                error.size_failure = size_failure_reason(path / "target" / "run_results.json")
                raise error
            # Even a successful leader may leave a child holding the tenant credential.
            # The receipt is accepted only once the whole tree has drained.
            if not tree.settle(time.monotonic() + DRAIN_SETTLE):
                raise WorkerError("dbt_build")
            accepted = True
        finally:
            pending = None
            try:
                if not accepted:
                    # Interrupted, failed, or a lingering child: drain the tree, then
                    # always attempt the database cleanup (a killed client does not stop
                    # a backend that is mid-query). An unverified cleanup replaces the
                    # in-flight category with SURVIVED; nothing is published on this path.
                    cleanup(tree, config, application, graces, stop_budget(budget))
            except WorkerError as error:
                pending = error
                raise
            finally:
                try:
                    # An unverified run keeps its leader (and so its group id) pinned.
                    finish_tree(tree, keep_leader=unverified is not None and unverified[0] is tree)
                except WorkerError as error:
                    if pending is None:
                        raise
                    # Keep the cleanup's category and deadline; add what finalization saw.
                    pending.detail.update(error.detail, processes_drained=False)
        results = json.loads((path / "target/run_results.json").read_text())["results"]
        models = {r["unique_id"].split(".")[-1] for r in results if r["status"] == "success"}
        if target == "native_catalog":
            valid = models == {"metric_read_v1"}
        elif decisions:
            valid = models == set(DECISION_MODELS)
        else:
            valid = models == {"hourly_metrics", "daily_metrics", "step_hour_state", "retained_metric_points"}
            valid = valid and any(r["status"] == "pass" for r in results)
        if not valid:
            raise WorkerError("dbt_receipt")
        cycle_note_build(target, time.monotonic() - build_started, parse)
        if cache:
            cache.save(path / "target")


def publish(cur, generation, epoch, dates):
    if watermark(cur, lock=True) != generation:
        return "stale"
    cur.execute(
        """select shadow_enabled and initialized and formula_id=%s and enrollment_epoch=%s
        from hdbt_state where singleton for update""",
        (FORMULA, epoch),
    )
    if not cur.fetchone()[0]:
        return "stale"
    if dates:
        cur.execute(
            """select exists(select date from hdbt_i_calendar except select date from hdbt_w_daily)"""
        )
        if cur.fetchone()[0]:
            raise WorkerError("incomplete_batch")
        for target, source, key in (
            ("hdbt_hourly_metrics", "hdbt_w_hourly", "substring(hour,1,10)"),
            ("hdbt_daily_metrics", "hdbt_w_daily", "date"),
            ("hdbt_step_state", "hdbt_w_step", "substring(hour,1,10)"),
        ):
            cur.execute(f"""delete from {target} where {key} in (select date from hdbt_i_calendar);
                insert into {target} select * from {source} where {key} in (select date from hdbt_i_calendar)""")
        cur.execute(
            f"""delete from hdbt_step_inputs where substring(date,1,10) in (select date from hdbt_i_calendar);
            insert into hdbt_step_inputs select * from hdbt_i_points where metric_name in {STEPS}
                and substring(date,1,10) in (select date from hdbt_i_calendar);
            delete from hdbt_step_repairs where generation<=%s and substring(point_date,1,10) in (select date from hdbt_i_publish);
            delete from hdbt_dirty where generation<=%s and date in (select date from hdbt_i_publish);
            delete from hdbt_daily_withdrawals where generation<=%s and date in (select date from hdbt_i_publish);
            delete from hdbt_backfill where date in (select date from hdbt_i_publish)""",
            (generation, generation, generation),
        )
    cur.execute("""select not exists(select from hdbt_dirty) and not exists(select from hdbt_backfill)""")
    ready = cur.fetchone()[0]
    cur.execute(
        """update hdbt_state set ready=%s, source_generation=case when %s then %s else source_generation end,
        bootstrap_cursor=greatest(bootstrap_cursor,%s),published_at=clock_timestamp(),heartbeat_at=clock_timestamp(),
        last_status=case when %s then 'published' else 'building' end where singleton""",
        (ready, ready, generation, max(dates, default=""), ready),
    )
    return "published" if ready else "building"


# Outcomes of replay_decisions() that publish nothing. DecisionReplay maps them to
# no worker status (the poll keeps its aggregate status), but tells them apart: only
# a drained queue returns the replay cap to its configured maximum.
REPLAY_DRAINED = "drained"          # no eligible receipt is queued for this worker
REPLAY_STOPPED = "stopped"          # the stop arrived after dbt, before publication
REPLAY_INVALIDATED = "invalidated"  # not enrolled, or the enrollment epoch changed before publication
REPLAY_QUIET = (REPLAY_DRAINED, REPLAY_STOPPED, REPLAY_INVALIDATED)


def deferred_receipts(cur, rev):
    """Queued insight_day receipts of another policy revision: neither computed nor
    blocked here, they wait for a worker of their own revision."""
    cur.execute(f"""select count(*) from hdbt_decision_queue q join hdbt_decision_inputs j using(metric,decision_key,input_hash)
        where q.blocked_reason is null and q.metric='insight_day'
          and (j.metric,j.formula_version) in ({SUPPORTED_PAIRS_SQL})
          and j.inputs->>'policy_rev' is distinct from %s""", (rev,))
    return cur.fetchone()[0]


def replay_decisions(conn, config, schema, batch):
    """One replay build of at most `batch` receipts. Returns "published" (the eligible
    queue is empty after publication), "building" (more is queued), or one of
    REPLAY_QUIET when nothing was published."""
    # Decisions are immutable receipts. A late sync can append a new revision of
    # an old date after the aggregate watermark has already been acknowledged.
    # Select missing identities independently so every revision can be replayed.
    attempt = str(uuid.uuid4())
    CYCLE.setdefault("receipts", 0)
    deferred = None
    with conn, conn.cursor() as cur:
        cur.execute("select enrollment_epoch from hdbt_state where singleton and shadow_enabled")
        state = cur.fetchone()
        if not state:
            return REPLAY_INVALIDATED
        epoch = state[0]
        # A queued receipt of a formula version this release does not compute
        # is blocked at once (it must not occupy the batch), and one blocked
        # earlier whose pair is supported now is queued again.
        cur.execute(f"""update hdbt_decision_queue q set blocked_reason='{UNSUPPORTED_FORMULA}'
            from hdbt_decision_inputs j
            where (j.metric,j.decision_key,j.input_hash)=(q.metric,q.decision_key,q.input_hash)
              and q.blocked_reason is null and (j.metric,j.formula_version) not in ({SUPPORTED_PAIRS_SQL})""")
        unsupported = max(cur.rowcount, 0)
        cur.execute(f"""update hdbt_decision_queue q set blocked_reason=null
            from hdbt_decision_inputs j
            where (j.metric,j.decision_key,j.input_hash)=(q.metric,q.decision_key,q.input_hash)
              and q.blocked_reason='{UNSUPPORTED_FORMULA}' and (j.metric,j.formula_version) in ({SUPPORTED_PAIRS_SQL})""")
        requeued = max(cur.rowcount, 0)
        # An insight_day receipt of another policy revision is neither computed
        # nor blocked: it stays queued for a worker of its own revision (a
        # backend-first rollout writes the new revision before the workers
        # follow), and is not selected here, so it cannot starve the batch.
        # The batch is taken per (metric, formula_version) group before the
        # LIMIT, round-robin over the groups, oldest receipt first within a
        # group and between group heads: one deep group cannot starve another,
        # even with fewer slots than groups (a group that keeps receiving new
        # receipts loses to an older head of another group on the next pass),
        # and a deferred receipt never occupies a slot.
        cur.execute(f"""select k.metric,k.decision_key,k.input_hash
            from (values {SUPPORTED_PAIRS_SQL}) g(metric,version)
            cross join lateral (
                select q.metric,q.decision_key,q.input_hash,j.captured_at,
                       row_number() over (order by j.captured_at,q.decision_key,q.input_hash) rn
                from hdbt_decision_queue q join hdbt_decision_inputs j using(metric,decision_key,input_hash)
                where q.metric=g.metric and j.formula_version=g.version and q.blocked_reason is null
                  and not (q.metric='insight_day' and j.inputs->>'policy_rev' is distinct from %s)
                order by j.captured_at,q.decision_key,q.input_hash limit %s) k
            order by k.rn,k.captured_at,g.metric,g.version,k.decision_key,k.input_hash limit %s""",
            (insight_policy_rev(), batch, batch))
        keys = cur.fetchall()
        if keys:
            cur.execute("""insert into hdbt_work_lease values(true,%s::uuid)
                on conflict(singleton) do update set attempt=excluded.attempt""", (attempt,))
            cur.execute("truncate hdbt_i_decisions")
            cur.executemany("insert into hdbt_i_decisions(metric,decision_key,input_hash) values(%s,%s,%s)", keys)
        else:
            # Nothing to build, but receipts of another revision may still wait.
            deferred = deferred_receipts(cur, insight_policy_rev())
    # Counted once the transaction has committed (a rollback undoes the marks).
    replay_note(blocked={UNSUPPORTED_FORMULA: unsupported} if unsupported else {}, requeued=requeued,
                deferred=deferred)
    if not keys:
        return REPLAY_DRAINED
    replay_started = time.monotonic()
    CYCLE["replay_builds"] = CYCLE.get("replay_builds", 0) + 1
    CYCLE["receipts"] = CYCLE.get("receipts", 0) + len(keys)
    # The kind names each kind of work once; replay_builds carries the count.
    if CYCLE.get("kind", "none") == "none":
        CYCLE["kind"] = "decision_replay"
    elif "decision_replay" not in CYCLE["kind"].split("+"):
        CYCLE["kind"] += "+decision_replay"
    build(config, schema, [], attempt, target="decisions")
    if STOP.is_set():
        return REPLAY_STOPPED
    with conn, conn.cursor() as cur:
        cur.execute("""select enrollment_epoch=%s and shadow_enabled from hdbt_state
                       where singleton for update""", (epoch,))
        if not cur.fetchone()[0]:
            return REPLAY_INVALIDATED
        # Each receipt is classified separately. Unknown staged identities make
        # the entire selected batch suspect; never publish an unexplained row.
        # The final select only counts the outcome per reason for the cycle line
        # (null = matched, published below); the update runs exactly once either way.
        cur.execute("""with staged as (
                {STAGED}
            ), unexpected as (
                select 1 from staged s where not exists (select from hdbt_i_decisions i
                  where (i.metric,i.decision_key,i.input_hash)=(s.metric,s.decision_key,s.input_hash))
            ), classified as (
                select i.metric,i.decision_key,i.input_hash,
                  case when exists(select from unexpected) then 'unexpected_stage'
                    when count(s.metric)=0 then 'missing_stage'
                    when count(s.metric)<>1 then 'duplicate_stage'
                    when bool_or(s.formula_version<>j.formula_version or
                      (i.metric<>'insight_day' and
                       (case when i.metric='energy_bank' then s.result - 'Trace' else s.result end)
                         is distinct from j.result)) then 'decision_parity'
                    when bool_or(i.metric='insight_day' and ({INTEGRITY}) is not null)
                      then min(case when i.metric='insight_day' then ({INTEGRITY}) end)
                    when bool_or(r.metric is not null and
                      (r.formula_version<>s.formula_version or r.result is distinct from s.result))
                      then 'result_conflict'
                    else null end reason
                from hdbt_i_decisions i join hdbt_decision_inputs j using(metric,decision_key,input_hash)
                left join staged s using(metric,decision_key,input_hash)
                left join hdbt_decision_results r using(metric,decision_key,input_hash)
                group by i.metric,i.decision_key,i.input_hash
            ), marked as (
              update hdbt_decision_queue q set blocked_reason=c.reason from classified c
              where (q.metric,q.decision_key,q.input_hash)=(c.metric,c.decision_key,c.input_hash)
                and c.reason is not null returning 1
            ) select reason,count(*) from classified group by reason""".replace("{STAGED}", STAGED_SQL).replace("{INTEGRITY}", INSIGHT_INTEGRITY_ALL))
        outcomes = dict(cur.fetchall())
        cur.execute("""insert into hdbt_decision_results(metric,decision_key,input_hash,formula_version,result)
            select s.metric,s.decision_key,s.input_hash,s.formula_version,s.result from (
              {STAGED}
            ) s join hdbt_decision_queue q using(metric,decision_key,input_hash)
              join hdbt_i_decisions i using(metric,decision_key,input_hash)
            where q.blocked_reason is null on conflict do nothing""".replace("{STAGED}", STAGED_SQL))
        cur.execute("""delete from hdbt_decision_queue q using hdbt_i_decisions i
            where (q.metric,q.decision_key,q.input_hash)=(i.metric,i.decision_key,i.input_hash)
              and q.blocked_reason is null""")
        # Receipts of another policy revision wait for their own worker; they
        # are not this worker's unfinished work.
        rev = insight_policy_rev()
        cur.execute(f"""select exists(select from hdbt_decision_queue q
            join hdbt_decision_inputs j using(metric,decision_key,input_hash)
            where q.blocked_reason is null and (j.metric,j.formula_version) in ({SUPPORTED_PAIRS_SQL})
            and not (q.metric='insight_day' and j.inputs->>'policy_rev' is distinct from %s))""", (rev,))
        pending = cur.fetchone()[0]
        deferred = deferred_receipts(cur, rev)
        CYCLE["decision_seconds"] = round(CYCLE.get("decision_seconds", 0.0) + time.monotonic() - replay_started, 3)
    replay_note(published=outcomes.pop(None, 0), blocked=outcomes, deferred=deferred)
    return "building" if pending else "published"


def replay_note(published=0, blocked=None, requeued=0, deferred=None):
    """Replay outcomes for the cycle line, counts only: matched and published receipts,
    blocked ones per reason, unsupported ones queued again, and the receipts deferred
    for another insight policy revision (a snapshot: the latest count, not a sum)."""
    CYCLE["replay_published"] = CYCLE.get("replay_published", 0) + published
    total = dict(CYCLE.get("replay_blocked") or {})
    for reason, count in (blocked or {}).items():
        total[reason] = total.get(reason, 0) + count
    CYCLE["replay_blocked"] = total
    CYCLE["replay_requeued"] = CYCLE.get("replay_requeued", 0) + requeued
    if deferred is not None:
        CYCLE["replay_deferred"] = deferred


class DecisionReplay:
    """Decision replay for one poll, with its own limits (never the aggregate batch).

    Each replay build takes between `limits.replay` and the current ceiling (at most
    `limits.bootstrap_replay`) receipts, by the depth of the receipt backlog. While no
    aggregate work waits, builds repeat within the poll until the backlog drains, the
    time budget `limits.replay_budget` is spent (the next build is not started if the
    last one would not fit in what is left, checked again right before every build, after
    its probe), or a dirty date or an inventory backfill appears: they are checked before
    every build, so aggregates wait at most one replay build. While aggregates wait, one
    build of the steady size runs per poll. The first build of a poll always runs.

    The ceiling only shrinks, by halving the failed size down to the steady size, after
    a confirmed size failure of a build above the steady size (dbt's own results name
    a statement timeout or a resource limit, or the build deadline passed, in both cases
    with verified cleanup; or a batch-sized statement on the control connection ran out
    of a resource). Lock timeouts, a stop, connection loss, configuration, authorization,
    integrity and unverified cleanup never shrink it. It returns to the configured
    maximum only when the backlog drains (a publication that leaves nothing eligible, or
    an empty eligible queue); a stop or an enrollment change before publication ends the
    poll's replay and keeps it. Any failure waits 10 s before the next replay;
    aggregation keeps its own schedule.
    """

    def __init__(self):
        self.retry_after = 0.0
        self.ceiling = None

    def run(self, conn, config, schema, steady, limits=None):
        """Replay for this poll. Without limits: one build of `steady` receipts. Returns
        the worker status of the replay: "building", "published", "decision_retry",
        "stopped" (a stop during the probe, before any build) or None (nothing published:
        the poll keeps its own status)."""
        if time.monotonic() < self.retry_after:
            return None
        if limits is None:
            return self.status(self.build(conn, config, schema, steady, steady))
        if self.ceiling is None:
            self.ceiling = limits.bootstrap_replay
        deadline = time.monotonic() + limits.replay_budget
        status, builds, last = None, 0, 0.0
        CYCLE["replay_stop"] = ""
        while True:
            probe = replay_probe(conn, self.ceiling)
            if STOP.is_set():
                CYCLE["replay_stop"] = "stopped"
                return "stopped" if builds == 0 else status  # no replay transaction after a stop
            dirty, backfill, backlog = probe if probe else (True, False, 0)
            if builds and (dirty or backfill):
                CYCLE["replay_stop"] = "aggregates"  # the next poll builds them first
                return status
            # Checked after the probe, right before the build: a slow probe counts too.
            if builds and time.monotonic() + last > deadline:
                CYCLE["replay_stop"] = "budget"
                return status
            # Waiting aggregate work (dirty dates or the inventory backfill) gets one
            # steady build, so the aggregates are not held up by a large one.
            cap = steady if dirty or backfill else max(steady, min(self.ceiling, backlog))
            started = time.monotonic()
            outcome = self.build(conn, config, schema, cap, steady)
            last = time.monotonic() - started
            builds += 1
            if outcome in ("published", REPLAY_DRAINED):
                CYCLE["replay_stop"] = "drained"
                self.ceiling = limits.bootstrap_replay  # the backlog drained: back to the configured maximum
                return self.status(outcome)
            if outcome != "building":
                # A stop or an enrollment change before publication, a failure, or an
                # unknown outcome: the poll's replay ends and the ceiling stays.
                CYCLE["replay_stop"] = outcome or "unknown"
                return self.status(outcome)
            status = outcome
            if dirty or backfill:
                CYCLE["replay_stop"] = "aggregates"
                return status
            if STOP.is_set():
                CYCLE["replay_stop"] = "stopped"
                return status
            if time.monotonic() + last > deadline:
                CYCLE["replay_stop"] = "budget"
                return status

    @staticmethod
    def status(outcome):
        """The worker status of one replay outcome: none when nothing was published."""
        return None if outcome in REPLAY_QUIET else outcome

    def build(self, conn, config, schema, cap, steady):
        CYCLE["replay_limit"] = max(CYCLE.get("replay_limit") or 0, cap)
        try:
            return replay_decisions(conn, config, schema, cap)
        except Exception as error:
            if STOP.is_set() or (isinstance(error, WorkerError) and str(error) == SURVIVED):
                raise
            # replay_decisions' own `with conn` blocks have rolled back by now.
            reason = getattr(error, "size_failure", None) or database_size_failure(error)
            if reason and cap > steady and self.ceiling is not None:
                smaller = max(steady, cap // 2)
                if smaller < self.ceiling:
                    print(json.dumps({"event": "replay_cap_shrunk", "from": cap, "to": smaller,
                                      "reason": reason}), flush=True)
                    self.ceiling = smaller
            # The decision cooldown never delays the aggregate loop.
            self.retry_after = time.monotonic() + 10
            return "decision_retry"


def replay_probe(conn, ceiling):
    """(dirty dates pending, backfill pending, receipt backlog up to ceiling+1), read
    before every replay build. A database error here returns None, which means "one
    steady build": replay reports its own errors. A cancel on shutdown propagates."""
    try:
        with conn, conn.cursor() as cur:
            cur.execute("""select exists(select from hdbt_dirty), exists(select from hdbt_backfill),
                (select count(*) from (select 1 from hdbt_decision_queue where blocked_reason is null
                 limit %s) q)""", (ceiling + 1,))
            return cur.fetchone()
    except psycopg2.Error:
        if STOP.is_set():
            raise  # the shutdown cancel, not a probe failure: start no replay
        return None


class ControlConnection:
    """The daemon's control connection, kept open across polls.

    Opening a session per poll cost an authentication and a backend fork every idle
    poll (about 12 a minute per tenant at the 5 s default). The session is reused
    only after a poll that finished without an error, and only after DISCARD ALL has
    reset it: the tenant advisory lock is released between polls (as a closed session
    did), and session settings such as search_path return to their connect-time
    values, so every poll starts from the same state as a fresh session. A poll that
    raised discards the session; the next one connects again. Before reuse a
    round trip checks that the idle session is still alive, so a session the server
    dropped while idle costs a reconnect, not a failed poll.
    """

    def __init__(self):
        self.conn = None
        self.config = None

    @staticmethod
    def idle(conn):
        return not conn.closed and conn.info.transaction_status == psycopg2.extensions.TRANSACTION_STATUS_IDLE

    def open(self, config):
        conn = self.conn
        if conn is not None:
            try:
                # configuration() rereads the DSN file every poll: a changed one gets a new session.
                if config != self.config or not self.idle(conn):
                    raise psycopg2.InterfaceError("control connection not reusable")
                with conn.cursor() as cur:
                    cur.execute("select 1")
                conn.rollback()
                return conn
            except psycopg2.Error:
                self.discard()
        self.conn = psycopg2.connect(
            **config,
            connect_timeout=5,
            application_name="health-dbt-worker",
            options="-c search_path=pg_catalog -c lock_timeout=5s -c statement_timeout=10min",
            # A peer that vanished while the session sat idle must not hold the worker:
            # keepalives notice it between polls, and tcp_user_timeout bounds a write
            # (the liveness check, DISCARD ALL, any statement) that is never acknowledged,
            # instead of the kernel's retransmission limit of about 15 minutes. It does
            # not limit a long statement: the server's kernel acknowledges the request.
            keepalives=1,
            keepalives_idle=30,
            keepalives_interval=10,
            keepalives_count=3,
            tcp_user_timeout=30000,
        )
        self.config = dict(config)
        return self.conn

    def release(self):
        """Reset the session for the next poll, or discard it if that fails."""
        conn = self.conn
        if conn is None:
            return
        try:
            if not self.idle(conn):
                raise psycopg2.InterfaceError("control connection not reusable")
            conn.autocommit = True
            try:
                with conn.cursor() as cur:
                    # Releases the advisory lock, drops session settings and plans.
                    cur.execute("discard all")
            finally:
                conn.autocommit = False
        except psycopg2.Error:
            self.discard()

    def discard(self):
        conn, self.conn, self.config = self.conn, None, None
        if conn is not None:
            with contextlib.suppress(Exception):
                conn.close()


def once(schema, tenant, config, batch, decisions, install_native_catalog=False, debounce=None, planner=None,
         control=None):
    """One poll. `control` keeps the daemon's connection between polls; without it the
    poll opens its own and closes it at the end."""
    global active_connection
    authorized = False
    cycle_reset()
    # A confirmed resource failure of a batch-sized statement on the control connection
    # (capture staging or publication), classified after its transaction rolled back.
    size_reason = None

    def sized_by_planner():
        # capture() records the bootstrap limit before it runs any batch-sized statement,
        # so a capture that fails afterwards still counts as a bootstrap-sized attempt.
        # Only such an attempt can shrink the planner.
        return planner is not None and bool(CYCLE.get("bootstrap_limit"))

    def replay():
        # Replay has its own limits (the aggregate batch only applies without limits).
        if planner is None:
            return decisions.run(conn, config, schema, batch)
        return decisions.run(conn, config, schema, planner.limits.replay, planner.limits)

    if STOP.is_set():
        return "stopped"  # a stop during the wait between polls opens no session
    keep = control is not None
    control = control if keep else ControlConnection()
    conn = control.open(config)
    active_connection = conn
    failed = False
    try:
        if STOP.is_set():
            return "stopped"
        with conn, conn.cursor() as cur:
            authorize(cur, schema, tenant)
            authorized = True
            cur.execute(
                "select pg_try_advisory_lock(hashtextextended('health.dbt.worker:'||%s,0))", (tenant,)
            )
            if not cur.fetchone()[0]:
                return "busy"
        if unverified is not None:
            # Under the tenant lock and before any capture: an earlier run that may
            # still hold the credential or a backend must be shown gone first.
            graces = shutdown_graces()
            clear_unverified(graces[:2], stop_budget(graces[2]))
            if STOP.is_set():
                return "stopped"  # the stop arrived while the old run drained: start nothing new
        if install_native_catalog:
            build(config, schema, [], str(uuid.uuid4()), target="native_catalog")
            return "catalog_installed"
        if debounce is not None:
            with conn, conn.cursor() as cur:
                mark = steady_dirty_mark(cur)
            if not debounce.ready(mark, time.monotonic()):
                return "debouncing"
        try:
            with conn, conn.cursor() as cur:
                attempt = str(uuid.uuid4())
                candidate = capture(cur, batch, attempt, planner.size if planner else None,
                                    planner.limits.dirty_flood if planner else None)
        except psycopg2.Error as error:
            size_reason = database_size_failure(error)  # `with conn` has rolled back
            raise
        if planner is not None and CYCLE.get("backfill_pending") is False and not CYCLE.get("dirty_flood"):
            planner.reset()  # inventory and flood drained: the next bootstrap starts from the configured size
        if isinstance(candidate, str):
            if candidate in ("idle", "waiting_journal"):
                decision_status = replay()
                return decision_status or candidate
            return candidate
        generation, epoch, dates = candidate
        if dates:
            CYCLE["dates"] = len(dates)
            build(config, schema, dates, attempt)
        if STOP.is_set():
            return "stopped"
        try:
            with conn, conn.cursor() as cur:
                result = publish(cur, generation, epoch, dates)
                if result == "stale":
                    CYCLE["stale"] = CYCLE.get("stale", 0) + 1
                    cur.execute(
                        "update hdbt_state set heartbeat_at=now(),last_status='stale' where singleton and shadow_enabled"
                    )
        except psycopg2.Error as error:
            size_reason = database_size_failure(error)  # `with conn` has rolled back
            raise
        if result != "stale" and debounce is not None:
            debounce.published()
        if planner is not None:
            if result != "stale":
                planner.published()  # any published batch, bootstrap or dirty, ends the stale streak
            elif sized_by_planner():
                planner.stale_attempt()  # only a bootstrap-sized attempt counts towards a shrink
        if result == "stale":
            # Receipts are independent of the aggregate watermark; a stale attempt
            # must not starve them. Their status never replaces "stale".
            replay()
        elif result in ("published", "building"):
            decision_status = replay()
            if result == "published" and decision_status:
                return decision_status
        return result
    except BaseException as error:
        failed = True
        if not isinstance(error, Exception):
            raise
        category = str(error) if isinstance(error, WorkerError) else "database_error"
        # A confirmed size failure of a bootstrap-sized batch: dbt's own results name it
        # (an unverified cleanup raises SURVIVED instead), or a batch-sized capture or
        # publication statement on the control connection ran out of a resource.
        reason = getattr(error, "size_failure", None) or size_reason
        if sized_by_planner() and reason and category != SURVIVED:
            planner.size_failure(reason)
        if category == SURVIVED:
            # The diagnostic goes out first: the status write is best effort. It uses its
            # own short connection in a thread abandoned at the shutdown deadline, so
            # neither a silent peer nor the control connection can hold the worker past it.
            print(json.dumps({"event": SURVIVED, **getattr(error, "detail", {})}), flush=True)
            if authorized:
                write_status_by(config, schema,
                                status_deadline(getattr(error, "deadline", time.monotonic() + STATUS_RESERVE)),
                                SURVIVED)
            raise
        if authorized and not STOP.is_set() and not conn.closed:
            try:
                with conn, conn.cursor() as cur:
                    cur.execute(
                        "update hdbt_state set heartbeat_at=now(),last_status=%s where singleton and shadow_enabled",
                        (category,),
                    )
            except psycopg2.Error:
                pass
        raise
    finally:
        if failed or not keep or STOP.is_set():
            # An error, a one-shot run or a stop never leaves a session behind (and a
            # stop never waits on a DISCARD ALL round trip).
            active_connection = None
            control.discard()
        else:
            try:
                control.release()  # still the active connection: a stop now cancels it
            finally:
                active_connection = None


stop_requested_at = None


def stop_budget(budget):
    """The cleanup budget: whole before a stop, then only what is left of the
    shutdown deadline counted from the signal."""
    if stop_requested_at is None:
        return budget
    return max(0.0, min(budget, stop_requested_at + budget - time.monotonic()))


def request_stop():
    global stop_requested_at
    if stop_requested_at is None:
        stop_requested_at = time.monotonic()
    STOP.set()


def stop_exit(code):
    """Every daemon stop goes through here: a quarantined run is retried once more,
    within what is left of the shutdown deadline, and an exit is clean only if it
    is verified gone."""
    if unverified is None:
        return code
    try:
        *graces, budget = shutdown_graces()
        clear_unverified(graces, stop_budget(budget))
    except Exception as error:
        detail = getattr(error, "detail", None) or {"processes_drained": False}
        print(json.dumps({"event": SURVIVED, **detail}), flush=True)
        print(json.dumps({"status": SURVIVED, "consecutive_failures": 1}), flush=True)
        return 1
    return code


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--once", action="store_true")
    parser.add_argument("--install-native-catalog", action="store_true",
                        help="install the tenant-owned catalog view and exit")
    args = parser.parse_args()
    if os.getenv("HEALTH_DBT_WORKER_ENABLED", "").lower() != "true":
        print('{"status":"disabled"}')
        return int(args.install_native_catalog)
    read_fd, write_fd = os.pipe()
    os.set_blocking(write_fd, False)
    signal.set_wakeup_fd(write_fd)
    signal.signal(signal.SIGTERM, lambda *_: request_stop())
    signal.signal(signal.SIGINT, lambda *_: request_stop())
    threading.Thread(target=cancel_on_shutdown, args=(read_fd,), daemon=True).start()
    child_subreaper()  # Linux: every dbt descendant stays the worker's until reaped
    decisions = DecisionReplay()
    try:
        # One-shot runs and the installer never wait for a quiet window.
        debounce = None if args.once or args.install_native_catalog else debounce_from_environment()
        idle = idle_poll_seconds()
        shutdown_graces()
        planner = BootstrapPlanner(limits_from_environment())
    except WorkerError as error:
        print(json.dumps({"status": str(error), "consecutive_failures": 1}), flush=True)
        return 1
    # One-shot runs keep the per-run connection; the daemon reuses its own.
    control = None if args.once or args.install_native_catalog else ControlConnection()
    try:
        return poll_loop(args, decisions, debounce, idle, planner, control)
    finally:
        if control is not None:
            control.discard()


def poll_loop(args, decisions, debounce, idle, planner, control):
    failures = 0
    while not STOP.is_set():
        try:
            result = once(*configuration(), decisions, install_native_catalog=args.install_native_catalog,
                          debounce=debounce, planner=planner, control=control)
            failures = 0
        except Exception as error:
            if STOP.is_set():
                if isinstance(error, WorkerError) and str(error) == SURVIVED:
                    # Unverified cleanup must not look like a clean stop.
                    print(json.dumps({"status": SURVIVED, "consecutive_failures": failures + 1}), flush=True)
                    return 1
                return stop_exit(int(args.install_native_catalog))
            result = str(error) if isinstance(error, WorkerError) else "worker_error"
            failures = min(failures + 1, 6)
        cycle = cycle_line(result, failures)
        if cycle:
            print(cycle, flush=True)
        CYCLE.clear()
        print(json.dumps({"status": result, "consecutive_failures": failures}), flush=True)
        if args.install_native_catalog:
            return int(result != "catalog_installed")
        if args.once:
            return int(bool(failures))
        STOP.wait(next_delay(result, failures, debounce, idle))
    return stop_exit(int(args.install_native_catalog))


if __name__ == "__main__":
    sys.exit(main())
