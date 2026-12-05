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

	"health-receiver/internal/ctxdb"
	"health-receiver/internal/health"
	"health-receiver/internal/metriccontract"
	"health-receiver/internal/storage"
	"health-receiver/internal/tenants"
)

// Sync session protocol (iOS chunked re-sync):
//
//	X-Sync-Session:        <uuid>   — same on every chunk in the batch
//	X-Sync-Session-Total:  <N>      — total chunks the client will send
//
// Server holds back UpsertRecentCache + onNewData until N chunks land (or the
// session ages out), then runs them ONCE for the union of affected dates.
// Posts WITHOUT these headers behave as before — per-POST cache rebuild —
// keeping the regular incremental syncNow() snappy.
const (
	hdrSyncSession      = "X-Sync-Session"
	hdrSyncSessionTotal = "X-Sync-Session-Total"
	sessionTimeout      = 90 * time.Second
)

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
	received           int
	dates              map[string]bool // true when an ordinary chunk still needs a refresh
	cachedDates        map[string]bool
	pendingScores      map[string]bool
	scoreMetricChanged bool
	timer              *time.Timer
}

// scoreRelevantMetrics lists metrics that feed into the readiness formula.
// Other metrics (step_count, audio exposure, …) don't change readiness — when
// only non-score metrics arrive we skip the recompute pass.
var scoreRelevantMetrics = map[string]bool{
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
	mgr                   *tenants.Manager
	onNewData             func(db *storage.DB, dates []string, cacheReady bool) // reports whether inline cache refresh succeeded
	refreshCache          func(*storage.DB, []string, bool) error
	sleepCandidateBatches bool
	sleepCandidatePrepare bool
	sleepRolloutWake      func() // optional; non-blocking signal after a durable sleep batch commit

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
	sessionWait time.Duration
}

// New constructs a handler. zones may be the zero value (HRZones{}) to leave
// HR-zone columns NULL on workout ingest; configure via HEALTH_HR_ZONES_BPM.
func New(mgr *tenants.Manager, onNewData func(db *storage.DB, dates []string, cacheReady bool), zones health.HRZones) *Handler {
	h := &Handler{
		mgr:            mgr,
		onNewData:      onNewData,
		refreshCache:   (*storage.DB).UpsertRecentCache,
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
	logImplausibleDrops(parsed.ImplausibleDrops)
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
	for _, coverageErr := range parsed.SleepPeriodCoverageErr {
		log.Printf("record %d: ignore invalid sleep period coverage: %v", id, coverageErr)
	}
	// Balance periods are independent from the legacy nightly aggregate. The
	// storage operation replaces a period atomically, so a late correction
	// cannot leave an old nap mixed with a new night. Failures remain best-effort
	// derived-state failures and never turn an accepted upload into a rejection.
	for _, coverage := range parsed.SleepPeriodCoverage {
		changed, err := db.ApplyIngestSleepPeriodSnapshot(context.Background(), id, coverage, parsed.CompletedSleepEpisodes[coverage.WakeDate])
		if err != nil {
			log.Printf("record %d: apply sleep period snapshot: %v", id, err)
			continue
		}
		if !changed {
			continue
		}
		through, err := db.LatestSleepPeriodCoverageDate(context.Background())
		if err != nil || through == "" {
			if err != nil {
				log.Printf("record %d: find latest sleep period coverage: %v", id, err)
			}
			continue
		}
		if err := db.ReconcileSleepDurationBalancesAfter(context.Background(), coverage.WakeDate, through, time.Now()); err != nil {
			log.Printf("record %d: reconcile sleep duration balances: %v", id, err)
		}
	}
	err = db.SetHealthRecordProcessing(id, "complete", nil)
	points, err = acceptedPointsAfterStatusUpdate(id, points, err)
	return points, dates, err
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
	h.enqueueLane(db, job, false)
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
	queued := h.enqueueLane(db, func() {
		defer h.inflight.Delete(key)
		if done != nil {
			defer done()
		}
		job()
	}, true)
	if !queued {
		h.inflight.Delete(key)
		log.Printf("record %d: tenant ingest lane unavailable (full or closing); left pending for replay", id)
	}
	return queued
}

// processRecordJob is the shared worker body for an accepted record: process,
// then hand the dates to the normal post-ingest refresh path.
func (h *Handler) processRecordJob(db *storage.DB, id int64, body []byte, kind, sessionID string, sessionTotal int, replay bool) func() {
	return func() {
		points, dates, err := h.processAcceptedRecord(db, id, body, kind, replay)
		if err != nil {
			log.Printf("record %d: process accepted payload: %v", id, err)
			return
		}
		log.Printf("record %d: saved %d points (kind %s)", id, len(points), kind)
		h.finalizeChunk(sessionID, sessionTotal, db, dates, affectsReadiness(points))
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
				h.processRecordJob(db, record.ID, []byte(record.Payload), record.ProcessingKind, "", 0, true)) {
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

func (h *Handler) flushDates(db *storage.DB, dates []string, recomputeReadiness bool) {
	if len(dates) == 0 {
		return
	}
	ready := h.refreshIngestDates(db, dates, recomputeReadiness)
	if h.onNewData != nil {
		h.onNewData(db, dates, ready)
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
	var dirty, overlap []string
	for date, needsRefresh := range session.dates {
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
	if len(dates) > 0 && h.onNewData != nil {
		h.onNewData(session.db, dates, ready)
	}
}

// finalizeChunk tracks ordinary chunks whose cache writes are deferred.
func (h *Handler) finalizeChunk(sessionID string, total int, db *storage.DB, dates []string, scoreAffected bool) {
	h.finishSyncChunk(storage.IngestSyncSession{ID: sessionID, Total: total}, db, dates, scoreAffected, false)
}

// finishSyncChunk unites ordinary and already aggregated mixed parts. Only
// the completed session (or its existing timeout) notifies downstream readers.
func (h *Handler) finishSyncChunk(part storage.IngestSyncSession, db *storage.DB, dates []string, scoreAffected, cached bool) {
	if part.ID == "" && !cached {
		h.flushDates(db, dates, scoreAffected)
		return
	}
	if part.ID == "" {
		if len(dates) > 0 && h.onNewData != nil {
			h.onNewData(db, dates, true)
		}
		return
	}

	key := syncSessionKey{db: db, id: part.ID}
	h.sessMu.Lock()
	session, ok := h.sessions[key]
	if !ok {
		session = &syncSession{db: db, total: part.Total, dates: make(map[string]bool),
			cachedDates: make(map[string]bool), pendingScores: make(map[string]bool)}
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
			h.sessMu.Unlock()
			h.enqueue(session.db, func() { h.flushSyncSession(session) })
		})
		h.sessions[key] = session
	}
	for _, date := range dates {
		session.dates[date] = session.dates[date] || !cached
		session.cachedDates[date] = session.cachedDates[date] || cached
		// An aggregate generation alone never proves that the score was
		// computed after the ordinary score-bearing chunk.
		session.pendingScores[date] = session.pendingScores[date] || (!cached && scoreAffected)
	}
	session.scoreMetricChanged = session.scoreMetricChanged || (!cached && scoreAffected)
	session.received++
	complete := session.total > 0 && session.received >= session.total
	if complete {
		if session.timer.Stop() {
			h.timersWG.Done()
		}
		delete(h.sessions, key)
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
	rec := storage.Record{
		AutomationName:        r.Header.Get("automation-name"),
		AutomationID:          r.Header.Get("automation-id"),
		AutomationAggregation: r.Header.Get("automation-aggregation"),
		AutomationPeriod:      r.Header.Get("automation-period"),
		SessionID:             r.Header.Get("session-id"),
		ContentType:           metricContentType(r, version),
		Payload:               string(body),
		PendingProcessing:     true,
		ProcessingKind:        "all",
	}

	id, handled := h.acceptSleepCandidateBatch(w, r, db, rec, body)
	if !handled {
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

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"status": "ok", "id": id})
	if handled {
		return // The durable mixed-batch worker owns processing and retry.
	}

	sessionID := r.Header.Get(hdrSyncSession)
	sessionTotal, _ := strconv.Atoi(r.Header.Get(hdrSyncSessionTotal))

	h.enqueueRecord(db, id, nil, h.processRecordJob(db, id, body, "all", sessionID, sessionTotal, false))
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

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"status": "ok", "id": id, "filter": kind})

		sessionID := r.Header.Get(hdrSyncSession)
		sessionTotal, _ := strconv.Atoi(r.Header.Get(hdrSyncSessionTotal))

		h.enqueueRecord(db, id, nil, h.processRecordJob(db, id, body, kind, sessionID, sessionTotal, false))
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
	Points                 []storage.MetricPoint
	NightSleepCoverage     []storage.NightSleepCoverageCommitment
	NightSleepCoverageErr  []error
	SleepPeriodCoverage    []storage.SleepPeriodCoverageCommitment
	SleepPeriodCoverageErr []error
	CompletedSleepEpisodes map[string][]storage.CompletedSleepEpisodeCommitment
	// ImplausibleDrops is reported by the parser and logged once, where the
	// record is stored. Intake and worker validation parse the same body again
	// and must not log it.
	ImplausibleDrops implausibleDrops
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
	droppedPoints := map[string]int{}
	for _, m := range p.Data.Metrics {
		for _, raw := range m.Data {
			points = append(points, filterImplausibleDates(filterImpossible(extractPoints(m.Name, m.Units, raw)), droppedPoints)...)
		}
	}
	nightsDropped, periodsDropped, episodesDropped := dropImplausibleSleepCoverage(&p)
	drops := implausibleDrops{points: droppedPoints, nights: nightsDropped, periods: periodsDropped, episodes: episodesDropped}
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
	return parsedMetricPayload{
		Points: points, NightSleepCoverage: validCoverage, NightSleepCoverageErr: coverageErrs,
		SleepPeriodCoverage: periodCoverage, SleepPeriodCoverageErr: periodCoverageErrs,
		CompletedSleepEpisodes: episodes,
		ImplausibleDrops:       drops,
	}, nil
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

// dropImplausibleSleepCoverage applies the same date cutoff to the sleep
// coverage commitments and completed episodes of one upload. Coverage with a
// wake date before storage.EarliestPlausibleHealthDate would otherwise make
// balance reconciliation walk every day since then. Valid entries are kept.
//
// It returns the number of dropped night coverage items, period items and
// episodes, for the single per-request summary line.
func dropImplausibleSleepCoverage(p *payload) (nights, periodsDropped, episodesDropped int) {
	// wake_date is a pure date and must be an exact calendar date to be judged;
	// metric_date is a timestamp and keeps the prefix rule. Anything else falls
	// through to strict validation instead of being dropped silently.
	before := storage.IsBeforeEarliestPlausibleHealthDate
	beforeDay := storage.IsBeforeEarliestPlausibleHealthDay
	night := p.Data.NightSleepCoverage[:0:0]
	for _, item := range p.Data.NightSleepCoverage {
		if beforeDay(item.WakeDate) || before(item.MetricDate) {
			nights++
			continue
		}
		night = append(night, item)
	}
	p.Data.NightSleepCoverage = night
	periods := p.Data.SleepPeriodCoverage[:0:0]
	// An episode binds to a period by wake date, source epoch and sync
	// generation (parseCompletedSleepEpisodes). The key mirrors all three.
	// A struct key compares the fields exactly; a joined string could collide
	// on a separator that JSON allows inside client text.
	type periodBinding struct{ wake, epoch, generation string }
	bindingKey := func(wake, epoch, generation string) periodBinding {
		return periodBinding{wake, epoch, generation}
	}
	droppedPeriods := map[periodBinding]bool{}
	for _, item := range p.Data.SleepPeriodCoverage {
		if beforeDay(item.WakeDate) {
			droppedPeriods[bindingKey(item.WakeDate, item.SourceEpoch, item.CoverageGeneration)] = true
			periodsDropped++
			continue
		}
		periods = append(periods, item)
	}
	p.Data.SleepPeriodCoverage = periods
	episodes := p.Data.CompletedSleepEpisodes[:0:0]
	for _, item := range p.Data.CompletedSleepEpisodes {
		// An episode leaves only together with the epoch period it provably
		// belongs to: same wake date, source epoch and sync generation. Anything
		// else stays so the existing validation rejects the sleep-period block;
		// silently dropping it would turn a valid period into an empty one and
		// erase its saved episodes.
		if beforeDay(item.WakeDate) && droppedPeriods[bindingKey(item.WakeDate, item.SourceEpoch, item.CoverageGeneration)] {
			episodesDropped++
			continue
		}
		episodes = append(episodes, item)
	}
	p.Data.CompletedSleepEpisodes = episodes
	return nights, periodsDropped, episodesDropped
}

// implausibleDrops counts what one payload lost to the date cutoff. Points are
// keyed by a fixed label (see dropMetricLabel), never by client text.
type implausibleDrops struct {
	points                    map[string]int
	nights, periods, episodes int
}

// dropMetricLabel returns the metric name when the server knows it and "other"
// for anything else, so client-supplied names never reach the log.
func dropMetricLabel(name string) string {
	if storage.SumMetrics[name] || name == "nap_total" || name == "night_sleep_total" {
		return name
	}
	if _, _, ok := health.QualityRange(name); ok {
		return name
	}
	return "other"
}

// logImplausibleDrops writes one [QUALITY] line when anything was discarded
// before the cutoff. Only fixed labels and counts are logged: unknown metric
// names, sources and raw timestamps are client-supplied text.
func logImplausibleDrops(d implausibleDrops) {
	if len(d.points) == 0 && d.nights == 0 && d.periods == 0 && d.episodes == 0 {
		return
	}
	names := make([]string, 0, len(d.points))
	total := 0
	for name, n := range d.points {
		names = append(names, name)
		total += n
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		parts = append(parts, fmt.Sprintf("%s=%d", name, d.points[name]))
	}
	log.Printf("[QUALITY] dropped before %s: %d points (%s), %d night sleep coverage, %d sleep periods, %d sleep episodes",
		storage.EarliestPlausibleHealthDate, total, strings.Join(parts, ","), d.nights, d.periods, d.episodes)
}

// filterImplausibleDates drops points dated before
// storage.EarliestPlausibleHealthDate (typically a client epoch-zero
// timestamp) without failing the rest of the batch. Only a fully well-formed
// timestamp is judged; a malformed one passes through so the existing
// validation still rejects it.
//
// Discards are counted per metric label into dropped; the caller reports them.
func filterImplausibleDates(in []storage.MetricPoint, dropped map[string]int) []storage.MetricPoint {
	out := in[:0]
	for _, pt := range in {
		if storage.ValidateIngestMetricTime(pt.Date) == nil && storage.IsBeforeEarliestPlausibleHealthDate(pt.Date) {
			dropped[dropMetricLabel(pt.MetricName)]++
			continue
		}
		out = append(out, pt)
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
