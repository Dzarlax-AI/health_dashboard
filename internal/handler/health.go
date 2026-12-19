package handler

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"health-receiver/internal/ctxdb"
	"health-receiver/internal/health"
	"health-receiver/internal/metriccontract"
	"health-receiver/internal/storage"
	"health-receiver/internal/tenants"
)

// Sync session protocol (iOS chunked re-sync):
//
//	X-Sync-Session:        <uuid>   — same on every chunk in the batch
//	X-Sync-Session-Total:  <N>      — chunks posted plus still queued; the
//	                                  latest positive value in the session wins
//	                                  (it can shrink when empty chunks are skipped)
//	X-Sync-Chunk:          <n>      — optional chunk number (0..N-1 or 1..N)
//	X-Sync-Kind:           history  — optional deep-history upload marker
//
// Server holds back UpsertRecentCache + onNewData until N chunks land (or the
// session ages out), then runs them ONCE for the union of affected dates.
// With X-Sync-Chunk the session counts distinct chunk numbers, so a chunk
// resent after a lost ACK cannot close the session early; without it every
// processed POST counts, as before. Posts WITHOUT the session headers behave
// as before — per-POST cache rebuild — keeping the regular incremental
// syncNow() snappy. The session is only a rebuild hint: completeness is held
// by the durable dirty journals, never by the in-memory session.
//
// X-Sync-Kind: history stores the receipt with processing_kind "history"
// (never in content_type, from which the metric grain is derived). Its
// processing is identical to an ordinary /health upload, except that its
// post-ingest refresh never runs the opportunistic morning report, check-in
// or APNs delivery path (onHistoryData instead of onNewData).
const (
	hdrSyncSession      = "X-Sync-Session"
	hdrSyncSessionTotal = "X-Sync-Session-Total"
	hdrSyncChunk        = "X-Sync-Chunk"
	hdrSyncKind         = "X-Sync-Kind"
	sessionTimeout      = 90 * time.Second

	// syncKindHistory is the X-Sync-Kind value of a deep-history upload and
	// the processing_kind stored on its receipt.
	syncKindHistory       = "history"
	historyProcessingKind = "history"
	// workoutsProcessingKind marks a /health/workouts receipt, so the replay
	// reads its payload as workouts.
	workoutsProcessingKind = "workouts"

	// closedSessionRetention bounds how long a flushed session's chunk set is
	// remembered, so a session resumed after a pause or a resent final chunk
	// keeps counting distinct chunks instead of starting from zero.
	closedSessionRetention = 24 * time.Hour
	maxClosedSessions      = 1024

	// Receipt error prefixes (health_records.processing_error) counted by
	// the admin status.
	sleepPeriodWriteFailedPrefix = "sleep_period_write_failed"
	sleepPackageRejectedPrefix   = "sleep_package_rejected"
)

func isHistoryKind(kind string) bool { return kind == historyProcessingKind }

// jobQueueSize bounds the queued InsertPoints backlog of one tenant. Each
// tenant has its own serial lane, so a tenant holds at most one ingest job
// (and one pool connection from this path) at a time, and a slow tenant never
// delays another. maxIngestConcurrency additionally bounds how many lanes run
// at once across all tenants (the per-tenant pool budget is MaxConns=8).
const jobQueueSize = 256
const maxIngestConcurrency = 4

// Pending-record replay: rows left in processing_status='pending' (failed
// InsertPoints, lost queue after restart) are re-processed periodically.
const (
	pendingReplayInterval = 90 * time.Second
	pendingReplayGrace    = 2 * time.Minute
	pendingReplayPage     = 200
	replaySupervisorTick  = 30 * time.Second
)
const maxIngestBodyBytes = 16 << 20

type syncSessionKey struct {
	db *storage.DB
	id string
}

type syncSession struct {
	db                 *storage.DB
	total              int
	unnumbered         int              // processed POSTs without X-Sync-Chunk
	chunks             map[int]struct{} // distinct X-Sync-Chunk numbers processed
	regular            map[string]bool  // dates contributed by an ordinary (unmarked) chunk
	dates              map[string]bool  // true when an ordinary chunk still needs a refresh
	cachedDates        map[string]bool
	pendingScores      map[string]bool
	scoreMetricChanged bool
	timer              *time.Timer
}

func (s *syncSession) received() int { return s.unnumbered + len(s.chunks) }

// closedSession remembers the chunks of a flushed session.
type closedSession struct {
	chunks     map[int]struct{}
	unnumbered int
	total      int // the accepted X-Sync-Session-Total
	at         time.Time
}

// syncPart describes one processed chunk for session accounting.
type syncPart struct {
	ID       string
	Total    int
	Chunk    int
	HasChunk bool
	History  bool
}

// scoreRelevantMetrics lists metrics that feed into the readiness formula.
// Other metrics (step_count, audio exposure, …) don't change readiness — when
// only non-score metrics arrive we skip the recompute pass.
var scoreRelevantMetrics = map[string]bool{
	"heart_rate":             true, // A late night sample can change the wake-date median.
	"night_sleep_total":      true,
	"heart_rate_variability": true,
	"resting_heart_rate":     true,
	"sleep_total":            true,
	"sleep_deep":             true,
	"sleep_rem":              true,
	"sleep_core":             true,
	"sleep_awake":            true,
	"sleep_unspecified":      true,
}

func affectsReadiness(points []storage.MetricPoint) bool {
	for _, p := range points {
		if scoreRelevantMetrics[p.MetricName] {
			return true
		}
	}
	return false
}

type Handler struct {
	mgr       *tenants.Manager
	onNewData func(db *storage.DB, dates []string, cacheReady bool) // reports whether inline cache refresh succeeded
	// onHistoryData is the post-ingest refresh for history receipts. It must
	// not trigger reports, check-ins or push delivery. When nil, history
	// receipts use onNewData (test harnesses only).
	onHistoryData func(db *storage.DB, dates []string, cacheReady bool)
	refreshCache  func(*storage.DB, []string, bool) error
	// reconcileSleepBalances drains the durable sleep balance journal. Nil
	// disables it (unit tests with a pool-less DB).
	reconcileSleepBalances func(*storage.DB) error
	sleepCandidateBatches  bool
	sleepCandidatePrepare  bool
	sleepRolloutWake       func() // optional; non-blocking signal after a durable sleep batch commit

	hrZones health.HRZones // optional; zero value disables HR-zone computation on /health/workouts

	// Per-tenant ingest lanes, keyed by tenant DB. Created lazily.
	lanesMu  sync.Mutex
	lanes    map[*storage.DB]*ingestLane
	laneSem  chan struct{} // bounds concurrently running lanes; nil means unbounded
	inflight sync.Map      // inflightKey -> struct{}: records queued or being processed

	replayInterval time.Duration
	replayGrace    time.Duration

	jobsWG   sync.WaitGroup
	timersWG sync.WaitGroup
	closing  atomic.Bool
	jobSeq   atomic.Uint64

	sessMu      sync.Mutex
	sessions    map[syncSessionKey]*syncSession
	closed      map[syncSessionKey]closedSession
	sessionWait time.Duration
}

// New constructs a handler. zones may be the zero value (HRZones{}) to leave
// HR-zone columns NULL on workout ingest; configure via HEALTH_HR_ZONES_BPM.
func New(mgr *tenants.Manager, onNewData func(db *storage.DB, dates []string, cacheReady bool), zones health.HRZones) *Handler {
	h := &Handler{
		mgr:          mgr,
		onNewData:    onNewData,
		refreshCache: (*storage.DB).UpsertRecentCache,
		reconcileSleepBalances: func(db *storage.DB) error {
			_, err := db.ReconcileDirtySleepBalances(context.Background(), time.Now())
			return err
		},
		hrZones:        zones,
		lanes:          make(map[*storage.DB]*ingestLane),
		laneSem:        make(chan struct{}, maxIngestConcurrency),
		replayInterval: pendingReplayInterval,
		replayGrace:    pendingReplayGrace,
		sessions:       make(map[syncSessionKey]*syncSession),
		sessionWait:    sessionTimeout,
	}
	return h
}

// SetHistoryRefresh registers the post-ingest refresh used for history
// receipts. Production wiring passes a refresh that never runs the morning
// trigger. Call it before serving requests.
func (h *Handler) SetHistoryRefresh(fn func(db *storage.DB, dates []string, cacheReady bool)) {
	h.onHistoryData = fn
}

// sleepPeriodPendingError reports that the points of a record are durable
// but at least one sleep period write failed transiently: the record stays
// pending and the replay re-applies it. Callers still refresh the points.
type sleepPeriodPendingError struct {
	dates []string
	err   error
}

func (e *sleepPeriodPendingError) Error() string {
	return fmt.Sprintf("%s dates=%s: %v", sleepPeriodWriteFailedPrefix, strings.Join(e.dates, ","), e.err)
}

func (e *sleepPeriodPendingError) Unwrap() error { return e.err }

func (h *Handler) processAcceptedRecord(db *storage.DB, id int64, body []byte, kind string, replay bool) (result []storage.MetricPoint, dates []string, resultErr error) {
	started := time.Now()
	defer func() {
		log.Printf("ingest record=%d stage=points_and_derived duration=%s success=%t points=%d", id, time.Since(started), resultErr == nil, len(result))
	}()
	parsed, err := parseMetricPayload(body)
	if err != nil {
		_ = db.SetHealthRecordProcessing(id, "failed", err)
		return nil, nil, err
	}
	// Before the points, so the refresh that follows picks sources by kind.
	if err := db.SaveMetricSources(context.Background(), parsed.MetricSources, time.Now()); err != nil {
		log.Printf("record %d: save metric sources: %v", id, err)
	}
	points := filterPointsByKind(parsed.Points, kind)
	insert := db.InsertAcceptedPointsWithDates
	if replay {
		// A late replay must not replace a value stored by a newer receipt.
		insert = db.ReplayAcceptedPointsWithDates
	}
	points, dates, err = insert(id, points, parsed.NightSleepCoverage)
	if err != nil {
		_ = db.SetHealthRecordProcessing(id, "pending", err)
		return nil, nil, err
	}
	for _, coverageErr := range parsed.NightSleepCoverageErr {
		log.Printf("record %d: ignore invalid night sleep coverage: %v", id, coverageErr)
	}
	rejected := map[string]bool{}
	var rejectReasons []string
	for _, coverageErr := range parsed.SleepPeriodCoverageErr {
		log.Printf("record %d: reject sleep period package: %v", id, coverageErr)
		rejectReasons = append(rejectReasons, coverageErr.Error())
		for _, date := range parsed.RejectedSleepDates {
			rejected[date] = true
		}
	}
	// Balance periods are independent from the legacy nightly aggregate. The
	// storage operation replaces a period atomically, so a late correction
	// cannot leave an old nap mixed with a new night. A deterministic
	// rejection is recorded on the receipt with its dates; a transient write
	// failure leaves the receipt pending for the replay. The balance
	// recomputation is a durable journal entry committed with each period
	// and drained after the chunk (or session), never here.
	var failed []string
	var failure error
	for _, coverage := range parsed.SleepPeriodCoverage {
		changed, err := db.ApplyIngestSleepPeriodSnapshot(context.Background(), id, coverage, parsed.CompletedSleepEpisodes[coverage.WakeDate])
		if err == nil {
			// A replaced night changes the night window of its wake date (readiness formula 5): the
			// refresh that follows the ingest must rebuild that date and the dates that read it.
			if changed && !slices.Contains(dates, coverage.WakeDate) {
				dates = append(dates, coverage.WakeDate)
			}
			continue
		}
		if errors.Is(err, storage.ErrInvalidSleepPeriodSnapshot) {
			log.Printf("record %d: reject sleep period %s: %v", id, coverage.WakeDate, err)
			rejected[coverage.WakeDate] = true
			rejectReasons = append(rejectReasons, err.Error())
			continue
		}
		log.Printf("record %d: apply sleep period snapshot %s: %v", id, coverage.WakeDate, err)
		failed = append(failed, coverage.WakeDate)
		failure = err
	}
	if len(failed) != 0 {
		pending := &sleepPeriodPendingError{dates: failed, err: failure}
		if err := db.SetHealthRecordProcessing(id, "pending", pending); err != nil {
			log.Printf("record %d: keep receipt pending: %v", id, err)
		}
		return points, dates, pending
	}
	var statusErr error
	if len(rejected) != 0 || len(rejectReasons) != 0 {
		// A package whose dates are all malformed is still a recorded
		// rejection (with an empty date list), never a silent success.
		statusErr = fmt.Errorf("%s dates=%s: %s", sleepPackageRejectedPrefix, strings.Join(sortedKeys(rejected), ","), firstReason(rejectReasons))
	}
	err = db.SetHealthRecordProcessing(id, "complete", statusErr)
	points, err = acceptedPointsAfterStatusUpdate(id, points, err)
	return points, dates, err
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for key := range set {
		out = append(out, key)
	}
	slices.Sort(out)
	return out
}

func firstReason(reasons []string) string {
	if len(reasons) == 0 {
		return "invalid sleep period package"
	}
	return reasons[0]
}

// acceptedPointsAfterStatusUpdate preserves the successful ingest result when
// only the replay bookkeeping write fails. InsertPoints is idempotent, so the
// pending record can repair its status on restart; callers must still refresh
// caches for the points that are already durable.
func acceptedPointsAfterStatusUpdate(id int64, points []storage.MetricPoint, statusErr error) ([]storage.MetricPoint, error) {
	if statusErr != nil {
		log.Printf("record %d: mark accepted payload complete: %v", id, statusErr)
	}
	return points, nil
}

// filterPointsByKind applies the endpoint filter of a receipt. "all",
// "history" and "sleep_candidates" keep every point.
func filterPointsByKind(all []storage.MetricPoint, kind string) []storage.MetricPoint {
	if kind != "sum" && kind != "avg" {
		return all
	}
	points := make([]storage.MetricPoint, 0, len(all))
	for _, point := range all {
		isSUM := storage.SumMetrics[point.MetricName]
		if (kind == "sum" && isSUM) || (kind == "avg" && !isSUM) {
			points = append(points, point)
		}
	}
	return points
}

// ingestLane is the serial FIFO of one tenant. Jobs of a tenant never overlap
// and keep their enqueue order; lanes of different tenants run independently.
type ingestLane struct {
	mu      sync.Mutex
	queue   []func()
	running bool
}

type inflightKey struct {
	db *storage.DB
	id int64
}

func (h *Handler) laneFor(db *storage.DB) *ingestLane {
	h.lanesMu.Lock()
	defer h.lanesMu.Unlock()
	if h.lanes == nil {
		h.lanes = make(map[*storage.DB]*ingestLane)
	}
	lane := h.lanes[db]
	if lane == nil {
		lane = &ingestLane{}
		h.lanes[db] = lane
	}
	return lane
}

// runLane drains one tenant lane serially and exits when it is empty; the next
// enqueue starts a new goroutine.
func (h *Handler) runLane(lane *ingestLane) {
	for {
		lane.mu.Lock()
		if len(lane.queue) == 0 {
			lane.running = false
			lane.mu.Unlock()
			return
		}
		job := lane.queue[0]
		lane.queue[0] = nil
		lane.queue = lane.queue[1:]
		lane.mu.Unlock()
		if h.laneSem != nil {
			h.laneSem <- struct{}{}
		}
		job()
		if h.laneSem != nil {
			<-h.laneSem
		}
	}
}

// enqueue schedules a job that must not be dropped (sync-session flushes) on
// db's tenant lane. It ignores the queue cap and the closing flag: such jobs
// are few, and Shutdown relies on the lane to run the final flushes. No job
// ever runs outside its tenant lane.
func (h *Handler) enqueue(db *storage.DB, job func()) {
	release := db.HoldLiveRefresh()
	h.enqueueLane(db, func() {
		defer release()
		job()
	}, false)
}

// enqueueLane appends job to the tenant lane. A droppable job is refused (and
// false returned) when the lane is full or the handler is closing; the caller
// relies on the record staying durable as pending for a later replay.
func (h *Handler) enqueueLane(db *storage.DB, job func(), droppable bool) bool {
	lane := h.laneFor(db)
	lane.mu.Lock()
	if droppable && (h.closing.Load() || len(lane.queue) >= jobQueueSize) {
		lane.mu.Unlock()
		return false
	}
	h.jobsWG.Add(1)
	queuedAt := time.Now()
	jobID := h.jobSeq.Add(1)
	lane.queue = append(lane.queue, func() {
		defer h.jobsWG.Done()
		started := time.Now()
		log.Printf("ingest job=%d stage=queue wait=%s", jobID, started.Sub(queuedAt))
		defer func() { log.Printf("ingest job=%d stage=work duration=%s", jobID, time.Since(started)) }()
		job()
	})
	start := !lane.running
	lane.running = true
	lane.mu.Unlock()
	if start {
		go h.runLane(lane)
	}
	return true
}

// enqueueRecord queues processing of one accepted record unless that record is
// already queued or running (the HTTP path and the pending replay can both see
// it) or the lane cannot take it (full or closing). In the latter case the
// raw payload stays pending in health_records and the replay (or the next
// start) processes it. It reports whether the job was queued; done runs after
// the job, and is not called when the record is not queued.
func (h *Handler) enqueueRecord(db *storage.DB, id int64, done func(), job func()) bool {
	key := inflightKey{db: db, id: id}
	if _, loaded := h.inflight.LoadOrStore(key, struct{}{}); loaded {
		return false
	}
	release := db.HoldLiveRefresh()
	queued := h.enqueueLane(db, func() {
		defer release()
		defer h.inflight.Delete(key)
		if done != nil {
			defer done()
		}
		job()
	}, true)
	if !queued {
		release()
		h.inflight.Delete(key)
		log.Printf("record %d: tenant ingest lane unavailable (full or closing); left pending for replay", id)
	}
	return queued
}

// processRecordJob is the shared worker body for an accepted record: process,
// then hand the dates to the normal post-ingest refresh path.
func (h *Handler) processRecordJob(db *storage.DB, id int64, body []byte, kind string, part syncPart, replay bool) func() {
	if kind == workoutsProcessingKind {
		return h.processWorkoutsJob(db, id, body)
	}
	part.History = isHistoryKind(kind)
	return func() {
		points, dates, err := h.processAcceptedRecord(db, id, body, kind, replay)
		var pending *sleepPeriodPendingError
		if err != nil && !errors.As(err, &pending) {
			log.Printf("record %d: process accepted payload: %v", id, err)
			return
		}
		log.Printf("record %d: saved %d points (kind %s)", id, len(points), kind)
		h.finalizeChunk(part, db, dates, affectsReadiness(points))
	}
}

// StartPendingReplay periodically re-processes pending health_records of every
// active tenant until ctx is cancelled. The returned function waits for the
// supervisor and all tenant loops to exit.
func (h *Handler) StartPendingReplay(ctx context.Context) (wait func()) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		running := map[*storage.DB]context.CancelFunc{}
		defer func() {
			for _, cancel := range running {
				cancel()
			}
		}()
		reconcile := func() {
			active := h.mgr.ActiveDBs(ctx)
			current := make(map[*storage.DB]bool, len(active))
			for _, db := range active {
				current[db] = true
				if _, ok := running[db]; ok {
					continue
				}
				tctx, cancel := context.WithCancel(ctx)
				running[db] = cancel
				wg.Add(1)
				go func() {
					defer wg.Done()
					h.replayTenantLoop(tctx, db)
				}()
			}
			for db, cancel := range running {
				if !current[db] {
					cancel()
					delete(running, db)
				}
			}
		}
		reconcile()
		t := time.NewTicker(replaySupervisorTick)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				reconcile()
			}
		}
	}()
	return wg.Wait
}

func (h *Handler) replayTenantLoop(ctx context.Context, db *storage.DB) {
	interval := h.replayInterval
	if interval <= 0 {
		interval = pendingReplayInterval
	}
	// The first pass runs shortly after start so records stranded by a restart
	// recover promptly (as the old startup recovery did); later passes use the
	// full interval with +-25% jitter so tenants do not replay in lockstep.
	first := true
	for {
		d := interval*3/4 + time.Duration(rand.Int63n(int64(interval/2)+1))
		if first {
			d = time.Duration(rand.Int63n(int64(interval/9) + 1))
			first = false
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(d):
		}
		h.replayPending(ctx, db)
	}
}

// replayPending pages through pending records older than the grace period and
// processes each on the tenant lane, waiting for a page to finish before
// reading the next. It returns the number of records it queued.
func (h *Handler) replayPending(ctx context.Context, db *storage.DB) int {
	grace := h.replayGrace
	if grace < 0 {
		grace = pendingReplayGrace
	}
	cutoff := time.Now().Add(-grace)
	// A crash after a period commit leaves its balance obligation in the
	// durable journal; every replay pass drains it first.
	h.drainSleepBalances(db)
	var afterID int64
	queued := 0
	for ctx.Err() == nil && !h.closing.Load() {
		records, err := db.PendingHealthRecordsPage(cutoff, afterID, pendingReplayPage)
		if err != nil {
			log.Printf("handler: list pending accepted records: %v", err)
			return queued
		}
		var wg sync.WaitGroup
		for _, record := range records {
			afterID = record.ID
			wg.Add(1)
			if !h.enqueueRecord(db, record.ID, wg.Done,
				h.processRecordJob(db, record.ID, []byte(record.Payload), record.ProcessingKind, syncPart{}, true)) {
				wg.Done() // already queued or running
				continue
			}
			queued++
		}
		wg.Wait()
		if len(records) < pendingReplayPage {
			return queued
		}
	}
	return queued
}

// Shutdown stops session timers, flushes their accepted work, and waits for
// the bounded processing queue. Raw payloads are already durable before a
// request receives 200, so a deadline only postpones derived-cache work.
func (h *Handler) Shutdown(ctx context.Context) error {
	h.closing.Store(true)
	if err := h.waitForIngestJobs(ctx); err != nil {
		return err
	}
	h.sessMu.Lock()
	var sessions []*syncSession
	for key, session := range h.sessions {
		if session.timer.Stop() {
			h.timersWG.Done()
		}
		delete(h.sessions, key)
		sessions = append(sessions, session)
	}
	h.sessMu.Unlock()
	for _, session := range sessions {
		h.enqueue(session.db, func() { h.flushSyncSession(session) })
	}
	h.timersWG.Wait()
	return h.waitForIngestJobs(ctx)
}

func (h *Handler) waitForIngestJobs(ctx context.Context) error {
	done := make(chan struct{})
	go func() { h.jobsWG.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *Handler) flushDates(db *storage.DB, dates []string, recomputeReadiness, history bool) {
	if len(dates) == 0 {
		return
	}
	if history {
		h.notifyHistoryDates(db, dates)
		return
	}
	ready := h.refreshIngestDates(db, dates, recomputeReadiness)
	h.notifyData(db, dates, ready, false)
}

// notifyHistoryDates hands history dates to the downstream refresh without
// the inline aggregate and readiness-suffix refresh. The point writes already
// marked the dates dirty in the durable cache journal; ready=false makes the
// coordinator rebuild them, and its historical repair limit (one pass with
// dates older than 30 days per ten minutes) then bounds the expensive work.
// A replay of many pending history receipts therefore never recomputes the
// readiness suffix once per receipt under the cache lock.
func (h *Handler) notifyHistoryDates(db *storage.DB, dates []string) {
	if len(dates) == 0 {
		return
	}
	h.notifyData(db, dates, false, true)
}

// notifyData hands affected dates to the downstream refresh. History
// receipts use onHistoryData, which never triggers notifications.
func (h *Handler) notifyData(db *storage.DB, dates []string, ready, history bool) {
	if history && h.onHistoryData != nil {
		h.onHistoryData(db, dates, ready)
		return
	}
	if h.onNewData != nil {
		h.onNewData(db, dates, ready)
	}
}

// drainSleepBalances recomputes the sleep balance windows owed by committed
// periods. A failure keeps the durable journal for the next drain.
func (h *Handler) drainSleepBalances(db *storage.DB) {
	if h.reconcileSleepBalances == nil || db == nil {
		return
	}
	if err := h.reconcileSleepBalances(db); err != nil {
		log.Printf("ingest: sleep balance recomputation deferred: %v", err)
	}
}

func (h *Handler) refreshIngestDates(db *storage.DB, dates []string, recomputeReadiness bool) bool {
	started := time.Now()
	err := h.refreshCache(db, dates, recomputeReadiness)
	log.Printf("ingest stage=inline_cache dates=%d duration=%s success=%t", len(dates), time.Since(started), err == nil)
	if err != nil {
		log.Printf("ingest: inline cache refresh failed; scheduling recovery: %v", err)
	}
	return err == nil
}

func (h *Handler) flushSyncSession(session *syncSession) {
	dates := make([]string, 0, len(session.dates))
	var historyDates []string
	var dirty, overlap []string
	for date, needsRefresh := range session.dates {
		if !session.regular[date] {
			// Only history chunks touched this date: no inline refresh and
			// never the notifying (report, check-in, push) path.
			historyDates = append(historyDates, date)
			continue
		}
		dates = append(dates, date)
		if needsRefresh {
			dirty = append(dirty, date)
			if session.cachedDates[date] {
				overlap = append(overlap, date)
			}
		}
	}
	var readinessFrom string
	if len(overlap) != 0 {
		current, err := session.db.AppliedIngestCacheDates(overlap)
		if err == nil {
			for _, date := range overlap {
				if current[date] && session.pendingScores[date] &&
					(readinessFrom == "" || date < readinessFrom) {
					readinessFrom = date
				}
			}
			dirty = slices.DeleteFunc(dirty, func(date string) bool { return current[date] })
		}
	}
	// A dirty aggregate refresh already recomputes the readiness suffix.
	// If readiness must start earlier, refresh only the scores in a single
	// pass after all remaining aggregate writes have completed.
	if len(dirty) != 0 && readinessFrom != "" {
		earliestDirty := slices.Min(dirty)
		if earliestDirty <= readinessFrom {
			readinessFrom = ""
		}
	}
	ready := len(dirty) == 0 || h.refreshIngestDates(session.db, dirty, session.scoreMetricChanged && readinessFrom == "")
	if ready && readinessFrom != "" {
		if err := session.db.RefreshIngestReadinessSince(readinessFrom); err != nil {
			log.Printf("ingest: readiness refresh failed; scheduling recovery: %v", err)
			ready = false
		}
	}
	h.drainSleepBalances(session.db)
	slices.Sort(historyDates)
	h.notifyHistoryDates(session.db, historyDates)
	if len(dates) > 0 {
		h.notifyData(session.db, dates, ready, false)
	}
}

// finalizeChunk tracks ordinary chunks whose cache writes are deferred.
func (h *Handler) finalizeChunk(part syncPart, db *storage.DB, dates []string, scoreAffected bool) {
	h.finishSyncChunk(part, db, dates, scoreAffected, false)
}

// finishCandidateChunk is finishSyncChunk for the mixed candidate intake,
// whose receipts never carry a chunk number or the history marker.
func (h *Handler) finishCandidateChunk(session storage.IngestSyncSession, db *storage.DB, dates []string, scoreAffected bool) {
	h.finishSyncChunk(syncPart{ID: session.ID, Total: session.Total}, db, dates, scoreAffected, true)
}

// rememberClosedLocked keeps a flushed session's chunk set (sessMu held).
func (h *Handler) rememberClosedLocked(key syncSessionKey, session *syncSession) {
	if session.total <= 0 {
		return
	}
	if h.closed == nil {
		h.closed = make(map[syncSessionKey]closedSession)
	}
	now := time.Now()
	for k, c := range h.closed {
		if now.Sub(c.at) > closedSessionRetention {
			delete(h.closed, k)
		}
	}
	if len(h.closed) >= maxClosedSessions {
		var oldestKey syncSessionKey
		var oldest time.Time
		for k, c := range h.closed {
			if oldest.IsZero() || c.at.Before(oldest) {
				oldestKey, oldest = k, c.at
			}
		}
		delete(h.closed, oldestKey)
	}
	h.closed[key] = closedSession{chunks: session.chunks, unnumbered: session.unnumbered, total: session.total, at: now}
}

// finishSyncChunk unites ordinary and already aggregated mixed parts. Only
// the completed session (or its existing timeout) notifies downstream readers.
func (h *Handler) finishSyncChunk(part syncPart, db *storage.DB, dates []string, scoreAffected, cached bool) {
	if part.ID == "" && !cached {
		h.drainSleepBalances(db)
		h.flushDates(db, dates, scoreAffected, part.History)
		return
	}
	if part.ID == "" {
		h.drainSleepBalances(db)
		if len(dates) > 0 {
			h.notifyData(db, dates, true, part.History)
		}
		return
	}

	key := syncSessionKey{db: db, id: part.ID}
	h.sessMu.Lock()
	session, ok := h.sessions[key]
	if !ok {
		session = &syncSession{db: db, total: part.Total, dates: make(map[string]bool),
			cachedDates: make(map[string]bool), pendingScores: make(map[string]bool),
			chunks: make(map[int]struct{}), regular: make(map[string]bool)}
		// A session resumed after a timeout (or a resent final chunk after
		// completion) continues from the chunks already counted.
		if closed, found := h.closed[key]; found {
			for chunk := range closed.chunks {
				session.chunks[chunk] = struct{}{}
			}
			session.unnumbered = closed.unnumbered
			session.total = closed.total
			delete(h.closed, key)
		}
		h.timersWG.Add(1)
		wait := h.sessionWait
		if wait <= 0 {
			wait = sessionTimeout
		}
		session.timer = time.AfterFunc(wait, func() {
			defer h.timersWG.Done()
			h.sessMu.Lock()
			if h.sessions[key] != session {
				h.sessMu.Unlock()
				return
			}
			delete(h.sessions, key)
			h.rememberClosedLocked(key, session)
			h.sessMu.Unlock()
			h.enqueue(session.db, func() { h.flushSyncSession(session) })
		})
		h.sessions[key] = session
	}
	// The latest positive total wins: the client recounts the chunks posted
	// plus those still queued, and the count shrinks when empty chunks are
	// discovered late. A constant total (older clients) behaves as before; a
	// chunk without the header keeps the total already known. A chunk number
	// already counted is a replay of the same bytes, old total included, so
	// its total is ignored.
	replayed := false
	if part.HasChunk {
		_, replayed = session.chunks[part.Chunk]
	}
	if part.Total > 0 && !replayed {
		session.total = part.Total
	}
	// Routing is per date: an ordinary chunk makes only the dates it actually
	// contributed eligible for the notifying path. An ordinary chunk without
	// dates changes nothing, so history dates never reach it by association.
	regular := !part.History
	for _, date := range dates {
		session.dates[date] = session.dates[date] || !cached
		session.cachedDates[date] = session.cachedDates[date] || cached
		session.regular[date] = session.regular[date] || regular
		// An aggregate generation alone never proves that the score was
		// computed after the ordinary score-bearing chunk.
		session.pendingScores[date] = session.pendingScores[date] || (regular && !cached && scoreAffected)
	}
	session.scoreMetricChanged = session.scoreMetricChanged || (regular && !cached && scoreAffected)
	if part.HasChunk {
		session.chunks[part.Chunk] = struct{}{}
	} else {
		session.unnumbered++
	}
	complete := session.total > 0 && session.received() >= session.total
	if complete {
		if session.timer.Stop() {
			h.timersWG.Done()
		}
		delete(h.sessions, key)
		h.rememberClosedLocked(key, session)
	}
	h.sessMu.Unlock()

	if complete {
		h.flushSyncSession(session)
	}
}

func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("/health", h.auth(h.health))
	mux.HandleFunc("/health/hourly", h.auth(h.healthFiltered("sum")))
	mux.HandleFunc("/health/vitals", h.auth(h.healthFiltered("avg")))
	mux.HandleFunc("/health/workouts", h.auth(h.workouts))
}

func readIngestBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxIngestBodyBytes)
	return io.ReadAll(r.Body)
}

func writeIngestReadError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	http.Error(w, "failed to read body", http.StatusBadRequest)
}

// auth resolves the tenant DB from X-API-Key and injects it into the context.
func (h *Handler) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("X-API-Key")
		db, schema, _, ok := h.mgr.DBForAPIKey(r.Context(), key)
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r.WithContext(ctxdb.WithDB(r.Context(), db, schema)))
	}
}

func (h *Handler) health(w http.ResponseWriter, r *http.Request) {
	version, ok := metriccontract.Ingest(w, r)
	if !ok {
		return
	}
	if r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := readIngestBody(w, r)
	if err != nil {
		log.Printf("read body: %v", err)
		writeIngestReadError(w, err)
		return
	}
	defer r.Body.Close()

	if version == metriccontract.Current && validateCurrentMetricPayload(body) != nil {
		http.Error(w, "invalid version 2 health metrics payload", http.StatusBadRequest)
		return
	}

	db := ctxdb.FromContext(r.Context())
	history := isHistorySyncRequest(r)
	kind := "all"
	if history {
		// The marker never touches content_type: the metric grain of every
		// point is derived from content_type alone.
		kind = historyProcessingKind
	}
	rec := storage.Record{
		AutomationName:        r.Header.Get("automation-name"),
		AutomationID:          r.Header.Get("automation-id"),
		AutomationAggregation: r.Header.Get("automation-aggregation"),
		AutomationPeriod:      r.Header.Get("automation-period"),
		SessionID:             r.Header.Get("session-id"),
		ContentType:           metricContentType(r, version),
		Payload:               string(body),
		PendingProcessing:     true,
		ProcessingKind:        kind,
	}

	part := syncPartFromRequest(r)
	part.History = history
	var id int64
	handled := false
	retry, stored := false, false
	if history && part.ID != "" && part.HasChunk {
		// A chunk resent after a lost response keeps its original receipt;
		// lookup and insert are atomic per identity, so overlapping identical
		// POSTs share one receipt. Precedence over live corrections does not
		// depend on it: history never replaces an ordinary receipt's period
		// or night.
		identity := storage.HistoryReceiptIdentity(part.ID, part.Chunk, body)
		id, retry, err = db.InsertHistoryReceipt(r.Context(), rec, identity)
		if err != nil {
			log.Printf("insert history receipt: %v", err)
			http.Error(w, "failed to save record", http.StatusInternalServerError)
			return
		}
		stored = true
	}
	if !history {
		// History uploads never use the sleep candidate intake.
		id, handled = h.acceptSleepCandidateBatch(w, r, db, rec, body)
	}
	if !handled && !stored {
		id, err = db.InsertRaw(rec)
		if err != nil {
			log.Printf("insert raw: %v", err)
			http.Error(w, "failed to save record", http.StatusInternalServerError)
			return
		}
	}
	if id == 0 {
		return // The extension wrote an error response.
	}

	if !history {
		db.MarkLiveUpload(time.Now())
	}
	response := map[string]any{"status": "ok", "id": id}
	if !handled {
		if history {
			response["sync_kind"] = syncKindHistory
		}
		if result := previewSleepPackage(db, body); result != nil {
			response["sleep_package"] = result
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
	if handled {
		return // The durable mixed-batch worker owns processing and retry.
	}

	// A retried chunk is reprocessed as a replay of its original receipt: the
	// point and period writers then never let it replace newer values. An
	// original still queued or running already owns the work.
	h.enqueueRecord(db, id, nil, h.processRecordJob(db, id, body, kind, part, retry))
}

// isHistorySyncRequest reports the deep-history marker. Unknown values are
// ordinary uploads, so an older or newer client never fails on it.
func isHistorySyncRequest(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get(hdrSyncKind)), syncKindHistory)
}

// syncPartFromRequest reads the optional session headers. A missing or
// malformed X-Sync-Chunk keeps the established per-POST counting.
func syncPartFromRequest(r *http.Request) syncPart {
	part := syncPart{ID: r.Header.Get(hdrSyncSession)}
	part.Total, _ = strconv.Atoi(r.Header.Get(hdrSyncSessionTotal))
	if part.Total < 0 {
		part.Total = 0
	}
	if raw := strings.TrimSpace(r.Header.Get(hdrSyncChunk)); raw != "" {
		if chunk, err := strconv.Atoi(raw); err == nil && chunk >= 0 {
			part.Chunk, part.HasChunk = chunk, true
		}
	}
	return part
}

// sleepPackageResult is the optional ingest response field describing the
// sleep balance package of the upload. Status "accepted" means every period
// is valid (the durable write is retried by the server if it fails
// transiently); "rejected" means the whole package was dropped; "partial"
// means some periods were rejected. Rejected dates are recorded on the
// receipt too, so a resent chunk receives the same answer.
type sleepPackageResult struct {
	Status        string   `json:"status"`
	Dates         []string `json:"dates"`
	RejectedDates []string `json:"rejected_dates,omitempty"`
	Reason        string   `json:"reason,omitempty"`
}

// previewSleepPackage runs the same deterministic validation as the worker
// on the sleep part of the upload only. It returns nil when the upload has no
// sleep period package.
func previewSleepPackage(db *storage.DB, body []byte) *sleepPackageResult {
	var p struct {
		Data struct {
			SleepPeriodCoverage    []sleepPeriodCoveragePayload   `json:"sleep_period_coverage"`
			CompletedSleepEpisodes []completedSleepEpisodePayload `json:"completed_sleep_episodes"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &p) != nil || (len(p.Data.SleepPeriodCoverage) == 0 && len(p.Data.CompletedSleepEpisodes) == 0) {
		return nil
	}
	all := rawSleepPackageDates(p.Data.SleepPeriodCoverage, p.Data.CompletedSleepEpisodes)
	result := &sleepPackageResult{Status: "accepted", Dates: all}
	coverage, err := parseSleepPeriodCoverage(p.Data.SleepPeriodCoverage)
	var episodes map[string][]storage.CompletedSleepEpisodeCommitment
	if err == nil {
		episodes, err = parseCompletedSleepEpisodes(p.Data.CompletedSleepEpisodes, coverage)
	}
	if err != nil {
		result.Status, result.RejectedDates, result.Reason = "rejected", all, err.Error()
		return result
	}
	if db == nil {
		return result
	}
	rejected, err := db.ValidateSleepPeriodSnapshots(context.Background(), coverage, episodes)
	if err != nil {
		// The zone-dependent check could not run (transient read failure).
		// That is not a rejection: the worker retries the receipt.
		log.Printf("preview sleep package: %v", err)
		result.Status = "pending"
		return result
	}
	if len(rejected) == 0 {
		return result
	}
	set := make(map[string]bool, len(rejected))
	for date := range rejected {
		set[date] = true
	}
	result.RejectedDates = sortedKeys(set)
	result.Reason = rejected[result.RejectedDates[0]].Error()
	result.Status = "partial"
	if len(rejected) == len(coverage) {
		result.Status = "rejected"
	}
	return result
}

// rawSleepPackageDates lists the well-formed wake dates named by a package,
// for the rejection record of a package the parser dropped as a whole.
func rawSleepPackageDates(periods []sleepPeriodCoveragePayload, episodes []completedSleepEpisodePayload) []string {
	set := map[string]bool{}
	add := func(date string) {
		if parsed, err := time.Parse("2006-01-02", date); err == nil && parsed.Format("2006-01-02") == date {
			set[date] = true
		}
	}
	for _, period := range periods {
		add(period.WakeDate)
	}
	for _, episode := range episodes {
		add(episode.WakeDate)
	}
	return sortedKeys(set)
}

func (h *Handler) healthFiltered(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		version, ok := metriccontract.Ingest(w, r)
		if !ok {
			return
		}
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]string{"status": "ok", "filter": kind})
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		body, err := readIngestBody(w, r)
		if err != nil {
			log.Printf("read body: %v", err)
			writeIngestReadError(w, err)
			return
		}
		defer r.Body.Close()

		if version == metriccontract.Current && validateCurrentMetricPayload(body) != nil {
			http.Error(w, "invalid version 2 health metrics payload", http.StatusBadRequest)
			return
		}

		db := ctxdb.FromContext(r.Context())
		rec := storage.Record{
			AutomationName:        r.Header.Get("automation-name"),
			AutomationID:          r.Header.Get("automation-id"),
			AutomationAggregation: r.Header.Get("automation-aggregation"),
			AutomationPeriod:      r.Header.Get("automation-period"),
			SessionID:             r.Header.Get("session-id"),
			ContentType:           metricContentType(r, version),
			Payload:               string(body),
			PendingProcessing:     true,
			ProcessingKind:        kind,
		}

		id, err := db.InsertRaw(rec)
		if err != nil {
			log.Printf("insert raw: %v", err)
			http.Error(w, "failed to save record", http.StatusInternalServerError)
			return
		}

		db.MarkLiveUpload(time.Now())
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"status": "ok", "id": id, "filter": kind})

		h.enqueueRecord(db, id, nil, h.processRecordJob(db, id, body, kind, syncPartFromRequest(r), false))
	}
}

type payload struct {
	Data struct {
		Metrics []struct {
			Name  string            `json:"name"`
			Units string            `json:"units"`
			Grain string            `json:"grain"`
			Data  []json.RawMessage `json:"data"`
		} `json:"metrics"`
		NightSleepCoverage     []nightSleepCoveragePayload    `json:"night_sleep_coverage"`
		SleepPeriodCoverage    []sleepPeriodCoveragePayload   `json:"sleep_period_coverage"`
		CompletedSleepEpisodes []completedSleepEpisodePayload `json:"completed_sleep_episodes"`
		MetricSources          json.RawMessage                `json:"metric_sources"`
	} `json:"data"`
}

// nightSleepCoveragePayload is a controlled-adapter contract. `metric_date`
// must name the exact night_sleep_total point in the same payload; the server
// derives the canonical input hash and never trusts a vendor "closed night"
// flag that is not tied to a covered interval and sync generation.
type nightSleepCoveragePayload struct {
	WakeDate             string `json:"wake_date"`
	MetricDate           string `json:"metric_date"`
	Source               string `json:"source"`
	SourceEpoch          string `json:"source_epoch"`
	CaptureCompleteness  string `json:"capture_completeness"`
	CoverageGeneration   string `json:"sync_generation"`
	CoveredIntervalStart string `json:"covered_interval_start"`
	CoveredIntervalEnd   string `json:"covered_interval_end"`
}

// sleepPeriodCoveragePayload closes one complete tenant-local noon-to-noon
// accounting window. It is intentionally not tied to a particular wearable
// source or metric point: an empty complete period means no observed sleep,
// while an absent period remains unknown.
type sleepPeriodCoveragePayload struct {
	WakeDate             string `json:"wake_date"`
	SourceEpoch          string `json:"source_epoch"`
	CaptureCompleteness  string `json:"capture_completeness"`
	CoverageGeneration   string `json:"sync_generation"`
	CoveredIntervalStart string `json:"covered_interval_start"`
	CoveredIntervalEnd   string `json:"covered_interval_end"`
}

// completedSleepEpisodePayload carries an exact, source-selected asleep
// interval. The server derives its identity/hash and accepts it only beside
// the same payload's complete period coverage, never as a free-standing
// client assertion.
type completedSleepEpisodePayload struct {
	WakeDate           string `json:"wake_date"`
	Start              string `json:"start"`
	End                string `json:"end"`
	Source             string `json:"source"`
	SourceEpoch        string `json:"source_epoch"`
	CoverageGeneration string `json:"sync_generation"`
}

type parsedMetricPayload struct {
	// RejectedSleepDates names the wake dates of a sleep period package the
	// parser dropped as a whole (set together with SleepPeriodCoverageErr).
	RejectedSleepDates     []string
	Points                 []storage.MetricPoint
	NightSleepCoverage     []storage.NightSleepCoverageCommitment
	NightSleepCoverageErr  []error
	SleepPeriodCoverage    []storage.SleepPeriodCoverageCommitment
	SleepPeriodCoverageErr []error
	CompletedSleepEpisodes map[string][]storage.CompletedSleepEpisodeCommitment
	MetricSources          []storage.MetricSource
}

type basePoint struct {
	Date   string `json:"date"`
	Source string `json:"source"`
}

func parseMetricPoints(body []byte) ([]storage.MetricPoint, error) {
	parsed, err := parseMetricPayload(body)
	if err != nil {
		return nil, err
	}
	return parsed.Points, nil
}

func parseMetricPayload(body []byte) (parsedMetricPayload, error) {
	var p payload
	if err := json.Unmarshal(body, &p); err != nil {
		return parsedMetricPayload{}, err
	}
	var points []storage.MetricPoint
	for _, m := range p.Data.Metrics {
		for _, raw := range m.Data {
			points = append(points, extractPoints(m.Name, m.Units, raw)...)
		}
	}
	periodCoverage, periodErr := parseSleepPeriodCoverage(p.Data.SleepPeriodCoverage)
	periodCoverageErrs := make([]error, 0, 1)
	episodes := make(map[string][]storage.CompletedSleepEpisodeCommitment)
	if periodErr != nil {
		periodCoverageErrs = append(periodCoverageErrs, periodErr)
	} else {
		var episodesErr error
		episodes, episodesErr = parseCompletedSleepEpisodes(p.Data.CompletedSleepEpisodes, periodCoverage)
		if episodesErr != nil {
			// A rejected episode must not be turned into an empty complete
			// period: that could erase a prior valid snapshot on reconciliation.
			periodCoverage = nil
			episodes = make(map[string][]storage.CompletedSleepEpisodeCommitment)
			periodCoverageErrs = append(periodCoverageErrs, episodesErr)
		}
	}
	// A night total larger than the time its own source's episodes cover
	// double-counts overlapping samples (Zepp Life writes repeated layers). The
	// episodes are intervals and cannot double-count, so they bound the total.
	points = filterImpossible(capNightTotalsByEpisodes(points, episodes))
	coverage, coverageErrs := parseNightSleepCoverage(p.Data.NightSleepCoverage)
	validCoverage := make([]storage.NightSleepCoverageCommitment, 0, len(coverage))
	for _, commitment := range coverage {
		if !containsCommittedNightPoint(points, commitment) {
			coverageErrs = append(coverageErrs, fmt.Errorf("night sleep coverage does not bind to an exact night_sleep_total point"))
			continue
		}
		// Keep only independently valid metadata. Raw metrics remain the
		// accepted record's durable payload even if this optional derived
		// attestation is malformed or does not bind exactly.
		validCoverage = append(validCoverage, commitment)
	}
	var rejectedDates []string
	if len(periodCoverageErrs) != 0 {
		rejectedDates = rawSleepPackageDates(p.Data.SleepPeriodCoverage, p.Data.CompletedSleepEpisodes)
	}
	return parsedMetricPayload{
		RejectedSleepDates: rejectedDates,
		Points:             points, NightSleepCoverage: validCoverage, NightSleepCoverageErr: coverageErrs,
		SleepPeriodCoverage: periodCoverage, SleepPeriodCoverageErr: periodCoverageErrs,
		CompletedSleepEpisodes: episodes,
		MetricSources:          parseMetricSources(p.Data.MetricSources),
	}, nil
}

// maxMetricSources bounds the optional source list of one upload.
const maxMetricSources = 64

// parseMetricSources reads the optional device description of the upload's
// sources. It only improves source selection, so a malformed list or entry is
// dropped and never costs the upload its points.
func parseMetricSources(raw json.RawMessage) []storage.MetricSource {
	var entries []json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &entries) != nil {
		return nil
	}
	var out []storage.MetricSource
	for _, entry := range entries[:min(len(entries), maxMetricSources)] {
		var item struct {
			Source      string `json:"source"`
			Bundle      string `json:"source_bundle"`
			ProductType string `json:"source_product_type"`
		}
		if json.Unmarshal(entry, &item) != nil {
			continue
		}
		// The name is the key of the points and is kept byte for byte.
		source := storage.MetricSource{Name: item.Source, Bundle: sourceField(item.Bundle), ProductType: sourceField(item.ProductType)}
		if source.Name == "" || len(source.Name) > 512 || strings.ContainsRune(source.Name, 0) ||
			source.Bundle == "" && source.ProductType == "" || slices.Contains(out, source) {
			continue
		}
		out = append(out, source)
	}
	return out
}

// sourceField returns a trimmed device field, or "" when it is too long or
// has control characters.
func sourceField(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 128 || strings.ContainsFunc(value, unicode.IsControl) {
		return ""
	}
	return value
}

// capNightTotalsByEpisodes lowers a night_sleep_total point to the union of
// the same source's completed episodes for its wake date when the point is
// larger. A total at or below the union (awake time inside an episode) and a
// night without episodes from that source are kept as sent.
func capNightTotalsByEpisodes(points []storage.MetricPoint, episodes map[string][]storage.CompletedSleepEpisodeCommitment) []storage.MetricPoint {
	if len(episodes) == 0 {
		return points
	}
	for i := range points {
		pt := &points[i]
		if pt.MetricName != "night_sleep_total" || len(pt.Date) < 10 {
			continue
		}
		var spans [][2]time.Time
		for _, e := range episodes[pt.Date[:10]] {
			if e.Source == pt.Source && e.End.After(e.Start) {
				spans = append(spans, [2]time.Time{e.Start, e.End})
			}
		}
		if len(spans) == 0 {
			continue
		}
		sort.Slice(spans, func(a, b int) bool { return spans[a][0].Before(spans[b][0]) })
		var covered time.Duration
		cur := spans[0]
		for _, sp := range spans[1:] {
			if !sp[0].After(cur[1]) {
				if sp[1].After(cur[1]) {
					cur[1] = sp[1]
				}
				continue
			}
			covered += cur[1].Sub(cur[0])
			cur = sp
		}
		covered += cur[1].Sub(cur[0])
		if hours := covered.Hours(); pt.Qty > hours {
			log.Printf("[QUALITY] cap night_sleep_total %.2f→%.2f h (source=%q date=%q): episodes cover less", pt.Qty, hours, pt.Source, pt.Date)
			pt.Qty = hours
		}
	}
	return points
}

func parseNightSleepCoverage(raw []nightSleepCoveragePayload) ([]storage.NightSleepCoverageCommitment, []error) {
	commitments := make([]storage.NightSleepCoverageCommitment, 0, len(raw))
	warnings := make([]error, 0)
	for _, item := range raw {
		if _, err := time.Parse("2006-01-02", item.WakeDate); err != nil {
			warnings = append(warnings, fmt.Errorf("night sleep coverage wake date: %w", err))
			continue
		}
		if strings.TrimSpace(item.MetricDate) == "" || strings.TrimSpace(item.Source) == "" ||
			strings.TrimSpace(item.SourceEpoch) == "" || strings.TrimSpace(item.CoverageGeneration) == "" {
			warnings = append(warnings, fmt.Errorf("night sleep coverage requires metric date, source, source epoch, and sync generation"))
			continue
		}
		start, err := time.Parse(time.RFC3339, item.CoveredIntervalStart)
		if err != nil {
			warnings = append(warnings, fmt.Errorf("night sleep coverage start: %w", err))
			continue
		}
		end, err := time.Parse(time.RFC3339, item.CoveredIntervalEnd)
		if err != nil {
			warnings = append(warnings, fmt.Errorf("night sleep coverage end: %w", err))
			continue
		}
		if item.CaptureCompleteness != health.NightCaptureComplete && item.CaptureCompleteness != health.NightCapturePartial {
			warnings = append(warnings, fmt.Errorf("night sleep coverage has invalid completeness %q", item.CaptureCompleteness))
			continue
		}
		if !end.After(start) {
			warnings = append(warnings, fmt.Errorf("night sleep coverage interval must be positive"))
			continue
		}
		material := strings.Join([]string{item.WakeDate, item.MetricDate, item.Source, item.SourceEpoch, item.CaptureCompleteness, item.CoverageGeneration, start.UTC().Format(time.RFC3339Nano), end.UTC().Format(time.RFC3339Nano)}, "\x1f")
		commitments = append(commitments, storage.NightSleepCoverageCommitment{
			WakeDate: item.WakeDate, MetricDate: item.MetricDate, Source: item.Source, SourceEpoch: item.SourceEpoch,
			CaptureCompleteness: item.CaptureCompleteness, CoverageGeneration: item.CoverageGeneration,
			CoveredIntervalStart: start, CoveredIntervalEnd: end, ObservedAt: time.Now().UTC(),
			InputHash: fmt.Sprintf("%x", sha256.Sum256([]byte(material))),
		})
	}
	return commitments, warnings
}

func containsCommittedNightPoint(points []storage.MetricPoint, commitment storage.NightSleepCoverageCommitment) bool {
	for _, point := range points {
		if point.MetricName == "night_sleep_total" && point.Date == commitment.MetricDate && point.Source == commitment.Source {
			return true
		}
	}
	return false
}

func parseSleepPeriodCoverage(raw []sleepPeriodCoveragePayload) ([]storage.SleepPeriodCoverageCommitment, error) {
	commitments := make([]storage.SleepPeriodCoverageCommitment, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		if _, err := time.Parse("2006-01-02", item.WakeDate); err != nil {
			return nil, fmt.Errorf("sleep period coverage wake date: %w", err)
		}
		if _, duplicate := seen[item.WakeDate]; duplicate {
			return nil, fmt.Errorf("duplicate sleep period coverage for %s", item.WakeDate)
		}
		if strings.TrimSpace(item.SourceEpoch) == "" || strings.TrimSpace(item.CoverageGeneration) == "" {
			return nil, fmt.Errorf("sleep period coverage requires source epoch and sync generation")
		}
		if item.CaptureCompleteness != health.SleepBalanceCoverageComplete {
			return nil, fmt.Errorf("sleep period coverage must be complete")
		}
		start, err := time.Parse(time.RFC3339, item.CoveredIntervalStart)
		if err != nil {
			return nil, fmt.Errorf("sleep period coverage start: %w", err)
		}
		end, err := time.Parse(time.RFC3339, item.CoveredIntervalEnd)
		if err != nil {
			return nil, fmt.Errorf("sleep period coverage end: %w", err)
		}
		if !end.After(start) {
			return nil, fmt.Errorf("sleep period coverage interval must be positive")
		}
		material := strings.Join([]string{item.WakeDate, item.SourceEpoch, item.CaptureCompleteness, item.CoverageGeneration, start.UTC().Format(time.RFC3339Nano), end.UTC().Format(time.RFC3339Nano)}, "\x1f")
		commitments = append(commitments, storage.SleepPeriodCoverageCommitment{
			WakeDate: item.WakeDate, SourceEpoch: item.SourceEpoch, CaptureCompleteness: item.CaptureCompleteness,
			CoverageGeneration: item.CoverageGeneration, CoveredIntervalStart: start, CoveredIntervalEnd: end,
			ObservedAt: time.Now().UTC(), InputHash: fmt.Sprintf("%x", sha256.Sum256([]byte(material))),
		})
		seen[item.WakeDate] = struct{}{}
	}
	return commitments, nil
}

func parseCompletedSleepEpisodes(raw []completedSleepEpisodePayload, coverage []storage.SleepPeriodCoverageCommitment) (map[string][]storage.CompletedSleepEpisodeCommitment, error) {
	byWakeDate := make(map[string]storage.SleepPeriodCoverageCommitment, len(coverage))
	for _, item := range coverage {
		byWakeDate[item.WakeDate] = item
	}
	result := make(map[string][]storage.CompletedSleepEpisodeCommitment, len(coverage))
	for _, item := range raw {
		period, found := byWakeDate[item.WakeDate]
		if !found {
			return nil, fmt.Errorf("completed sleep episode has no matching complete period coverage")
		}
		if strings.TrimSpace(item.Source) == "" || strings.TrimSpace(item.SourceEpoch) == "" || strings.TrimSpace(item.CoverageGeneration) == "" {
			return nil, fmt.Errorf("completed sleep episode requires source, source epoch, and sync generation")
		}
		if item.SourceEpoch != period.SourceEpoch || item.CoverageGeneration != period.CoverageGeneration {
			return nil, fmt.Errorf("completed sleep episode does not match period coverage generation")
		}
		start, err := time.Parse(time.RFC3339, item.Start)
		if err != nil {
			return nil, fmt.Errorf("completed sleep episode start: %w", err)
		}
		end, err := time.Parse(time.RFC3339, item.End)
		if err != nil {
			return nil, fmt.Errorf("completed sleep episode end: %w", err)
		}
		material := strings.Join([]string{item.WakeDate, item.Source, item.SourceEpoch, item.CoverageGeneration, start.UTC().Format(time.RFC3339Nano), end.UTC().Format(time.RFC3339Nano)}, "\x1f")
		hash := fmt.Sprintf("%x", sha256.Sum256([]byte(material)))
		result[item.WakeDate] = append(result[item.WakeDate], storage.CompletedSleepEpisodeCommitment{
			EpisodeID: hash, WakeDate: item.WakeDate, Start: start, End: end, Source: item.Source,
			SourceEpoch: item.SourceEpoch, InputHash: hash, CoverageGeneration: item.CoverageGeneration,
			CaptureState: health.SleepBalanceCoverageComplete, DurationAssessment: health.NightDurationPlausible,
			ObservedAt: period.ObservedAt,
		})
	}
	return result, nil
}

// filterImpossible drops points whose values fall outside the configured
// physiological range for the metric (see internal/health/quality.go). Logged
// at WARN so we can spot misbehaving sources, but rate-limited to one line per
// (metric,source) combination per call to avoid log floods on a stuck device.
func filterImpossible(in []storage.MetricPoint) []storage.MetricPoint {
	if len(in) == 0 {
		return in
	}
	out := in[:0]
	logged := map[string]bool{}
	for _, pt := range in {
		if !health.IsImpossible(pt.MetricName, float64(pt.Qty)) {
			out = append(out, pt)
			continue
		}
		key := pt.MetricName + "|" + pt.Source
		if !logged[key] {
			log.Printf("[QUALITY] drop %s=%v (source=%q date=%q): outside physiological range",
				pt.MetricName, pt.Qty, pt.Source, pt.Date)
			logged[key] = true
		}
	}
	return out
}

var metricAliases = map[string]string{
	"weight_body_mass": "body_mass",
}

func extractPoints(metricName, units string, raw json.RawMessage) []storage.MetricPoint {
	if storage.IsReservedMetricKey(metricName) {
		return nil
	}
	if canonical, ok := metricAliases[metricName]; ok {
		metricName = canonical
	}

	var base basePoint
	json.Unmarshal(raw, &base)
	if base.Date == "" {
		return nil
	}

	pt := func(name string, qty float64) storage.MetricPoint {
		return storage.MetricPoint{MetricName: name, Units: units, Date: base.Date, Qty: qty, Source: base.Source}
	}

	switch metricName {
	case "heart_rate":
		var p struct{ Avg float64 }
		if json.Unmarshal(raw, &p) == nil {
			return []storage.MetricPoint{pt(metricName, p.Avg)}
		}
	case "sleep_analysis":
		var p struct {
			Deep       float64 `json:"deep"`
			REM        float64 `json:"rem"`
			Core       float64 `json:"core"`
			Awake      float64 `json:"awake"`
			TotalSleep float64 `json:"totalSleep"`
		}
		if json.Unmarshal(raw, &p) == nil {
			const maxTotal = 12.0
			const maxPhase = 8.0
			p.Deep = capSleep(p.Deep, maxPhase)
			p.REM = capSleep(p.REM, maxPhase)
			p.Core = capSleep(p.Core, maxPhase)
			p.Awake = capSleep(p.Awake, maxPhase)
			p.TotalSleep = capSleep(p.TotalSleep, maxTotal)
			return []storage.MetricPoint{
				{MetricName: "sleep_deep", Units: "hr", Date: base.Date, Qty: p.Deep, Source: base.Source},
				{MetricName: "sleep_rem", Units: "hr", Date: base.Date, Qty: p.REM, Source: base.Source},
				{MetricName: "sleep_core", Units: "hr", Date: base.Date, Qty: p.Core, Source: base.Source},
				{MetricName: "sleep_awake", Units: "hr", Date: base.Date, Qty: p.Awake, Source: base.Source},
				{MetricName: "sleep_total", Units: "hr", Date: base.Date, Qty: p.TotalSleep, Source: base.Source},
			}
		}
	}
	var p struct {
		Qty float64 `json:"qty"`
	}
	json.Unmarshal(raw, &p)
	return []storage.MetricPoint{pt(metricName, p.Qty)}
}

func capSleep(v, max float64) float64 {
	if v < 0 {
		return 0
	}
	if v > max {
		log.Printf("[WARN] sleep value %.2f exceeds cap %.0f h, capping", v, max)
		return max
	}
	return v
}
