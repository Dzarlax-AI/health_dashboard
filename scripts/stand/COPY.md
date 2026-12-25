# copy_prod.sh: local copy of one production tenant schema

`scripts/stand/copy_prod.sh` copies one tenant schema (default `health`) from production
into a disposable local PostgreSQL cluster of the production major version (default 18, `COPY_PROD_PG_MAJOR`) for an offline test stand. It is read-only
on production and writes nothing to the server.

**The output contains personal health data.** Keep `--out` outside the repository (the
script refuses any path inside a git worktree), never commit it, and delete it when the
stand is done.

## Command

```bash
scripts/stand/copy_prod.sh --out "$HOME/stand/health-copy" --schema health --local-port 55440
```

Options:

| Flag | Default | Meaning |
|---|---|---|
| `--out <dir>` | required | Output directory. Must not exist as a cluster yet and must not be inside a git worktree. Keep the path under about 80 characters (Unix socket limit). |
| `--schema <name>` | `health` | Tenant schema. `health_registry`, `public` and system schemas are refused. |
| `--local-port <port>` | `55440` | Port of the local cluster. Socket dir is `--out`. |
| `--pg-user <role>` | `health_user` (or `$COPY_PROD_PG_USER`) | Production role used for `pg_dump` and the read-only counts. |
| `--dry-run` | off | Prints every command (including the exact `ssh` line), runs nothing, creates nothing. |

Required environment for a production copy: `COPY_PROD_SSH_HOST` (ssh host alias) and
`COPY_PROD_CONTAINER` (Postgres container name); neither has a default. Optional: `COPY_PROD_PG_BIN` (default
`/opt/homebrew/opt/postgresql@<major>/bin`).

## What it does

1. Read-only counts on prod for `metric_points`, `workouts`, `health_records`,
   `hourly_metrics`, `minute_metrics`, `daily_scores`, `derived_metrics`, `import_runs`
   (only tables that exist). Runs through `docker exec -e PGOPTIONS='-c default_transaction_read_only=on'`.
   It also checks the server is PostgreSQL 17 and the schema exists.
2. `pg_dump -Fc` of `health_registry` with `--schema-only` (no data, so no API keys or
   password hashes) and of the tenant schema. Streamed over ssh into `<out>/*.dump`.
   Nothing is written on the server, and `--clean` is never used.
3. Counts again. If they differ from step 1, the run stops: production changed while
   dumping, so the copy is not a consistent snapshot of the counts. Re-run in a quieter window.
4. Registry row for the schema, generated on the server as SQL with placeholder
   `api_key` and `password_hash` values (`stand-…`, not valid logins). Email is dropped.
5. Local cluster: `initdb` (trust auth, superuser `postgres`), then `pg_ctl start`
   on `--local-port`, socket dir `--out`.
6. `pg_restore --no-owner --no-privileges` of the registry structure, the registry row,
   and the tenant schema. No `--clean`.
7. Row counts for the same tables locally, compared with step 1. The script prints a
   table and exits 1 on any mismatch or extra table.

Files left in `--out`: `pg/` (cluster), `pg.log`, `health_registry.dump`,
`<schema>.dump`, `initdb.log`. The temporary `work/` directory is removed on success.

## Connecting and cleaning up

```bash
/opt/homebrew/opt/postgresql@18/bin/psql -h "<out>" -p 55440 -U postgres -d aistack
/opt/homebrew/opt/postgresql@18/bin/pg_ctl -D "<out>/pg" stop
rm -rf "<out>"        # after the stand is done
```

## Assumptions

- Production role: `health_user` (the role used in the README backup recipe). Override with `--pg-user`
  if `pg_dump -n health` fails with a permission error; the script does not escalate.
- `ssh "$COPY_PROD_SSH_HOST"` works non-interactively (`BatchMode=yes`) and `docker exec` is allowed for that user.
- Homebrew PostgreSQL 17 is installed at `/opt/homebrew/opt/postgresql@17`.

## Test-only mode

`COPY_PROD_REMOTE=local` runs the source side against a scratch cluster instead of ssh:
`COPY_PROD_LOCAL_SRC_SOCK` (socket dir) and `COPY_PROD_LOCAL_SRC_PORT` (default 55441).
This was used to verify the restore and count path without touching production. It is
not for production use.
