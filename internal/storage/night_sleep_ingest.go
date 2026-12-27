package storage

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"health-receiver/internal/health"

	"github.com/jackc/pgx/v5"
)

const nightIngestDiagnosticsKey = "night_ingest_versions"

// The immutable receipt order handles out-of-order worker replay. Keeping
// accepted full fingerprints also handles resubmissions with a new record ID.
type nightIngestVersion struct {
	RecordID   int64           `json:"record_id"`
	ReceivedAt time.Time       `json:"received_at"`
	Active     string          `json:"active"`
	FullSeen   map[string]bool `json:"full_seen,omitempty"`
}

type nightIngestKey struct {
	wakeDate, source string
}

type nightIngestEntry struct {
	key         nightIngestKey
	point       MetricPoint
	coverage    NightSleepCoverageCommitment
	conflicting bool
}

func lockNightSleepIngest(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('health/night-ingest/' || current_schema(), 0))`)
	return err
}

// InsertAcceptedPoints applies explicitly paired nightly observations in the
// same transaction as their points and canonical projection. A failed write
// leaves the raw record available to the normal accepted-record replay.
func (s *DB) InsertAcceptedPoints(recordID int64, points []MetricPoint, coverage []NightSleepCoverageCommitment) ([]MetricPoint, error) {
	accepted, _, err := s.InsertAcceptedPointsWithDates(recordID, points, coverage)
	return accepted, err
}

// InsertAcceptedPointsWithDates returns the accepted points as written (a
// repeated observation carries its stored rendering) and all cache dates
// affected by the committed batch.
func (s *DB) InsertAcceptedPointsWithDates(recordID int64, points []MetricPoint, coverage []NightSleepCoverageCommitment) ([]MetricPoint, []string, error) {
	return s.insertAcceptedPointsOrdered(recordID, points, coverage, s.preserveNewerIngest)
}

// ReplayAcceptedPointsWithDates is InsertAcceptedPointsWithDates for a record
// that is processed late (periodic pending replay). It uses deferred receipt
// ordering: a stored value written by a newer receipt is kept, while keys with
// no newer value are still filled.
func (s *DB) ReplayAcceptedPointsWithDates(recordID int64, points []MetricPoint, coverage []NightSleepCoverageCommitment) ([]MetricPoint, []string, error) {
	return s.insertAcceptedPointsOrdered(recordID, points, coverage, true)
}

func (s *DB) insertAcceptedPointsOrdered(recordID int64, points []MetricPoint, coverage []NightSleepCoverageCommitment, preserveNewer bool) ([]MetricPoint, []string, error) {
	points = dropImplausiblePoints(points, "InsertAcceptedPoints")
	ordinary := make([]MetricPoint, 0, len(points))
	var nightPoints []MetricPoint
	for _, point := range points {
		if point.MetricName == "night_sleep_total" {
			nightPoints = append(nightPoints, point)
		} else {
			ordinary = append(ordinary, point)
		}
	}
	if len(nightPoints) == 0 {
		written, dates, err := s.insertPointsWithCacheDatesOrdered(recordID, points, preserveNewer)
		if err != nil {
			return nil, nil, err
		}
		return written, dates, nil
	}

	loc := s.reportTZLocation()
	entries := nightIngestEntries(nightPoints, coverage, loc)
	spill := s.gridPointSpillDates(ordinary)
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	ctx, cancel := ingestCtx(len(points))
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx)
	if err = lockNightSleepIngest(ctx, tx); err != nil {
		return nil, nil, err
	}
	// Mixed nightly/ordinary payloads must use the same journal-before-point
	// lock order as ordinary ingestion and XML promotion.
	cacheState, err := lockCacheMaintenanceRow(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	if ordinary, err = canonicalizeEquivalentPointDates(ctx, tx, recordID, ordinary); err != nil {
		return nil, nil, err
	}
	var received time.Time
	if err = tx.QueryRow(ctx, `SELECT received_at FROM health_records WHERE id=$1`, recordID).Scan(&received); err != nil {
		return nil, nil, err
	}

	var acceptedNights []MetricPoint
	var extraDates []string
	for _, entry := range entries {
		outcome, err := applyNightIngestEntry(ctx, tx, entry, recordID, received, loc, pointOrderingFor(preserveNewer))
		if err != nil {
			return nil, nil, err
		}
		// The stages follow the decision about their night, so the total and the
		// stages of one night never come from two versions.
		var cleared []string
		if ordinary, cleared, err = alignNightStages(ctx, tx, entry, outcome, ordinary, loc); err != nil {
			return nil, nil, err
		}
		extraDates = append(extraDates, cleared...)
		if outcome.applied {
			acceptedNights = append(acceptedNights, entry.point)
			if entry.coverage.InputHash != "" && !strings.HasPrefix(entry.point.Date, entry.key.wakeDate) {
				extraDates = append(extraDates, entry.key.wakeDate)
			}
		}
		if outcome.displacedDate != "" {
			extraDates = append(extraDates, outcome.displacedDate)
		}
	}
	accepted := append(slices.Clip(ordinary), acceptedNights...)
	aliases, repairs, err := insertPointsAndAliasDatesTx(ctx, tx, recordID, ordinary, pointOrderingFor(preserveNewer))
	if err != nil {
		return nil, nil, err
	}
	if err = refreshStepAliasDates(ctx, tx, aliases); err != nil {
		return nil, nil, err
	}
	dates := uniqueStepDates(append(append(cacheDatesFromPoints(accepted), extraDates...), aliases...))
	if len(dates) > 0 {
		if err = s.recordCacheDirtyWithHRVRepairsTx(ctx, tx, cacheState, append(append([]string(nil), dates...), spill...), repairs.hrvDates, repairs.withdrawals...); err != nil {
			return nil, nil, err
		}
	}
	if err = s.commitBriefingWrite(ctx, tx); err != nil {
		return nil, nil, err
	}
	return accepted, dates, nil
}

func nightIngestEntries(points []MetricPoint, coverages []NightSleepCoverageCommitment, loc *time.Location) []nightIngestEntry {
	byKey := make(map[nightIngestKey]nightIngestEntry)
	for _, point := range points {
		at, err := parseMetricDate(point.Date)
		if err != nil || point.Qty <= 0 || math.IsNaN(point.Qty) || math.IsInf(point.Qty, 0) {
			continue
		}
		key := nightIngestKey{at.In(loc).Format(time.DateOnly), point.Source}
		entry, exists := byKey[key]
		if !exists {
			byKey[key] = nightIngestEntry{key: key, point: point}
		} else if entry.point != point {
			entry.conflicting = true
			byKey[key] = entry
		}
	}
	for _, coverage := range coverages {
		key := nightIngestKey{coverage.WakeDate, coverage.Source}
		entry, exists := byKey[key]
		if !exists || (coverage.CaptureCompleteness != health.NightCaptureComplete && coverage.CaptureCompleteness != health.NightCapturePartial) {
			continue
		}
		if coverage.MetricDate != entry.point.Date || validateNightSleepWindow(coverage, loc) != nil ||
			(entry.coverage.InputHash != "" && entry.coverage.InputHash != coverage.InputHash) {
			entry.conflicting = true
		} else if entry.point.Units == "hr" {
			entry.coverage = coverage
		} else {
			entry.conflicting = true
		}
		byKey[key] = entry
	}
	entries := make([]nightIngestEntry, 0, len(byKey))
	for _, entry := range byKey {
		if !entry.conflicting {
			entries = append(entries, entry)
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		l, r := entries[i], entries[j]
		if l.key.wakeDate != r.key.wakeDate {
			return l.key.wakeDate < r.key.wakeDate
		}
		lf, rf := l.coverage.CaptureCompleteness == health.NightCaptureComplete, r.coverage.CaptureCompleteness == health.NightCaptureComplete
		if lf != rf {
			return lf
		}
		return l.key.source < r.key.source
	})
	return entries
}

func nightIngestFingerprint(coverageHash, units string, hours float64) string {
	// metric_points stores REAL. Use its precision for both new and legacy
	// versions so loading a previously accepted value does not change identity.
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s\x1f%s\x1f%g", coverageHash, units, float32(hours)))))
}

type priorNightIngest struct {
	date     string
	hash     string
	capture  string
	origin   string
	units    string
	hours    float64
	recordID int64
	received time.Time
}

func hasNightPointConflict(ctx context.Context, tx pgx.Tx, entry nightIngestEntry, priorDate string, loc *time.Location) (bool, error) {
	// Writer and tenant offsets can put their calendar dates up to two days
	// apart. Use the indexed prefix only to bound the scan, then compare instants
	// with the same parser and location used to validate the commitment.
	noon := entry.coverage.CoveredIntervalEnd.In(loc)
	rows, err := tx.Query(ctx, `
		SELECT date FROM metric_points
		 WHERE metric_name='night_sleep_total' AND source=$1
		   AND substring(date,1,10) BETWEEN $2 AND $3
		   AND ((date=$4 AND origin<>'live') OR
		        (date<>$4 AND date<>$5 AND qty>0 AND quality='ok'))`,
		entry.key.source, noon.AddDate(0, 0, -2).Format(time.DateOnly), noon.AddDate(0, 0, 2).Format(time.DateOnly),
		entry.point.Date, priorDate)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var stamp string
		if err := rows.Scan(&stamp); err != nil {
			return false, err
		}
		if stamp == entry.point.Date {
			return true, nil
		}
		at, err := parseMetricDate(stamp)
		if err != nil {
			// Preserve the conservative guard for legacy, unreadable timestamps.
			if strings.HasPrefix(stamp, entry.point.Date[:len(time.DateOnly)]) || strings.HasPrefix(stamp, entry.key.wakeDate) {
				return true, nil
			}
			continue
		}
		if at.In(loc).Format(time.DateOnly) == entry.key.wakeDate {
			return true, nil
		}
	}
	return false, rows.Err()
}

// nightIngestOutcome is what one paired night did to the stored one.
type nightIngestOutcome struct {
	applied       bool
	displacedDate string
	outranked     bool // a history night stopped by an ordinary version
	corrects      bool // an ordinary night that replaced a history version
}

func applyNightIngestEntry(ctx context.Context, tx pgx.Tx, entry nightIngestEntry, id int64, received time.Time, loc *time.Location, ordering ingestPointOrdering) (nightIngestOutcome, error) {
	var none nightIngestOutcome
	day, source := entry.key.wakeDate, entry.key.source
	full := entry.coverage.CaptureCompleteness == health.NightCaptureComplete
	if !full {
		var protected bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (
			SELECT FROM night_sleep_coverage_commitments
			 WHERE wake_date=$1 AND (capture_completeness='complete' OR (source=$2 AND $3))
		) OR EXISTS (
			SELECT FROM completed_night_sleep WHERE wake_date=$1 AND capture_completeness='complete'
		)`, day, source, entry.coverage.InputHash == "").Scan(&protected)
		if err != nil {
			return none, err
		}
		if protected {
			history, _, err := historyReceipts(ctx, tx, id, 0)
			return nightIngestOutcome{outranked: history}, err
		}
	}
	if entry.coverage.InputHash == "" {
		err := insertPointsTx(ctx, tx, id, []MetricPoint{entry.point}, ordering)
		return nightIngestOutcome{applied: err == nil}, err
	}

	var prior priorNightIngest
	err := tx.QueryRow(ctx, `
		SELECT c.metric_date,c.input_hash,c.capture_completeness,COALESCE(m.origin,''),
		       COALESCE(m.units,''),COALESCE(m.qty,0),COALESCE(m.health_record_id,0),COALESCE(h.received_at,c.observed_at)
		  FROM night_sleep_coverage_commitments c
		  LEFT JOIN metric_points m ON m.metric_name='night_sleep_total' AND m.date=c.metric_date AND m.source=c.source
		  LEFT JOIN health_records h ON h.id=m.health_record_id
		 WHERE c.wake_date=$1 AND c.source=$2`, day, source).Scan(
		&prior.date, &prior.hash, &prior.capture, &prior.origin, &prior.units, &prior.hours, &prior.recordID, &prior.received)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return none, err
	}

	versions := make(map[string]nightIngestVersion)
	var raw []byte
	err = tx.QueryRow(ctx, `SELECT diagnostics->$2 FROM completed_night_sleep WHERE wake_date=$1`, day, nightIngestDiagnosticsKey).Scan(&raw)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return none, err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &versions); err != nil {
			return none, err
		}
	}
	if versions == nil {
		versions = make(map[string]nightIngestVersion)
	}
	version, exists := versions[source]
	if version.FullSeen == nil {
		version.FullSeen = make(map[string]bool)
	}
	if !exists && prior.recordID != 0 && prior.origin == "live" {
		version.RecordID, version.ReceivedAt = prior.recordID, prior.received
		version.Active = nightIngestFingerprint(prior.hash, prior.units, prior.hours)
		if prior.capture == health.NightCaptureComplete {
			version.FullSeen[version.Active] = true
		}
	}
	fingerprint := nightIngestFingerprint(entry.coverage.InputHash, entry.point.Units, entry.point.Qty)
	// An ordinary receipt outranks a history one, whatever the order they are
	// processed in (plan O7 A3): history never replaces an ordinary version, and an
	// ordinary night no less complete replaces a history one even when it is processed late.
	// A complete night finishes a partial one of the same device and corrects nothing.
	// This comes before the check for a repeat: an ordinary night equal to the stored
	// history one takes it over, so that later history cannot replace it.
	finishes := full && prior.capture == health.NightCapturePartial
	var corrects bool
	if version.RecordID != 0 {
		incomingHistory, activeHistory, err := historyReceipts(ctx, tx, id, version.RecordID)
		if err != nil {
			return none, err
		}
		if incomingHistory && !activeHistory && !finishes {
			return nightIngestOutcome{outranked: true}, nil
		}
		corrects = !incomingHistory && activeHistory && (full || prior.capture == health.NightCapturePartial)
	}
	if !corrects && (version.Active == fingerprint || (full && version.FullSeen[fingerprint])) {
		return none, nil
	}
	olderReceipt := received.Before(version.ReceivedAt) || (received.Equal(version.ReceivedAt) && id <= version.RecordID)
	if olderReceipt && !finishes && !corrects {
		if full {
			version.FullSeen[fingerprint] = true
			versions[source] = version
			return none, persistNightIngestVersions(ctx, tx, day, versions)
		}
		return none, nil
	}

	if ambiguousKey, err := hasNightPointConflict(ctx, tx, entry, prior.date, loc); err != nil || ambiguousKey {
		return none, err
	}

	// With an existing claimed key, prove ownership of the superseded point
	// through the same-source commitment and its previously accepted live row.
	// An unrelated import remains untouched and needs review if it conflicts.
	if prior.date == entry.point.Date && prior.recordID != 0 && prior.origin != "live" {
		return none, nil
	}
	move := prior.date != "" && prior.date != entry.point.Date && prior.recordID != 0
	if move && (prior.origin != "live" || prior.recordID != version.RecordID) {
		return none, nil
	}

	// Coverage owns a correction only after its point can be written. A
	// deferred mixed receipt must respect newer receipts at the exact key,
	// including ordinary measurements that never supplied a commitment.
	coveredOrdering := coveredNightOrdering
	// The version this receipt outranks owns the stored point, so its later
	// receipt time does not protect it.
	outranksStored := olderReceipt && prior.date == entry.point.Date && prior.recordID == version.RecordID
	if ordering == deferredPointOrdering && !outranksStored {
		coveredOrdering = deferredCoveredNightOrdering
	}
	point := entry.point
	tag, err := tx.Exec(ctx, upsertMetricPointSQL, id, point.MetricName, point.Units, point.Date,
		point.Qty, point.Source, int(coveredOrdering), "")
	if err != nil || tag.RowsAffected() == 0 {
		return none, err
	}
	var displacedDate string
	if move {
		if _, err = tx.Exec(ctx, `DELETE FROM metric_points WHERE metric_name='night_sleep_total'
			AND date=$1 AND source=$2 AND health_record_id=$3 AND origin='live'`, prior.date, source, prior.recordID); err != nil {
			return none, err
		}
		displacedDate = prior.date[:len(time.DateOnly)]
	}

	entry.coverage.ObservedAt = received
	// Store the bound pair identity. Same coverage metadata with a corrected
	// measurement can therefore update both the point and the commitment.
	entry.coverage.InputHash = fingerprint
	if err = saveNightSleepCoverage(ctx, tx, entry.coverage); err != nil {
		return none, err
	}
	if err = reconcileCompletedNightSleep(ctx, tx, day, time.Now(), loc); err != nil {
		return none, err
	}
	version.Active, version.RecordID, version.ReceivedAt = fingerprint, id, received
	if full {
		version.FullSeen[fingerprint] = true
	}
	versions[source] = version
	return nightIngestOutcome{applied: true, displacedDate: displacedDate, corrects: corrects}, persistNightIngestVersions(ctx, tx, day, versions)
}

func persistNightIngestVersions(ctx context.Context, tx pgx.Tx, date string, versions map[string]nightIngestVersion) error {
	body, err := json.Marshal(versions)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE completed_night_sleep
		SET diagnostics = COALESCE(NULLIF(diagnostics,'null'::jsonb),'{}'::jsonb) || jsonb_build_object($2::text, $3::jsonb)
		WHERE wake_date=$1`, date, nightIngestDiagnosticsKey, json.RawMessage(body))
	return err
}

// historyReceipts reports which of two receipts carry the history marker.
func historyReceipts(ctx context.Context, tx pgx.Tx, first, second int64) (bool, bool, error) {
	var a, b bool
	err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT processing_kind FROM health_records WHERE id=$1),'') = 'history',
		COALESCE((SELECT processing_kind FROM health_records WHERE id=$2),'') = 'history'`, first, second).Scan(&a, &b)
	return a, b, err
}

// alignNightStages makes the sleep points of a night follow the decision about its
// total. A history night an ordinary version outranked brings no stages into a sleep
// that device already has ordinary ones of, and no second total; an ordinary night that replaced a history version
// first removes the history points it brings a replacement for: the stages of the same
// sleep (less than three hours away, as in stage_night_v1) and the total. A nap of the
// same day stays. It returns the points left to write and the days it cleared.
func alignNightStages(ctx context.Context, tx pgx.Tx, entry nightIngestEntry, outcome nightIngestOutcome, points []MetricPoint, loc *time.Location) ([]MetricPoint, []string, error) {
	if !outcome.outranked && !outcome.corrects {
		return points, nil, nil
	}
	start, end := entry.coverage.CoveredIntervalStart, entry.coverage.CoveredIntervalEnd
	inNight := func(stamp string) bool {
		at, err := parseMetricDate(stamp)
		return err == nil && !at.Before(start) && at.Before(end)
	}
	incoming := func(p MetricPoint) bool {
		return p.Source == entry.key.source && isSleepPoint(p.MetricName) && inNight(p.Date)
	}
	if !slices.ContainsFunc(points, incoming) {
		return points, nil, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT p.id, p.metric_name, p.date, p.qty, COALESCE(h.processing_kind,'') = 'history'
		  FROM metric_points p LEFT JOIN health_records h ON h.id = p.health_record_id
		 WHERE p.metric_name = ANY($1) AND p.source = $2 AND p.origin = 'live' AND p.qty > 0
		   AND substring(p.date,1,10) BETWEEN $3 AND $4`, sleepPointMetrics, entry.key.source,
		start.In(loc).AddDate(0, 0, -1).Format(time.DateOnly), end.In(loc).AddDate(0, 0, 1).Format(time.DateOnly))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var ordinary, history []MetricPoint
	var historyIDs []int64
	for rows.Next() {
		var id int64
		var p MetricPoint
		var fromHistory bool
		if err := rows.Scan(&id, &p.MetricName, &p.Date, &p.Qty, &fromHistory); err != nil {
			return nil, nil, err
		}
		switch {
		case !inNight(p.Date):
		case fromHistory:
			history, historyIDs = append(history, p), append(historyIDs, id)
		default:
			ordinary = append(ordinary, p)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if outcome.outranked {
		told := toldBy(ordinary, slices.DeleteFunc(slices.Clone(points), func(p MetricPoint) bool { return !incoming(p) }))
		return slices.DeleteFunc(slices.Clone(points), func(p MetricPoint) bool { return incoming(p) && told(p) }), nil, nil
	}
	told := toldBy(slices.DeleteFunc(slices.Clone(points), func(p MetricPoint) bool { return !incoming(p) }), history)
	var replaced []int64
	var days []string
	for i, p := range history {
		if told(p) {
			replaced = append(replaced, historyIDs[i])
			days = append(days, p.Date[:len(time.DateOnly)])
		}
	}
	if len(replaced) == 0 {
		return points, nil, nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM metric_points WHERE id = ANY($1)`, replaced); err != nil {
		return nil, nil, err
	}
	return points, days, nil
}

// toldBy reports whether the sleep points by already tell what a point of the other version
// does: the total by a total, a stage by any stage less than three hours away from it. The
// stages of other that lie less than three hours from each other are one sleep and are told
// together, so a night never keeps its first hours from one version and the rest from another.
func toldBy(by, other []MetricPoint) func(MetricPoint) bool {
	const sameSleep = 3 * time.Hour
	span := func(p MetricPoint) (time.Time, time.Time) {
		at, _ := parseMetricDate(p.Date) // inNight has read it
		return at, at.Add(time.Duration(p.Qty * float64(time.Hour)))
	}
	by = slices.Clone(by)
	told := func(p MetricPoint) bool {
		from, to := span(p)
		return slices.ContainsFunc(by, func(q MetricPoint) bool {
			if q.Qty <= 0 || (p.MetricName == "sleep_total") != (q.MetricName == "sleep_total") {
				return false
			}
			start, end := span(q)
			return p.MetricName == "sleep_total" || from.Before(end.Add(sameSleep)) && to.After(start.Add(-sameSleep))
		})
	}
	rest := slices.Clone(other)
	for grown := true; grown; {
		grown = false
		rest = slices.DeleteFunc(rest, func(p MetricPoint) bool {
			if p.Qty <= 0 || p.MetricName == "sleep_total" || !told(p) {
				return false
			}
			by, grown = append(by, p), true
			return true
		})
	}
	return told
}

// sleepPointMetrics are the points that describe one sleep: its stages and its total.
var sleepPointMetrics = []string{"sleep_total", "sleep_deep", "sleep_rem", "sleep_core", "sleep_unspecified", "sleep_awake"}

func isSleepPoint(metric string) bool { return slices.Contains(sleepPointMetrics, metric) }
