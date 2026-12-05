# Removing instant-equivalent metric_points duplicates

`cmd/dedup_instant` is a one-off operator tool for rows written before schema
contract v26. Apple Health `export.xml` renders every date with the UTC offset
in effect at export time. Two exports from different DST seasons therefore
stored one sample twice, for example `2021-03-16 19:06:32 +0100` and
`2021-03-16 20:06:32 +0200`. `metric_points` is unique on the text key, so both
copies were kept and SUM metrics count them twice. Since v26, new writes reuse
the stored rendering ([CALCULATION_UPDATES.md](CALCULATION_UPDATES.md)). This
tool collapses the copies that already exist.

## What counts as a duplicate

A group is every non-UTC rendering of one `(metric_name, COALESCE(source,''),
UTC instant)`. The instant is `metricInstantSQL`, the expression behind
`idx_points_metric_instant`. A group is collapsed only when it matches the v26
write-time identity: distinct texts, `quality='ok'`, a counted quantity, and
equal units, REAL quantity and measurement grain (XML archive sample, v2 hour
sum or legacy live). Every other group is reported and never touched:

- `conflict`: the quantity, units or grain differ at the same instant.
- `ineligible`: a flagged or zero row (other than a v2 hour-sum zero), or the
  same text under a NULL and an empty source.

Rows from different sources never collapse. UTC (`+0000`) renderings are outside
the scan, because aggregate contract 6 aliases them at read time and v26 keeps
them.

## Which row survives

The bytewise-first rendering survives (`ORDER BY date COLLATE "C"`), with one
exception: in a group that crosses the 2000-01-01 cutoff (see
`docs/CALCULATION_UPDATES.md`, "Earliest plausible date"), the rendering on or
after the cutoff survives, never a pre-cutoff one. Groups wholly on one side of
the cutoff are unaffected. This is
the row v26's resolver treats as "stored" and the row aggregate contract 6
already counts for steps:

- An XML import that resolved its staged rows before the run targets the
  surviving key, so the deleted text is not written again.
- Daily step totals do not move.
- The result is deterministic on every replay.

For the 2026-03-23 (+0100) and 2026-07-03 (+0200) exports this keeps the
March rendering. Summer samples therefore keep the export-time +0100 text, like
every other single-export row in the history. A "correct historical offset"
survivor was rejected: it would break the three properties above, and it would
not fix the many rows that only one export rendered.

If another copy has a fresher XML snapshot, the survivor takes that copy's
receipt, import run, origin, `source_snapshot_at` and `received_at`. A v26
promotion of the newer export would have refreshed the stored row the same way.
Source never changes, because it is part of the group key.

## Concurrency and repair

Before the first window, an `--apply` run takes the tenant's import exclusion
lock: the advisory key `hashtextextended('health/xml-import-dedup/' ||
current_schema(), 0)`, held on a dedicated session for the whole run. XML
import lease creation and staged-rendering resolution, the two import steps
that run outside the journal lock, take the same key per transaction. Both
sides only try the key and never wait:

- A run started while an import holds the key, or while a live import lease
  exists (`running`, heartbeat in the last 24 hours), refuses before it
  deletes anything.
- An import started while a run holds the key fails with "instant dedup is
  running for this tenant; retry the import after it finishes".

So an import can never resolve against a rendering the run then deletes.
Lock order is advisory key, then journal row. Promotion takes only the
journal row, as before, and nobody waits on the key, so there is no deadlock.

Each window is then one transaction, in this order:

1. Lock the cache-maintenance journal row. Live ingest, XML promotion, Auto
   Export removal, the quality sweep and cache maintenance all take this lock
   before they touch `metric_points`.
2. Re-check that no import lease is running (a lease that predates the run).
3. Delete the rows, refresh the survivor and write the optional backup.
4. Clear the hourly and minute cache cells that only deleted rows supported.
   Set a daily `calories`, `exercise_min`, `rhr_avg`, `spo2_avg`, `vo2_avg` or
   `resp_avg` value to NULL when its local day lost its last usable input. The
   aggregate writers upsert cells that still have points but never remove an
   emptied cell, and the daily writer keeps old values with COALESCE. The
   sleep block is retained the same way: every prior `sleep_*` field survives
   a rebuild whose `sleep_total` is NULL. When a deleted rendering was the
   last sleep input (any sleep metric and source) of its local day, all of
   that day's `sleep_*` columns are set to NULL. A day that still has sleep
   input keeps the normal retention until its rebuild. The dbt worker
   converges through the `hdbt_daily_withdrawals` rows recorded for the same
   deletes, which drop its prior sleep block for that date.
5. Repair step hours with `repairWithdrawnSteps`.
6. Record dirty dates with the same function as other source mutations
   (`recordCacheDirtyWithHRVRepairsTx`). It writes the journal generation,
   `hdbt_dirty` for an enrolled dbt worker, aggregate withdrawals, and HRV
   repair markers. Both local days are marked, the deleted rendering's and the
   survivor's, because an offset shift can cross midnight.

The running server picks up the dirty dates on its next Today pass (any sync)
or at startup. It rebuilds those dates, then repairs readiness and Energy from
the earliest dirty date minus 17 days through today. Each staged apply
therefore triggers a suffix repair through today. Keep the number of stages
small.

Windows are UTC days of the observation instant (`--from` and `--to` are
inclusive). A local day touches two UTC days, so add a day of margin when you
target a local date.

## Runbook

All commands take `DATABASE_URL` and `--schema` like other tenant CLIs. In
isolated mode the tool authenticates as the tenant role.

1. **Dry-run (read-only, no locks).** It reports per metric and per year:
   groups, rows to delete, deleted quantity, the raw SUM over the range before
   and after, sample days, and example groups that are kept.

   ```bash
   go run ./cmd/dedup_instant --schema health > dedup-dry.txt
   ```

2. **Backup.** `--apply` requires `--backup-table` (an explicit `--no-backup`
   is the only way around it). The backup is the history of the survivor
   choice: each deleted row keeps its original text rendering, receipt
   (`health_record_id`), import run, origin and snapshot, and
   `dedup_survivor_id` names the row that replaced it. Keep the table after the
   run; drop it only by a separate decision. The table is created as
   `LIKE metric_points` plus `dedup_role`, `dedup_survivor_id` and
   `deduped_at`. It receives every deleted row (`deleted`) and the previous
   state of every refreshed survivor (`survivor_before`), in the delete's
   transaction. Optionally also take a `pg_dump -t <schema>.metric_points`.

3. **Canary.** Apply to a recent range and verify it:

   ```bash
   go run ./cmd/dedup_instant --schema health --apply --from 2026-03-01 --to 2026-03-31 \
     --backup-table metric_points_instant_dedup_backup
   ```

   `--limit-days N` stops after N windows that contain duplicates and prints
   the `--from` value to resume with. Every window is idempotent, so rerunning
   after an interruption is safe.

4. **Verify.** Rerun the dry-run for the range; it should report 0 rows. Run
   the queries below. After the server's next pass, compare `daily_scores` for
   the sample days with the tool's "after" values. Those values are raw sums.
   The cache uses per-minute maxima and per-day source selection, so compare
   the direction and size, not exact equality.

5. **Remaining history.** Run one apply over the rest. Then let the server
   drain the journal: trigger a sync or restart it.

### Verification queries

```sql
-- Remaining collapsible groups (expect 0); same identity as the tool.
-- Run the tool's dry-run for exact numbers; this is a quick count:
SELECT metric_name, count(*) FROM (
  SELECT metric_name, coalesce(source,'') src, qty, units, count(*) n
    FROM metric_points
   WHERE substring(date,22,4) <> '0000'
   GROUP BY metric_name, coalesce(source,''), qty, units,
            (substring(date,1,19)::timestamp - (substring(date,21,3)||' hours')::interval
             - (substring(date,21,1)||substring(date,24,2)||' minutes')::interval)
  HAVING count(*) > 1) g GROUP BY 1;

-- Repair queue
SELECT value::jsonb->'dirty' FROM settings WHERE key='_cache_maintenance_v1';
SELECT count(*) FROM hdbt_dirty;           -- when the dbt worker is enrolled

-- Backup contents
SELECT dedup_role, metric_name, count(*) FROM metric_points_instant_dedup_backup GROUP BY 1,2;
```

## Rollback

The deleted rows are exact value duplicates of their survivors. Removing them
loses no observation, so rollback is normally not needed. To restore, run
these statements in one transaction and then mark the affected dates dirty
(for example with a `cmd/backfill` incremental run):

```sql
INSERT INTO metric_points (id, health_record_id, received_at, metric_name, units, date, qty,
                           source, origin, import_run_id, source_snapshot_at, quality)
SELECT id, health_record_id, received_at, metric_name, units, date, qty,
       source, origin, import_run_id, source_snapshot_at, quality
  FROM metric_points_instant_dedup_backup WHERE dedup_role='deleted'
ON CONFLICT DO NOTHING;
UPDATE metric_points m SET health_record_id=b.health_record_id, import_run_id=b.import_run_id,
       origin=b.origin, source_snapshot_at=b.source_snapshot_at, received_at=b.received_at
  FROM metric_points_instant_dedup_backup b
 WHERE b.dedup_role='survivor_before' AND m.id=b.id;
```

Restoring brings back the double counting.
