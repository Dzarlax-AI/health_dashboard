package storage

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// metricPointInstantIndex supports the rendering-independent identity of a
// stored observation. Apple Health export.xml renders every record with the
// UTC offset in effect at export time, so two exports from different DST
// seasons describe one sample as, for example, "2021-03-16 19:06:32 +0100"
// and "2021-03-16 20:06:32 +0200". The text key alone admits both.
const metricPointInstantIndex = "idx_points_metric_instant"

// metricInstantTemplate is an IMMUTABLE parse of the canonical
// "YYYY-MM-DD HH:MM:SS ±HHMM" rendering to its UTC wall time. text::timestamp
// and text::timestamptz are only STABLE (DateStyle/TimeZone), so the index uses
// make_timestamp/make_interval on validated substrings. Every cast is guarded by
// the regex and calendar check, and nested CASE fixes the evaluation order, so
// a malformed legacy date yields NULL instead of failing its INSERT. It agrees
// with dbt_metrics.StepInstantSQL (aggregate contract 6) for every rendering
// that macro accepts.
const metricInstantTemplate = `(CASE WHEN {d} ~ '^[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01]) ([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9] [+-]([01][0-9]|2[0-3])[0-5][0-9]$' AND substring({d},1,4) <> '0000' THEN ` +
	`CASE WHEN substring({d},9,2)::integer <= CASE substring({d},6,2) WHEN '02' THEN CASE WHEN substring({d},1,4)::integer % 400 = 0 OR (substring({d},1,4)::integer % 4 = 0 AND substring({d},1,4)::integer % 100 <> 0) THEN 29 ELSE 28 END WHEN '04' THEN 30 WHEN '06' THEN 30 WHEN '09' THEN 30 WHEN '11' THEN 30 ELSE 31 END THEN ` +
	`CASE substring({d},21,1) WHEN '-' THEN ` +
	`make_timestamp(substring({d},1,4)::integer, substring({d},6,2)::integer, substring({d},9,2)::integer, substring({d},12,2)::integer, substring({d},15,2)::integer, substring({d},18,2)::double precision) + make_interval(0, 0, 0, 0, substring({d},22,2)::integer, substring({d},24,2)::integer) ` +
	`ELSE make_timestamp(substring({d},1,4)::integer, substring({d},6,2)::integer, substring({d},9,2)::integer, substring({d},12,2)::integer, substring({d},15,2)::integer, substring({d},18,2)::double precision) - make_interval(0, 0, 0, 0, substring({d},22,2)::integer, substring({d},24,2)::integer) ` +
	`END END END)`

// metricInstantSQL returns the indexed instant expression for a date column.
// Callers must use this exact expression for PostgreSQL to match the index.
func metricInstantSQL(dateExpr string) string {
	return strings.ReplaceAll(metricInstantTemplate, "{d}", dateExpr)
}

// metricInstantIndexKey is the canonical catalog form of the index expression,
// as reported by pg_get_indexdef and normalized by canonicalCatalogExpression.
const metricInstantIndexKey = `case when date ~ '^[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01]) ([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9] [+-]([01][0-9]|2[0-3])[0-5][0-9]$' and substring(date,1,4) <> '0000' then case when substring(date,9,2)::integer <= case substring(date,6,2) when '02' then case when (substring(date,1,4)::integer % 400) = 0 or (substring(date,1,4)::integer % 4) = 0 and (substring(date,1,4)::integer % 100) <> 0 then 29 else 28 end when '04' then 30 when '06' then 30 when '09' then 30 when '11' then 30 else 31 end then case substring(date,21,1) when '-' then make_timestamp(substring(date,1,4)::integer,substring(date,6,2)::integer,substring(date,9,2)::integer,substring(date,12,2)::integer,substring(date,15,2)::integer,substring(date,18,2)::double precision) + make_interval(0,0,0,0,substring(date,22,2)::integer,substring(date,24,2)::integer) else make_timestamp(substring(date,1,4)::integer,substring(date,6,2)::integer,substring(date,9,2)::integer,substring(date,12,2)::integer,substring(date,15,2)::integer,substring(date,18,2)::double precision) - make_interval(0,0,0,0,substring(date,22,2)::integer,substring(date,24,2)::integer) end else null::timestamp without time zone end else null::timestamp without time zone end`

func metricInstantIndexMigration() indexMigration {
	return indexMigration{metricPointInstantIndex, `CREATE INDEX IF NOT EXISTS ` + metricPointInstantIndex +
		` ON metric_points (metric_name, ` + metricInstantSQL("date") + `)`}
}

// Write-time observation identity (schema contract v26).
//
// Two stored renderings describe one observation when aggregate contract 6
// would count them once: same stored metric key and source, same measurement
// grain, units and REAL quantity, and the same UTC instant. Contract 6 also
// aliases a UTC ("+0000") rendering to a local one at read time, deliberately
// retaining both rows so a later correction of either can end the alias; that
// case keeps its read-time semantics. Only two nonzero-offset renderings, the
// shape produced by re-exporting export.xml in another DST season, are merged
// on write. A different quantity or grain at the same instant stays a distinct
// row, exactly as contract 6 counts it.
//
// The stored rendering survives (no day key moves). An incoming point is
// rewritten to that text and then follows the unchanged exact-key precedence
// rules. When several equivalent rows already exist, the one contract 6
// counts (bytewise-first nonzero rendering) is used.

const importGrainContentTypes = `('apple-health-import','apple-health-import; catalog=1')`

// receiptGrainSQL classifies a receipt content type as aggregate contract 6
// does for rows that are not XML archive rows.
func receiptGrainSQL(contentType string) string {
	return `CASE WHEN ` + contentType + ` IN ` + importGrainContentTypes +
		` THEN 'archive_sample' WHEN ` + contentType + `='application/json; metrics-contract=2' THEN 'hour_sum' ELSE 'legacy_live' END`
}

// storedGrainSQL classifies a stored row. An XML row needs no receipt; any
// other row reads its receipt by primary key. It is evaluated only for rows
// that already match an instant probe, never as a join over health_records.
func storedGrainSQL(row string) string {
	return `CASE WHEN ` + row + `.origin='apple_health_xml' THEN 'archive_sample' ELSE COALESCE((SELECT ` +
		receiptGrainSQL("eqr.content_type") + ` FROM health_records eqr WHERE eqr.id=` + row + `.health_record_id),'legacy_live') END`
}

// equivalentMatchSQL is the contract 6 identity between a stored row eq and an
// incoming observation whose UTC instant is already computed. The instant
// equality and metric_name probe idx_points_metric_instant.
func equivalentMatchSQL(metric, source, date, units, qty, grain, instant string) string {
	return `eq.metric_name=` + metric + `
		   AND ` + metricInstantSQL("eq.date") + `=` + instant + `
		   AND ` + equivalentFilterSQL(source, date, units, qty, grain)
}

// equivalentFilterSQL is the part of the identity checked on rows that an
// instant probe already returned.
func equivalentFilterSQL(source, date, units, qty, grain string) string {
	return `COALESCE(eq.source,'')=COALESCE(` + source + `,'')
		   AND eq.date<>` + date + ` AND substring(eq.date,22,4)<>'0000'
		   -- A stored row before the plausible cutoff is never an equivalent
		   -- rendering: rewriting a valid point to its key would store nothing.
		   AND eq.date>='` + EarliestPlausibleHealthDate + `' COLLATE "C"
		   AND eq.units IS NOT DISTINCT FROM ` + units + `
		   AND eq.qty=(` + qty + `)::real AND eq.quality='ok'
		   AND (eq.qty>0 OR (eq.qty=0 AND ` + grain + `='hour_sum'))
		   AND ` + storedGrainSQL("eq") + `=` + grain
}

// earliestStoredDateSQL picks the rendering contract 6 counts among several
// equivalent rows (bytewise-first). array_agg instead of ORDER BY ... LIMIT 1
// or min(): neither may turn into a walk of the (metric_name, date, source)
// key in date order.
func earliestStoredDateSQL(filter string) string {
	if filter != "" {
		filter = ` FILTER (WHERE ` + filter + `)`
	}
	return `(array_agg(eq.date ORDER BY eq.date COLLATE "C")` + filter + `)[1]`
}

// exactKeyStoredSQL is true when the incoming text key is already stored; that
// key keeps the unchanged exact-key path and never reaches the instant lookup.
func exactKeyStoredSQL(metric, source, date string) string {
	return `EXISTS (SELECT FROM metric_points ex WHERE ex.metric_name=` + metric +
		` AND ex.date=` + date + ` AND COALESCE(ex.source,'')=COALESCE(` + source + `,''))`
}

// equivalentStoredDateSQL returns the stored rendering equivalent to one
// incoming observation, or NULL when the incoming text must be kept. It is
// for single-row statements; batches use equivalentStoredLateralSQL.
func equivalentStoredDateSQL(metric, source, date, units, qty, grain string) string {
	return `(SELECT ` + earliestStoredDateSQL("") + ` FROM metric_points eq
		WHERE substring(` + date + `,22,4)<>'0000'
		  AND ` + equivalentMatchSQL(metric, source, date, units, qty, grain, metricInstantSQL(date)) + `
		  AND NOT ` + exactKeyStoredSQL(metric, source, date) + `)`
}

// equivalentStoredLateralSQL resolves every row of a probe relation p with
// columns (metric_name, date, source, units, qty, grain, instant), where
// instant is non-NULL and the rendering is not UTC. One idx_points_metric_instant
// probe per key returns every stored row of that metric and instant, which
// includes the exact text key when it is stored: m.exact reports it, so no
// separate unique-key probe is needed, and m.stored is the equivalent
// rendering otherwise. LATERAL fixes the plan as one index probe per key, so
// the cost is linear in probed keys whatever the staging statistics say, and
// health_records is read by primary key only for rows that already match.
func equivalentStoredLateralSQL(p string) string {
	return `CROSS JOIN LATERAL (SELECT
		       COALESCE(bool_or(eq.date=` + p + `.date AND COALESCE(eq.source,'')=COALESCE(` + p + `.source,'')),false) AS exact,
		       ` + earliestStoredDateSQL(equivalentFilterSQL(p+".source", p+".date", p+".units", p+".qty", p+".grain")) + ` AS stored
		  FROM metric_points eq
		 WHERE eq.metric_name=` + p + `.metric_name AND ` + metricInstantSQL("eq.date") + `=` + p + `.instant) m`
}

// canonicalizeEquivalentPointDates rewrites live points that repeat a stored
// observation under another nonzero offset rendering to the stored text.
func canonicalizeEquivalentPointDates(ctx context.Context, tx pgx.Tx, recordID int64, points []MetricPoint) ([]MetricPoint, error) {
	if len(points) == 0 {
		return points, nil
	}
	metrics := make([]string, len(points))
	sources := make([]string, len(points))
	dates := make([]string, len(points))
	units := make([]string, len(points))
	qtys := make([]float64, len(points))
	for i, p := range points {
		p = normalizeStoredMetricPoint(p)
		metrics[i], sources[i], dates[i], units[i], qtys[i] = p.MetricName, p.Source, p.Date, p.Units, p.Qty
	}
	rows, err := tx.Query(ctx, liveEquivalentDatesSQL, metrics, sources, dates, units, qtys, recordID)
	if err != nil {
		return nil, fmt.Errorf("resolve equivalent point renderings: %w", err)
	}
	defer rows.Close()
	var out []MetricPoint
	for rows.Next() {
		var ord int
		var date string
		if err := rows.Scan(&ord, &date); err != nil {
			return nil, err
		}
		if out == nil {
			out = append([]MetricPoint(nil), points...)
		}
		out[ord-1].Date = date
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if out == nil {
		return points, nil
	}
	return out, nil
}

// liveEquivalentDatesSQL resolves one live batch in a single statement. Live
// rows carry origin 'live'; their grain follows the receipt, read once. Like
// the staged path, only the effective (last) point of each incoming text key
// is resolved, and the result applies to every row of that key, so the
// sequential upserts still end with the effective value on one key.
var liveEquivalentDatesSQL = `
	WITH g AS MATERIALIZED (
		SELECT COALESCE((SELECT ` + receiptGrainSQL("r.content_type") + ` FROM health_records r WHERE r.id=$6),'legacy_live') AS grain
	), probe AS MATERIALIZED (
		SELECT u.ord, u.metric_name, u.source, u.date, u.units, u.qty::real AS qty, g.grain,
		       max(u.ord) OVER (PARTITION BY u.metric_name, u.date, COALESCE(u.source,'')) AS last_ord
		  FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::float8[]) WITH ORDINALITY AS u(metric_name, source, date, units, qty, ord)
		 CROSS JOIN g
		 WHERE substring(u.date,22,4)<>'0000'
	), effective AS MATERIALIZED (
		SELECT metric_name, source, date, units, qty, grain, ` + metricInstantSQL("date") + ` AS instant
		  FROM probe WHERE ord=last_ord
	), resolved AS MATERIALIZED (
		SELECT p.metric_name, p.source, p.date, m.stored FROM effective p ` + equivalentStoredLateralSQL("p") + `
		 WHERE p.instant IS NOT NULL AND NOT m.exact AND m.stored IS NOT NULL
		   -- The batch itself writes the stored text key with another effective
		   -- value (a correction): keep this rendering apart so neither
		   -- quantity is lost.
		   AND NOT EXISTS (SELECT FROM effective x WHERE x.metric_name=p.metric_name AND x.date=m.stored
		       AND COALESCE(x.source,'')=COALESCE(p.source,'')
		       AND (x.qty IS DISTINCT FROM p.qty OR x.units IS DISTINCT FROM p.units))
	)
	SELECT a.ord::int, r.stored FROM probe a
	  JOIN resolved r ON r.metric_name=a.metric_name AND r.date=a.date AND COALESCE(r.source,'')=COALESCE(a.source,'')`

// canonicalizeStagedEquivalentDates applies the same identity to an XML import
// before deletion, archive and upsert decisions read the staging rows. It runs
// in its own transaction ahead of promotion (resolveEquivalentRenderings). Only
// the effective (last staged) row of each text key is resolved; every staged
// row of a resolved key is rewritten so the key stays one promotion key.
// local_date is left as staged: coverage describes the days the export itself
// rendered, not the day of a stored rendering it happens to repeat.
func canonicalizeStagedEquivalentDates(ctx context.Context, tx pgx.Tx, runID int64) error {
	if _, err := tx.Exec(ctx, stagedEquivalentDatesSQL(), runID); err != nil {
		return fmt.Errorf("resolve equivalent staged renderings: %w", err)
	}
	return nil
}

// Staging statistics usually describe other import runs, so the plan must not
// depend on row estimates for this run. The effective row of each text key and
// its instant are computed once; each key then costs exactly one
// idx_points_metric_instant probe (LATERAL), which also detects an exact
// stored text key; only resolved staged rows are updated, by primary key.
// Grouping compares bytes (COLLATE "C"): equality is the same under any
// deterministic collation, and the sort or hash avoids locale comparisons.
func stagedEquivalentDatesSQL() string {
	return `
		WITH effective AS MATERIALIZED (
			-- The last staged row of a text key is the one promotion uses.
			SELECT metric_name, date, source,
			       (array_agg(units ORDER BY staged_seq DESC))[1] AS units,
			       (array_agg(qty ORDER BY staged_seq DESC))[1] AS qty,
			       array_agg(staged_seq) AS seqs,
			       'archive_sample'::text AS grain,
			       ` + metricInstantSQL("date") + ` AS instant
			  FROM import_stage_points
			 WHERE import_run_id=$1 AND substring(date,22,4)<>'0000'
			 GROUP BY metric_name COLLATE "C", date COLLATE "C", source COLLATE "C", metric_name, date, source
		), candidates AS MATERIALIZED (
			SELECT e.metric_name, e.source, e.units, e.qty, e.seqs, m.stored
			  FROM effective e ` + equivalentStoredLateralSQL("e") + `
			 -- An exact text key keeps the unchanged path, so re-importing an
			 -- export from the same season changes nothing here.
			 WHERE e.instant IS NOT NULL AND NOT m.exact AND m.stored IS NOT NULL
		), resolved AS MATERIALIZED (
			-- A run that also stages the stored text key with another value
			-- (a correction) keeps this rendering apart: two quantities never
			-- share one key. Equality join, so the check is one anti-join.
			SELECT c.seqs, c.stored FROM candidates c
			 WHERE NOT EXISTS (SELECT FROM effective x WHERE x.metric_name=c.metric_name AND x.date=c.stored
			       AND COALESCE(x.source,'')=COALESCE(c.source,'')
			       AND (x.qty::real IS DISTINCT FROM c.qty::real OR x.units IS DISTINCT FROM c.units))
		)
		UPDATE import_stage_points sp
		   SET date=r.stored
		  FROM (SELECT unnest(seqs) AS staged_seq, stored FROM resolved) r
		 WHERE sp.staged_seq=r.staged_seq AND sp.import_run_id=$1`
}
