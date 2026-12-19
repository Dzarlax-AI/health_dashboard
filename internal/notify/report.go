package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"health-receiver/internal/ai"
	"health-receiver/internal/health"
	"health-receiver/internal/insight"
	"health-receiver/internal/storage"
)

const notificationDeliveryTimeout = 10 * time.Second

// ErrDashboardSnapshotUnavailable causes the scheduler to leave the evening
// delivery unreserved so a later tick can send the completed dashboard.
var ErrDashboardSnapshotUnavailable = errors.New("dashboard snapshot unavailable")

// Config holds the per-weekday report schedule and AI settings.
type Config struct {
	AIConfig storage.AIConfig

	Lang     string
	Timezone string // IANA tz name, e.g. "Europe/Belgrade"; empty = system local

	// Hour (0–23) at which to send the morning sleep report.
	MorningWeekdayHour int
	MorningWeekendHour int

	// Hour (0–23) at which to send the evening day summary.
	EveningWeekdayHour int
	EveningWeekendHour int
	DaytimeEnabled     bool
	DaytimeStartHour   int
	DaytimeEndHour     int

	// Smart-retry deadline. The morning trigger keeps deferring until the
	// wake detector is ready; past this hour it force-sends with the same
	// concise sleep-data caveat used by the regular formatter. Caller is responsible for picking a sensible default
	// (typically MorningHour + 4, floor 11). Zero means "no cap" — use with
	// care; can lead to no morning report on watch-off days.
	MorningCapHour int

	// Adaptive cap from the user's typical wake-time (median over recent
	// days, +60min). When TypicalWakeOK is true these override MorningCapHour
	// so the deadline tracks late-rising days. Populated by the scheduler
	// from storage.TypicalWakeContext (the published insight_day/2 value, else
	// the Go median); zero when neither is known.
	TypicalWakeHour   int
	TypicalWakeMinute int
	TypicalWakeOK     bool

	// Operator is true only for the operator (admin) profile. It gates
	// proactive rules marked OperatorOnly. The zero value is the safe one.
	Operator bool
}

// location returns the configured time.Location, falling back to local.
func (c Config) location() *time.Location {
	if c.Timezone != "" {
		if loc, err := time.LoadLocation(c.Timezone); err == nil {
			return loc
		}
	}
	return time.Local
}

func (c Config) morningHour(wd time.Weekday) int {
	if wd == time.Saturday || wd == time.Sunday {
		return c.MorningWeekendHour
	}
	return c.MorningWeekdayHour
}

func (c Config) eveningHour(wd time.Weekday) int {
	if wd == time.Saturday || wd == time.Sunday {
		return c.EveningWeekendHour
	}
	return c.EveningWeekdayHour
}

// NextMorning returns the next time the morning report should fire (in configured tz).
func (c Config) NextMorning(from time.Time) time.Time {
	loc := c.location()
	now := from.In(loc)
	h := c.morningHour(now.Weekday())
	t := time.Date(now.Year(), now.Month(), now.Day(), h, 0, 0, 0, loc)
	if !t.After(now) {
		t = t.Add(24 * time.Hour)
		t = time.Date(t.Year(), t.Month(), t.Day(), c.morningHour(t.Weekday()), 0, 0, 0, loc)
	}
	return t
}

// MorningCapTime returns the deadline timestamp for today's morning report.
// Past this time the smart-retry loop force-sends. Falls back to a sensible
// default (morning hour + 4, never earlier than 11:00) if MorningCapHour is
// unset, so a brand-new install with no override still has a deadline.
func (c Config) MorningCapTime(now time.Time) time.Time {
	loc := c.location()
	now = now.In(loc)
	return c.computeMorningCap(now, loc)
}

// computeMorningCap resolves the configured or adaptive deadline (shared rule:
// storage.MorningCapTime).
func (c Config) computeMorningCap(now time.Time, loc *time.Location) time.Time {
	return storage.MorningCapTime(storage.MorningCapInputs{
		Loc: loc, WeekdayHour: c.MorningWeekdayHour, WeekendHour: c.MorningWeekendHour, CapHour: c.MorningCapHour,
		TypicalWakeOK: c.TypicalWakeOK, TypicalHour: c.TypicalWakeHour, TypicalMinute: c.TypicalWakeMinute,
	}, now)
}

// MorningNightWaitCap is how long a report that still lacks last night may
// wait: the configured/default cap (morning hour + 4, floor 11:00), ignoring
// the adaptive typical-wake cap, which is typically only about an hour after
// waking and too early for a watch that has not handed the night over yet.
// Never earlier than MorningCapTime.
func (c Config) MorningNightWaitCap(now time.Time) time.Time {
	loc := c.location()
	now = now.In(loc)
	late := storage.MorningCapTime(storage.MorningCapInputs{
		Loc: loc, WeekdayHour: c.MorningWeekdayHour, WeekendHour: c.MorningWeekendHour, CapHour: c.MorningCapHour,
	}, now)
	if cap := c.computeMorningCap(now, loc); cap.After(late) {
		return cap
	}
	return late
}

// NextEvening returns the next time the evening report should fire (in configured tz).
func (c Config) NextEvening(from time.Time) time.Time {
	loc := c.location()
	now := from.In(loc)
	h := c.eveningHour(now.Weekday())
	t := time.Date(now.Year(), now.Month(), now.Day(), h, 0, 0, 0, loc)
	if !t.After(now) {
		t = t.Add(24 * time.Hour)
		t = time.Date(t.Year(), t.Month(), t.Day(), c.eveningHour(t.Weekday()), 0, 0, 0, loc)
	}
	return t
}

// MorningSendOpts configures the morning report send. CheckinExpired is
// retained for compatibility and does not affect report copy.
type MorningSendOpts struct {
	Force          bool
	CheckinExpired bool
	// RequireAI prevents a cache change between scheduler validation and send
	// from turning an AI-ready report into a silent deterministic fallback.
	RequireAI bool
	// AIFallbackReason records the scheduler's bounded wait outcome.
	AIFallbackReason string
}

func prepareMorningReportHistory(db *storage.DB, cfg Config, opts MorningSendOpts) (*storage.ReportHistory, *health.BriefingResponse, map[string]string, health.MorningReportSleep, freshness, string, bool, error) {
	loc := cfg.location()
	now := time.Now()
	today := now.In(loc).Format("2006-01-02")

	status, err := db.ComputeMorningWakeStatus(today, loc, now)
	wakeErr := err
	status, err = resolveMorningWakeStatus(status, err, opts.Force)
	if err != nil {
		return nil, nil, nil, health.MorningReportSleep{}, freshness{}, status.Reason, false, err
	}
	if wakeErr != nil {
		log.Printf("morning report: forced send despite wake detection error: %v", wakeErr)
	}
	if !status.Ready && !opts.Force {
		return nil, nil, nil, health.MorningReportSleep{}, freshness{}, status.Reason, false, nil
	}

	briefing, err := db.GetHealthBriefing(cfg.Lang)
	if err != nil {
		return nil, nil, nil, health.MorningReportSleep{}, freshness{}, status.Reason, false, err
	}
	sleep, aiBlocks, evidenceErr := db.MorningReportEvidence(context.Background(), cfg.AIConfig, cfg.Lang, today, briefing)
	if evidenceErr != nil {
		log.Printf("morning report: evidence unavailable: %v", evidenceErr)
	}
	if opts.RequireAI && cfg.AIConfig.Enabled() && len(aiBlocks) == 0 {
		return nil, nil, nil, health.MorningReportSleep{}, freshness{}, "ai_pending", false, nil
	}
	fresh := computeFreshness(db, time.Now())
	insCtx, insCancel := context.WithTimeout(context.Background(), insightResolveTimeout)
	ins := resolveReportInsight(insCtx, db, cfg, briefing, now, false)
	insCancel()
	msg := formatMorningInsight(briefing, aiBlocks, cfg.Lang, loc, fresh, ins.morningFindings(), sleep)

	decisionID := ""
	if briefing.DailyDecision != nil {
		decisionID = briefing.DailyDecision.ID
	}
	basis := map[string]string{"rule_version": "dashboard-guidance-caps-v1"}
	if briefing.EnergyBank != nil && briefing.EnergyBank.ActionVerdict != health.InsufficientData {
		basis["energy_action"] = briefing.EnergyBank.ActionVerdict
	}
	if briefing.ReadinessServing != nil {
		basis["readiness_status"], basis["readiness_confidence"] = briefing.ReadinessServing.Status, briefing.ReadinessServing.Confidence
	}
	if briefing.IllnessSuspicion != nil {
		basis["illness_confidence"] = briefing.IllnessSuspicion.Confidence
	}
	if briefing.SleepQuality != nil {
		basis["sleep_confidence"] = briefing.SleepQuality.Confidence
	}
	sleepView := buildMorningSleepView(briefing, aiBlocks, &sleep, cfg.Lang)
	analysis := newSleepAnalysisSnapshot(sleep, sleepView.explanation)
	if sleepView.explanationAI {
		analysis.Source = "model"
	}
	snapshot, _ := json.Marshal(map[string]any{"date": briefing.Date, "decision": briefing.DailyDecision, "sleep": sleep, "sleep_analysis": analysis, "readiness_serving": briefing.ReadinessServing, "wake_reason": status.Reason, "guidance_basis": basis, "format_revision": "morning-domains-v2", "insight": ins.delivery(), "conclusion": conclusionKind(briefing)})
	acceptedHashes := map[string]string{}
	if len(aiBlocks) > 0 {
		for name, block := range db.GetAIBlocksFull(today, cfg.Lang) {
			if block != nil && aiBlocks[name] == block.Text {
				acceptedHashes[name] = block.InputsHash
			}
		}
	}
	aiSnapshot := storage.MorningReportAIMetadata(cfg.AIConfig, cfg.Lang, today, briefing, sleep, aiBlocks, acceptedHashes)
	fallbackReason := ""
	if len(aiBlocks) == 0 {
		fallbackReason = opts.AIFallbackReason
		if !cfg.AIConfig.Enabled() {
			fallbackReason = "disabled"
		} else if evidenceErr != nil {
			fallbackReason = "evidence_unavailable"
		} else if fallbackReason == "" {
			fallbackReason = "no_accepted_ai"
		}
	}
	scheduled := cfg.NextMorning(time.Date(now.In(loc).Year(), now.In(loc).Month(), now.In(loc).Day(), 0, 0, 0, 0, loc).Add(-time.Nanosecond))
	history := &storage.ReportHistory{ScheduledAt: &scheduled, Kind: "morning", LocalDate: today, Timezone: loc.String(), Language: cfg.Lang, PlainBody: msg, DecisionID: decisionID, Context: snapshot, AIMetadata: aiSnapshot, FallbackReason: fallbackReason}
	return history, briefing, aiBlocks, sleep, fresh, status.Reason, true, nil
}

// PublishMorningSmartOpts prepares and atomically commits today's morning
// report into report_history and inbox_items.
// Returns (history, inboxID, created, reason, err). When today's morning Inbox
// card already exists, the existing archived report is returned with created=false.
func PublishMorningSmartOpts(db *storage.DB, cfg Config, opts MorningSendOpts) (*storage.ReportHistory, uuid.UUID, bool, string, error) {
	history, briefing, aiBlocks, sleep, fresh, reason, ready, err := prepareMorningReportHistory(db, cfg, opts)
	if err != nil || !ready {
		return nil, uuid.Nil, false, reason, err
	}
	key := "report:morning:" + history.LocalDate
	history.DeliveryKey = &key
	ctx, cancel := context.WithTimeout(context.Background(), notificationDeliveryTimeout)
	inboxID, created, err := db.PublishMorningReportToInbox(ctx, history, false)
	cancel()
	if err != nil {
		return nil, uuid.Nil, false, reason, err
	}
	if created {
		sleepView := buildMorningSleepView(briefing, aiBlocks, &sleep, cfg.Lang)
		evidence := morningEvidenceForReport(briefing, fresh)
		dateMismatch := evidence.Date != "" && evidence.Date != history.LocalDate
		sections := morningAIExplanationSections(aiBlocks, cfg.Lang, history.LocalDate, dateMismatch, fresh)
		log.Printf("morning report: published to inbox id=%s report_id=%s ai_sleep=%v ai_sections=%d", inboxID, history.ID, sleepView.explanationAI, len(sections))
	}
	return history, inboxID, created, reason, nil
}

func resolveMorningWakeStatus(status storage.MorningWakeStatus, err error, force bool) (storage.MorningWakeStatus, error) {
	if err == nil || !force {
		return status, err
	}
	if status.Reason == "" {
		status.Reason = "query_error"
	}
	return status, nil
}

// PublishEveningToInbox atomically archives the evening report in
// report_history + inbox_items (+ APNs push queue on first creation).
func PublishEveningToInbox(ctx context.Context, db *storage.DB, cfg Config) error {
	history, err := buildEveningReportHistory(ctx, db, cfg)
	if err != nil {
		return err
	}
	key := "report:evening:" + history.LocalDate
	history.DeliveryKey = &key
	_, _, err = db.PublishEveningReportToInbox(ctx, history)
	return err
}

func buildEveningReportHistory(ctx context.Context, db *storage.DB, cfg Config) (*storage.ReportHistory, error) {
	briefing, err := db.GetHealthBriefingContext(ctx, cfg.Lang)
	if err != nil {
		return nil, err
	}
	dash, err := db.GetDashboard()
	if err != nil {
		return nil, err
	}
	if dash == nil || dash.CacheState == storage.DashboardCacheStateUnavailable {
		return nil, ErrDashboardSnapshotUnavailable
	}
	fresh := computeFreshness(db, time.Now())
	// The local date and schedule are fixed before the insight lookup, so a
	// slow lookup near midnight cannot move the report to the next day's key.
	localNow := time.Now().In(cfg.location())
	today := localNow.Format("2006-01-02")
	insCtx, insCancel := context.WithTimeout(ctx, insightResolveTimeout)
	ins := resolveReportInsight(insCtx, db, cfg, briefing, localNow, false)
	insCancel()
	// The evening report goes out every evening. New findings are listed when
	// there are any; otherwise it is a short summary of the day's status.
	fallback := formatEvening(briefing, dash, cfg.Lang, cfg.location(), fresh, ins.eveningExtras())
	snapshot, _ := json.Marshal(map[string]any{"date": briefing.Date, "decision": briefing.DailyDecision, "dashboard": dash, "conclusion": conclusionKind(briefing)})
	decisionID := ""
	if briefing.DailyDecision != nil {
		decisionID = briefing.DailyDecision.ID
	}
	scheduled := cfg.NextEvening(time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, cfg.location()).Add(-time.Nanosecond))
	return &storage.ReportHistory{
		ScheduledAt: &scheduled,
		Kind:        "evening",
		LocalDate:   today,
		Timezone:    cfg.location().String(),
		Language:    cfg.Lang,
		PlainBody:   fallback,
		DecisionID:  decisionID,
		Context:     snapshot,
	}, nil
}

// ── helpers ──────────────────────────────────────────────────────────────────

// freshness summarises per-source silence for the report formatter. The
// thresholds and the stale/known decisions are the dbt macro data_freshness_v1
// (sleep 36 h, watch 36 h, phone 24 h); Go only carries the rows and formats
// the age. Computed once per send (one DB query), passed to both formatMorning
// and formatEvening so they don't duplicate the lookup.
type freshness struct {
	// sleep, watch, phone are the whole-hour ages of the last write.
	sleep, watch, phone time.Duration
	// known flags distinguish "no data ever recorded" (e.g. user just signed
	// up) from "data exists but it's old". stale flags are the macro's verdict
	// (an unknown source is stale).
	sleepKnown, watchKnown, phoneKnown   bool
	sleepIsStale, watchIsOff, phoneIsOff bool
}

// computeFreshness reads the macro's verdicts for the three sources that gate
// the morning report's sections. Watch presence is the fresher of HRV and
// resting heart rate; phone presence uses step_count, written by both iPhone
// and Apple Watch.
func computeFreshness(db *storage.DB, now time.Time) freshness {
	return freshnessFrom(db.DataFreshness(now))
}

func freshnessFrom(d storage.DataFreshness) freshness {
	age := func(s storage.SourceFreshness) time.Duration { return time.Duration(s.AgeHours) * time.Hour }
	return freshness{
		sleep: age(d.Sleep), watch: age(d.Watch), phone: age(d.Phone),
		sleepKnown: d.Sleep.Known, watchKnown: d.Watch.Known, phoneKnown: d.Phone.Known,
		sleepIsStale: d.Sleep.Stale, watchIsOff: d.Watch.Stale, phoneIsOff: d.Phone.Stale,
	}
}

func (f freshness) sleepStale() bool { return f.sleepIsStale }
func (f freshness) watchOff() bool   { return f.watchIsOff }
func (f freshness) phoneOff() bool   { return f.phoneIsOff }

// fmtSilence renders a duration as "Nh" or "N days" via the configured lang.
// Switches to days at the 48h mark — "73h ago" reads worse than "3 days ago".
func fmtSilence(d time.Duration, lang string) string {
	h := int(d / time.Hour)
	if h >= 48 {
		return fmt.Sprintf(tr(lang, "tg_dur_days"), h/24)
	}
	if h < 1 {
		h = 1 // round up tiny gaps so banners don't say "0h ago"
	}
	return fmt.Sprintf(tr(lang, "tg_dur_hours"), h)
}

// datedSuffix is " · 6 дек" for a value measured on a day other than today, and
// "" when the value is today's or the day is unknown.
func datedSuffix(lang, day, today string) string {
	if day == "" || day == today {
		return ""
	}
	if short := insight.ShortDate(lang, day); short != "" {
		return " · " + short
	}
	return ""
}

func tr(lang, key string) string {
	if v, ok := health.GetStrings(lang)[key]; ok {
		return v
	}
	if v, ok := health.GetStrings("en")[key]; ok {
		return v
	}
	return key
}

var statusEmoji = map[string]string{
	"good": "🟢",
	"fair": "🟡",
	"low":  "🔴",
}

func headlineEmoji(severity string) string {
	switch severity {
	case "warning":
		return "🚨"
	case "positive":
		return "✅"
	default:
		return "💡"
	}
}

func alertEmoji(severity string) string {
	if severity == "critical" {
		return "🔴"
	}
	return "⚠️"
}

// readinessEmoji maps the score through the readiness band so the emoji and
// the band shown everywhere else cannot disagree.
func readinessEmoji(score int) string {
	switch health.ReadinessBand(score) {
	case "optimal":
		return statusEmoji["good"]
	case "fair":
		return statusEmoji["fair"]
	default:
		return statusEmoji["low"]
	}
}

// staleDays returns how many calendar days ago dataDate is relative to today in loc.
func staleDays(dataDate string, loc *time.Location) int {
	if dataDate == "" {
		return 999
	}
	t, err := time.Parse("2006-01-02", dataDate)
	if err != nil {
		return 0
	}
	now := time.Now().In(loc)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	dataDay := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
	return int(today.Sub(dataDay).Hours() / 24)
}

// isBoringNote suppresses parenthetical notes that just restate "all is normal".
// These add visual noise without information; the section status emoji already
// conveys "fine". Notes carrying numerical signal (digits, ±, %, SD, z=) are
// always kept.
func isBoringNote(note string) bool {
	if note == "" {
		return true
	}
	if strings.ContainsAny(note, "0123456789±%") {
		return false
	}
	low := strings.ToLower(note)
	// Phrases that mean "nothing to flag here" across en/ru/sr.
	boring := []string{
		"stable", "well rested", "consistent with", "good ratio", "healthy range",
		"on par", "meeting the daily",
		"стабильно", "хорош", "соответств", "в рамках", "в пределах нормы", "выполня",
		"stabil", "konzist", "zdrav",
	}
	for _, b := range boring {
		if strings.Contains(low, b) {
			return true
		}
	}
	return false
}

func findSection(b *health.BriefingResponse, key string) *health.BriefingSection {
	for i := range b.Sections {
		if b.Sections[i].Key == key {
			return &b.Sections[i]
		}
	}
	return nil
}

// renderSectionBullets renders the section header + filtered bullet list.
// Rule-based output is the source of truth (medical-literature-backed); the AI
// take, when present, is layered underneath as commentary, not a replacement —
// so a Gemini hallucination can be cross-checked against the bullets above it.
func renderSectionBullets(sb *strings.Builder, sec *health.BriefingSection) {
	if sec == nil {
		return
	}
	fmt.Fprintf(sb, "%s <b>%s</b> — %s\n", statusEmoji[sec.Status], sec.Title, sec.Summary)
	for _, d := range sec.Details {
		fmt.Fprintf(sb, "  • %s: %s", d.Label, d.Value)
		if d.Note != "" && !isBoringNote(d.Note) {
			fmt.Fprintf(sb, " <i>(%s)</i>", d.Note)
		}
		sb.WriteByte('\n')
	}
}

func renderHeadline(sb *strings.Builder, h *health.HeadlineSignal) {
	if h == nil || h.Title == "" {
		return
	}
	// "stable" / "good_recovery" headlines are good news — keep them concise.
	fmt.Fprintf(sb, "%s <b>%s</b>\n", headlineEmoji(h.Severity), h.Title)
	if h.Detail != "" {
		fmt.Fprintf(sb, "<i>%s</i>\n", h.Detail)
	}
	sb.WriteByte('\n')
}

func renderEnergyBank(sb *strings.Builder, b *health.BriefingResponse, lang, today string) {
	eb := b.DisplayEnergyBank()
	if eb == nil || eb.Capacity == 0 {
		// No current bank: the newest known value with its day, never silence.
		if l := b.EnergyLatest; l != nil {
			fmt.Fprintf(sb, "⚡ <b>%s: %s%s</b>\n\n", tr(lang, "tg_energy"),
				fmt.Sprintf(tr(lang, "score_of_100"), int(l.Value)), datedSuffix(lang, l.Date, today))
		}
		return
	}
	if eb.ActionVerdict == health.InsufficientData {
		fmt.Fprintf(sb, "⚡ <b>%s: %s%s</b>\n\n", tr(lang, "tg_energy"), fmt.Sprintf(tr(lang, "score_of_100"), eb.Current), datedSuffix(lang, eb.ValueDate, today))
		return
	}
	dated := datedSuffix(lang, eb.ValueDate, today)
	if l := b.EnergyLatest; eb.ValueDate == "" && l != nil {
		dated = datedSuffix(lang, l.Date, today)
	}
	if conclusionKind(b) != "" {
		// The conclusion carries the one advice of the report: only the number here.
		fmt.Fprintf(sb, "⚡ <b>%s: %s%s</b>\n\n", tr(lang, "tg_energy"), fmt.Sprintf(tr(lang, "score_of_100"), eb.Current), dated)
		return
	}
	verdict := tr(lang, "energy_verdict_"+eb.ActionVerdict)
	if verdict == "energy_verdict_"+eb.ActionVerdict {
		verdict = eb.ActionVerdict // fallback to enum if key missing
	}
	fmt.Fprintf(sb, "⚡ <b>%s: %s</b> — %s\n",
		tr(lang, "tg_energy"), fmt.Sprintf(tr(lang, "score_of_100"), eb.Current)+dated, firstReportText(eb.VerdictLabel, verdict))
	if eb.MorningLevel != nil {
		fmt.Fprintf(sb, "<i>%s</i>\n", fmt.Sprintf(tr(lang, "tg_energy_morning"), *eb.MorningLevel))
	}
	if eb.VerdictReason != "" {
		fmt.Fprintf(sb, "<i>%s</i>\n", eb.VerdictReason)
	}
	sb.WriteByte('\n')
}

func renderReadiness(sb *strings.Builder, b *health.BriefingResponse, lang string) {
	// Formula 4: a day without a score shows no readiness line (never 0).
	if b.ReadinessServing != nil && (b.ReadinessServing.Reason == health.ReadinessStatusNoComponents ||
		b.ReadinessServing.Reason == health.ReadinessStatusInsufficientComponents) {
		return
	}
	today := b.ReadinessToday
	trend := b.ReadinessScore
	collapsed := abs(today-trend) <= 2

	if collapsed {
		fmt.Fprintf(sb, "%s <b>%s: %s</b> — %s\n",
			readinessEmoji(today), tr(lang, "tg_readiness"), fmt.Sprintf(tr(lang, "score_of_100"), today), b.ReadinessTodayLabel)
	} else {
		fmt.Fprintf(sb, "%s <b>%s %s: %s</b> — %s\n",
			readinessEmoji(today), tr(lang, "tg_readiness"), tr(lang, "tg_readiness_today"),
			fmt.Sprintf(tr(lang, "score_of_100"), today), b.ReadinessTodayLabel)
		fmt.Fprintf(sb, "📈 %s: %s — %s\n",
			tr(lang, "tg_readiness_trend"), fmt.Sprintf(tr(lang, "score_of_100"), trend), b.ReadinessLabel)
	}
	if b.ReadinessTip != "" {
		fmt.Fprintf(sb, "<i>%s</i>\n", b.ReadinessTip)
	}
	sb.WriteByte('\n')
}

func renderAlerts(sb *strings.Builder, alerts []health.Alert, lang string) {
	if len(alerts) == 0 {
		return
	}
	fmt.Fprintf(sb, "⚠️ <b>%s</b>\n", tr(lang, "tg_alerts"))
	for _, a := range alerts {
		fmt.Fprintf(sb, "  %s %s\n", alertEmoji(a.Severity), a.Text)
	}
	sb.WriteByte('\n')
}

func renderContextAnnotations(sb *strings.Builder, annotations []health.ContextAnnotationSummary, lang string) {
	if len(annotations) == 0 {
		return
	}
	fmt.Fprintf(sb, "📝 <b>%s</b>\n", tr(lang, "tg_context_notes"))
	for _, a := range annotations {
		label := tr(lang, "context_prompt_label_"+a.Category)
		if label == "context_prompt_label_"+a.Category {
			label = tr(lang, "context_prompt_label_unknown_context")
		}
		fmt.Fprintf(sb, "  • %s\n", label)
	}
	sb.WriteByte('\n')
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func morningEvidenceForReport(b *health.BriefingResponse, f freshness) health.MorningInsightEvidence {
	// The dedicated dated sleep section is the source of truth for this report.
	// Do not repeat a generic briefing sleep reason that may describe another night.
	excluded := map[string]bool{"sleep": true}
	if f.watchKnown && f.watchOff() {
		excluded["recovery"] = true
	}
	if f.phoneKnown && f.phoneOff() {
		excluded["activity"] = true
		excluded["cardio"] = true
	}
	return health.BuildMorningInsightEvidenceWithOptions(b, nil, health.MorningInsightOptions{
		ExcludeSections: excluded,
	})
}

func morningFreshnessParts(f freshness, lang string) []string {
	var parts []string
	if f.watchKnown {
		parts = append(parts, tr(lang, "tg_source_watch")+" "+fmtSilence(f.watch, lang))
	}
	if f.phoneKnown {
		parts = append(parts, tr(lang, "tg_source_activity")+" "+fmtSilence(f.phone, lang))
	}
	if f.sleepKnown {
		parts = append(parts, tr(lang, "tg_source_sleep")+" "+fmtSilence(f.sleep, lang))
	}
	return parts
}

func stripSimpleTags(s string) string {
	replacer := strings.NewReplacer(
		"<i>", "", "</i>", "",
		"<b>", "", "</b>", "",
	)
	return replacer.Replace(s)
}

func reportText(s string) string {
	return html.EscapeString(strings.TrimSpace(s))
}

func latestSleepHours(sleep *health.SleepAnalysis) (float64, bool) {
	if sleep == nil {
		return 0, false
	}
	if sleep.LatestTotal != nil && *sleep.LatestTotal > 0 {
		return *sleep.LatestTotal, true
	}
	return 0, false
}

func normalizedReportText(value string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(value))), " ")
}

func synthesisAddsInformation(synthesis string, evidence health.MorningInsightEvidence) bool {
	normalized := normalizedReportText(synthesis)
	if normalized == "" {
		return false
	}
	for _, existing := range []string{evidence.VerdictReason, evidence.Action} {
		if normalized == normalizedReportText(existing) {
			return false
		}
	}
	for _, reason := range evidence.Reasons {
		if normalized == normalizedReportText(reason.Text) {
			return false
		}
	}
	return true
}

type morningSleepView struct {
	lines         []string
	explanation   string
	explanationAI bool
}

func firstMorningSleep(values []health.MorningReportSleep) *health.MorningReportSleep {
	if len(values) == 0 {
		return nil
	}
	return &values[0]
}

func morningReportDate(b *health.BriefingResponse, sleepContext *health.MorningReportSleep) string {
	if sleepContext != nil && strings.TrimSpace(sleepContext.ReportDate) != "" {
		return sleepContext.ReportDate
	}
	if b == nil {
		return ""
	}
	return b.Date
}

func appendMorningSleepCaveat(view *morningSleepView, sleepContext *health.MorningReportSleep, lang string) {
	if sleepContext == nil {
		return
	}
	var caveat string
	switch {
	case sleepContext.Capture == health.NightCapturePartial:
		caveat = morningSleepCopy(lang, "partial")
	case sleepContext.Capture != health.NightCaptureComplete:
		caveat = morningSleepCopy(lang, "unknown")
	case sleepContext.Assessment == health.NightDurationOutlier:
		caveat = morningSleepCopy(lang, "assessment_limited")
	case sleepContext.Assessment == health.NightDurationUnknown || sleepContext.Assessment == "":
		caveat = morningSleepCopy(lang, "assessment_unknown")
	}
	if sleepContext.Observed != nil && sleepContext.Observed.Reason == "untracked_interval_stability" && !health.MorningSleepAnalysisEligible(sleepContext, sleepContext.ReportDate) {
		caveat = strings.TrimSpace(caveat + " " + morningSleepCopy(lang, "untracked_stability"))
	}
	if caveat != "" {
		view.lines = append(view.lines, caveat)
	}
}

func formatSleepDuration(hours float64, lang string) string {
	minutes := int(hours*60 + 0.5)
	h, m := minutes/60, minutes%60
	if m == 0 {
		return fmt.Sprintf(morningSleepCopy(lang, "duration_hours"), h)
	}
	return fmt.Sprintf(morningSleepCopy(lang, "duration_hours_minutes"), h, m)
}

func morningMetricsPreliminary(sleep *health.MorningReportSleep, reportDate, briefingDate string) bool {
	return (briefingDate != "" && briefingDate != reportDate) || sleep == nil || sleep.Date != reportDate || sleep.Capture != health.NightCaptureComplete || sleep.Assessment != health.NightDurationPlausible || sleep.Finalization != health.NightFinalFinal
}

func morningSleepCopy(lang, key string) string {
	copy := map[string]map[string]string{
		"en": {
			"untracked_stability": "Earlier sleep intervals cannot yet be confirmed stable; the recorded duration may change.",
			"observed":            "Observed main sleep episode until %s: %s", "observed_caveat": "This is the recorded episode; the full night is not yet confirmed.",
			"title": "Sleep", "current": "Sleep for the night of %s: %s", "recorded_current": "Recorded sleep for %s: %s", "baseline": "Usual level: %s across %d nights", "no_current": "No sleep data for last night yet.", "older": "Latest recorded sleep (%s): %s", "provisional": "This sleep record is preliminary and may change.", "partial": "Sleep data are incomplete; duration may change.", "unknown": "Sleep capture status is unknown.", "assessment_unknown": "There is not enough reliable information to assess this duration.", "assessment_limited": "Interpret this sleep record cautiously; duration alone cannot establish recovery.", "plausible": "Duration alone cannot show sleep quality.", "duration_hours": "%d h", "duration_hours_minutes": "%d h %d min",
		},
		"ru": {
			"untracked_stability": "Стабильность более ранних интервалов сна пока не подтверждена; записанная длительность может измениться.",
			"observed":            "Зафиксированный основной эпизод сна до %s: %s", "observed_caveat": "Это записанный эпизод; вся ночь ещё не подтверждена.",
			"title": "Сон", "current": "Сон за ночь %s: %s", "recorded_current": "Запись сна за %s: %s", "baseline": "Обычный уровень: %s за %d ночей", "no_current": "Данных о прошедшей ночи пока нет.", "older": "Последняя запись сна (%s): %s", "provisional": "Данные предварительные и могут измениться.", "partial": "Данные о сне неполные; длительность может измениться.", "unknown": "Статус сбора данных о сне неизвестен.", "assessment_unknown": "Пока недостаточно надёжных данных, чтобы оценить длительность сна.", "assessment_limited": "Эту запись сна стоит трактовать осторожно; по длительности нельзя уверенно судить о восстановлении.", "plausible": "По одной длительности нельзя оценить качество сна.", "duration_hours": "%d ч", "duration_hours_minutes": "%d ч %d мин",
		},
		"sr": {
			"untracked_stability": "Stabilnost ranijih intervala sna još nije potvrđena; zabeleženo trajanje može da se promeni.",
			"observed":            "Zabeležena glavna epizoda sna do %s: %s", "observed_caveat": "Ovo je zabeležena epizoda; cela noć još nije potvrđena.",
			"title": "San", "current": "San za noć %s: %s", "recorded_current": "Zabeleženo spavanje za %s: %s", "baseline": "Uobičajen nivo: %s tokom %d noći", "no_current": "Podaci o protekloj noći još nisu dostupni.", "older": "Poslednji zabeleženi san (%s): %s", "provisional": "Podaci su preliminarni i mogu se promeniti.", "partial": "Podaci o snu su nepotpuni; trajanje može da se promeni.", "unknown": "Status prikupljanja sna nije poznat.", "assessment_unknown": "Još nema dovoljno pouzdanih podataka za procenu trajanja sna.", "assessment_limited": "Ovaj zapis sna treba tumačiti oprezno; samo trajanje ne potvrđuje oporavak.", "plausible": "Samo trajanje sna ne pokazuje njegov kvalitet.", "duration_hours": "%d h", "duration_hours_minutes": "%d h %d min",
		},
	}
	if values, ok := copy[lang]; ok {
		if value, ok := values[key]; ok {
			return value
		}
	}
	return copy["en"][key]
}

func buildMorningSleepView(b *health.BriefingResponse, aiBlocks map[string]string, sleepContext *health.MorningReportSleep, lang string) morningSleepView {
	view := morningSleepView{}
	reportDate := morningReportDate(b, sleepContext)
	if sleepContext != nil {
		comparison := sleepContext.Comparison
		hasCanonicalDuration := comparison != nil && comparison.DurationMinutes != nil &&
			(comparison.Status == health.SleepComparisonAvailable || comparison.Status == health.SleepComparisonInsufficient)
		observedUsed := false
		if observed := sleepContext.Observed; !hasCanonicalDuration && !sleepContext.HasUsableFinalNight(reportDate) && observed != nil && observed.State == "observed_stable" && plausibleSleepHours(observed.Hours) {
			view.lines = append(view.lines, fmt.Sprintf(morningSleepCopy(lang, "observed"), observed.Wake.Format("15:04"), formatSleepDuration(observed.Hours, lang)))
			observedUsed = true
			if sleepContext.Date != reportDate || sleepContext.Capture != health.NightCaptureComplete || sleepContext.Assessment != health.NightDurationPlausible {
				caveat := *sleepContext
				if caveat.Date != reportDate {
					caveat.Capture = health.NightCaptureUnknown
				}
				appendMorningSleepCaveat(&view, &caveat, lang)
			}
		}
		fresh := sleepContext.ReportDate != "" && sleepContext.Date == sleepContext.ReportDate
		validHours := sleepContext.Hours != nil && plausibleSleepHours(*sleepContext.Hours)
		if fresh && validHours {
			label := "current"
			if sleepContext.Capture != health.NightCaptureComplete {
				label = "recorded_current"
			}
			if !observedUsed && !hasCanonicalDuration {
				view.lines = append(view.lines, fmt.Sprintf(morningSleepCopy(lang, label), sleepContext.ReportDate, formatSleepDuration(*sleepContext.Hours, lang)))
				appendMorningSleepCaveat(&view, sleepContext, lang)
			}
			if sleepContext.Capture == health.NightCaptureComplete && sleepContext.Assessment == health.NightDurationPlausible && sleepContext.Finalization == health.NightFinalFinal && sleepContext.BaselineNights >= 7 && sleepContext.BaselineHours != nil && plausibleSleepHours(*sleepContext.BaselineHours) {
				view.lines = append(view.lines, fmt.Sprintf(morningSleepCopy(lang, "baseline"), formatSleepDuration(*sleepContext.BaselineHours, lang), sleepContext.BaselineNights))
			}
			final := sleepContext.Finalization == health.NightFinalFinal || sleepContext.Finalization == health.NightFinalProvisional
			aiSleep := strings.TrimSpace(aiBlocks[ai.BlockSleep])
			finalizedExplanation := sleepContext.Capture == health.NightCaptureComplete && sleepContext.Assessment == health.NightDurationPlausible && final
			preliminaryExplanation := health.PreliminaryMorningSleepExplanationEligible(sleepContext, reportDate)
			view.explanation = health.RecordedSleepAnalysisText(*sleepContext, lang)
			if aiSleep != "" && (finalizedExplanation || (!observedUsed && health.PartialNightProseEligible(sleepContext, reportDate))) && !isGenericMorningSleepExplanation(aiSleep, lang) {
				view.explanation = aiSleep
				view.explanationAI = !preliminaryExplanation || health.MorningSleepProseEligible(sleepContext, reportDate)
			}
		} else if !observedUsed && !hasCanonicalDuration {
			view.lines = append(view.lines, morningSleepCopy(lang, "no_current"))
			if sleepContext.Date != "" && sleepContext.Date < sleepContext.ReportDate && validHours {
				view.lines = append(view.lines, fmt.Sprintf(morningSleepCopy(lang, "older"), sleepContext.Date, formatSleepDuration(*sleepContext.Hours, lang)))
			}
			appendMorningSleepCaveat(&view, sleepContext, lang)
		}
		if sleepContext.Comparison != nil {
			_, comparison := health.SleepComparisonText(*sleepContext.Comparison, lang)
			view.lines = append(view.lines, comparison)
		}
		return view
	}

	if b != nil && b.Sleep != nil && b.Sleep.LatestDate == reportDate {
		if latest, ok := latestSleepHours(b.Sleep); ok {
			view.lines = append(view.lines, fmt.Sprintf(morningSleepCopy(lang, "current"), b.Sleep.LatestDate, formatSleepDuration(latest, lang)))
		} else {
			view.lines = append(view.lines, morningSleepCopy(lang, "no_current"))
		}
	} else {
		view.lines = append(view.lines, morningSleepCopy(lang, "no_current"))
		if b != nil && b.Sleep != nil && b.Sleep.LatestDate != "" && b.Sleep.LatestDate < reportDate {
			if latest, ok := latestSleepHours(b.Sleep); ok {
				view.lines = append(view.lines, fmt.Sprintf(morningSleepCopy(lang, "older"), b.Sleep.LatestDate, formatSleepDuration(latest, lang)))
			}
		}
	}
	view.explanation = morningSleepCopy(lang, "assessment_unknown")
	return view
}

func isGenericMorningSleepExplanation(text, lang string) bool {
	if text == morningSleepCopy(lang, "plausible") {
		return true
	}
	for _, choice := range []string{health.MorningSleepChoiceRecordedDuration, health.MorningSleepChoiceAwaitingCompletion, health.MorningSleepChoiceAwaitingFinalization} {
		if boilerplate, ok := health.MorningSleepExplanation(choice, lang); ok && text == boilerplate {
			return true
		}
	}
	return false
}

func plausibleSleepHours(hours float64) bool {
	return hours > 0 && hours <= 24
}

func renderMorningSleep(sb *strings.Builder, b *health.BriefingResponse, aiBlocks map[string]string, lang string, sleepContext *health.MorningReportSleep) {
	view := buildMorningSleepView(b, aiBlocks, sleepContext, lang)
	fmt.Fprintf(sb, "<b>😴 %s</b>\n", reportText(morningSleepCopy(lang, "title")))
	for _, line := range view.lines {
		fmt.Fprintf(sb, "%s\n", reportText(line))
	}
	if view.explanation != "" {
		if view.explanationAI {
			fmt.Fprintf(sb, "🤖 <i>%s</i>\n", reportText(view.explanation))
		} else {
			fmt.Fprintf(sb, "%s\n", reportText(view.explanation))
		}
	}
	sb.WriteByte('\n')
}

// ── morning ──────────────────────────────────────────────────────────────────

type morningDomainView struct {
	title         string
	facts         []string
	explanation   string
	explanationAI bool
}

type morningReportView struct {
	date, label, reason, action string
	decisionDate                string
	sleep                       morningSleepView
	domains                     []morningDomainView
}

func buildMorningReportView(b *health.BriefingResponse, blocks map[string]string, lang string, f freshness, sleep *health.MorningReportSleep) morningReportView {
	date := morningReportDate(b, sleep)
	evidence := morningEvidenceForReport(b, f)
	view := morningReportView{date: date, label: firstReportText(evidence.VerdictLabel, evidence.Verdict, b.ReadinessTodayLabel, tr(lang, "tg_no_data")), reason: evidence.VerdictReason, action: evidence.Action, sleep: buildMorningSleepView(b, blocks, sleep, lang)}
	titles := map[string][3]string{"en": {"Recovery today", "Energy as of report", "Activity yesterday"}, "ru": {"Восстановление сегодня", "Энергия на момент отчёта", "Активность вчера"}, "sr": {"Oporavak danas", "Energija u vreme izveštaja", "Aktivnost juče"}}
	title, ok := titles[lang]
	if !ok {
		title = titles["en"]
	}
	recovery := morningDomainView{title: title[0]}
	activity := morningDomainView{title: title[2]}
	if day, err := time.Parse("2006-01-02", date); err == nil {
		activity.title += " · " + day.AddDate(0, 0, -1).Format("2006-01-02")
	}
	mismatch := evidence.Date != "" && evidence.Date != date
	if v := b.Verdict; v != nil && !mismatch {
		view.label, view.reason, view.action = v.Title, v.Reason, ""
		if v.Badge != "" {
			// A preliminary verdict (no night yet) keeps its badge in the report.
			view.label = v.Badge + " · " + v.Title
		}
		if v.Action != nil {
			view.action = v.Action.Text
		}
	}
	if mismatch {
		view.decisionDate = evidence.Date
		title[1] += " · " + evidence.Date
	}
	currentRecovery := false
	if !mismatch && !(f.watchKnown && f.watchOff()) {
		if summary, facts, ok := health.MorningRecoveryContext(b, lang); ok {
			recovery.explanation, recovery.facts, currentRecovery = summary, facts, true
		}
	}
	for _, pair := range []struct {
		key    string
		target *morningDomainView
		stale  bool
		block  string
	}{{"recovery", &recovery, f.watchKnown && f.watchOff(), ai.BlockRecovery}} {
		if mismatch || pair.stale {
			continue
		}
		sec := findSection(b, pair.key)
		if sec == nil && !currentRecovery {
			continue
		}
		if !currentRecovery {
			// Latest known values with their day, never a period average.
			if fact, ok := readinessLatestFact(lang, b, date); ok {
				pair.target.facts = append(pair.target.facts, fact)
			}
			if sec != nil {
				for _, d := range sec.Details {
					if len(pair.target.facts) >= 3 {
						break
					}
					if d.Label != "" && d.Value != "" {
						pair.target.facts = append(pair.target.facts, strings.TrimSpace(d.Label)+": "+strings.TrimSpace(d.Value)+datedSuffix(lang, d.AsOf, date))
					}
				}
				if pair.target.explanation == "" {
					pair.target.explanation = strings.TrimSpace(sec.Summary)
				}
			}
		}
		if text := strings.TrimSpace(blocks[pair.block]); text != "" {
			pair.target.explanation = text
			pair.target.explanationAI = true
			if sleep != nil && health.PreliminaryMorningSleepExplanationEligible(sleep, date) && (b.ReadinessServing == nil || b.ReadinessServing.Status != health.ReadinessServingFresh || b.ReadinessServing.Confidence != health.ReadinessConfidenceFinal) {
				pair.target.explanationAI = false
			}
		}
	}
	if !mismatch && !(f.phoneKnown && f.phoneOff()) && sleep != nil && sleep.YesterdayActivity != nil {
		d := sleep.YesterdayActivity
		if day, err := time.Parse("2006-01-02", date); err == nil && d.Date == day.AddDate(0, 0, -1).Format("2006-01-02") {
			labels := map[string][3]string{"en": {"Steps", "Active calories", "Exercise"}, "ru": {"Шаги", "Активные калории", "Тренировка"}, "sr": {"Koraci", "Aktivne kalorije", "Vežbanje"}}
			l, ok := labels[lang]
			if !ok {
				l = labels["en"]
			}
			if d.Steps != nil {
				activity.facts = append(activity.facts, fmt.Sprintf("%s: %.0f", l[0], *d.Steps))
			}
			if d.Calories != nil {
				activity.facts = append(activity.facts, fmt.Sprintf("%s: %.0f kcal", l[1], *d.Calories))
			}
			if d.Exercise != nil {
				activity.facts = append(activity.facts, fmt.Sprintf("%s: %.0f min", l[2], *d.Exercise))
			}
			if len(activity.facts) > 0 {
				activity.explanation = strings.TrimSpace(blocks[ai.BlockYesterday])
				activity.explanationAI = activity.explanation != ""
			}
		}
	}
	if f.watchKnown && f.watchOff() {
		recovery.explanation = stripSimpleTags(fmt.Sprintf(tr(lang, "tg_watch_off"), fmtSilence(f.watch, lang)))
	}
	if f.phoneKnown && f.phoneOff() {
		activity.explanation = stripSimpleTags(fmt.Sprintf(tr(lang, "tg_phone_off"), fmtSilence(f.phone, lang)))
	}
	if activity.explanation == "" && len(activity.facts) == 0 {
		missing := map[string]string{"en": "No dated activity data for yesterday.", "ru": "Нет данных об активности за вчера с указанной датой.", "sr": "Nema datiranih podataka o jučerašnjoj aktivnosti."}
		activity.explanation = missing[lang]
		if activity.explanation == "" {
			activity.explanation = missing["en"]
		}
	}
	energy := morningDomainView{title: title[1]}
	if bank := b.DisplayEnergyBank(); bank != nil && bank.Capacity > 0 {
		energyDated := ""
		if bank.ValueDate != "" {
			energyDated = datedSuffix(lang, bank.ValueDate, date)
		} else if l := b.EnergyLatest; l != nil && !mismatch {
			energyDated = datedSuffix(lang, l.Date, date)
		}
		energy.facts = append(energy.facts, fmt.Sprintf(tr(lang, "score_of_100"), bank.Current)+energyDated)
		if morning := bank.MorningLevel; morning != nil && bank.ActionVerdict != health.InsufficientData {
			if mismatch {
				energy.facts = append(energy.facts, fmt.Sprintf(tr(lang, "tg_energy_morning_dated"), evidence.Date, *morning))
			} else {
				energy.facts = append(energy.facts, fmt.Sprintf(tr(lang, "tg_energy_morning"), *morning))
			}
		}
		energy.explanation = bank.VerdictReason
		if normalizedReportText(energy.explanation) == normalizedReportText(view.reason) || b.Verdict != nil {
			// With the insight verdict the report carries one action: the
			// energy guidance is not repeated as a second one.
			energy.explanation = ""
		}
		if !mismatch && b.Verdict == nil && bank.ActionVerdict == b.EnergyBank.ActionVerdict && bank.VerdictReason == b.EnergyBank.VerdictReason && bank.ActionVerdict != health.InsufficientData {
			energy.explanation = firstReportText(blocks[ai.BlockEnergy], energy.explanation)
			energy.explanationAI = strings.TrimSpace(blocks[ai.BlockEnergy]) != ""
		}
	}
	if len(energy.facts) == 0 && b.EnergyLatest != nil && !mismatch {
		// No current bank: the newest known value with its day.
		l := b.EnergyLatest
		energy.facts = append(energy.facts, fmt.Sprintf(tr(lang, "score_of_100"), int(l.Value))+datedSuffix(lang, l.Date, date))
	}
	if len(recovery.facts) == 0 && recovery.explanation == "" && !mismatch {
		if fact, ok := readinessLatestFact(lang, b, date); ok {
			recovery.facts = append(recovery.facts, fact)
		}
	}
	if len(recovery.facts) == 0 && recovery.explanation == "" {
		recovery.explanation = map[string]string{"en": "Current recovery data is unavailable.", "ru": "Актуальных данных о восстановлении пока нет.", "sr": "Trenutni podaci o oporavku nisu dostupni."}[lang]
		if recovery.explanation == "" {
			recovery.explanation = "Current recovery data is unavailable."
		}
	}
	if len(energy.facts) == 0 && energy.explanation == "" {
		energy.explanation = map[string]string{"en": "Current energy estimate is unavailable.", "ru": "Актуальной оценки энергии пока нет.", "sr": "Trenutna procena energije nije dostupna."}[lang]
		if energy.explanation == "" {
			energy.explanation = "Current energy estimate is unavailable."
		}
	}
	view.domains = []morningDomainView{recovery, energy, activity}
	return view
}

// readinessLatestFact is the recovery value of the morning report: the same
// selection the Today ring and the AI evidence use, with its day when that is
// not the report day and a preliminary mark while the night is unconfirmed:
// "Восстановление: 72 из 100 · 6 дек".
func readinessLatestFact(lang string, b *health.BriefingResponse, today string) (string, bool) {
	c, ok := health.MorningCanonicalReadiness(b, lang)
	if !ok {
		return "", false
	}
	fact := tr(lang, "tg_readiness") + ": " + fmt.Sprintf(tr(lang, "score_of_100"), c.Score) + datedSuffix(lang, c.Date, today)
	if c.Preliminary {
		fact += " (" + strings.ToLower(tr(lang, "tg_preliminary")) + ")"
	}
	return fact, true
}

func formatMorning(b *health.BriefingResponse, aiBlocks map[string]string, lang string, loc *time.Location, f freshness, _ bool, sleepContext ...health.MorningReportSleep) string {
	return formatMorningInsight(b, aiBlocks, lang, loc, f, nil, sleepContext...)
}

// formatMorningInsight renders the morning report. When the briefing carries
// the insight_day verdict it supplies the headline, reason and the single
// action; findings lists the cards worth a line (new and safety ones).
func formatMorningInsight(b *health.BriefingResponse, aiBlocks map[string]string, lang string, loc *time.Location, f freshness, findings []health.InsightFinding, sleepContext ...health.MorningReportSleep) string {
	var sb strings.Builder
	view := buildMorningReportView(b, aiBlocks, lang, f, firstMorningSleep(sleepContext))
	fmt.Fprintf(&sb, "<b>🌅 %s — %s</b>\n\n", tr(lang, "tg_morning_header"), reportText(view.date))
	todayLabel := tr(lang, "tg_morning_today")
	if view.decisionDate != "" {
		todayLabel = fmt.Sprintf(tr(lang, "tg_morning_as_of_date"), view.decisionDate)
	}
	fmt.Fprintf(&sb, "⚡ <b>%s: %s</b>\n", reportText(todayLabel), reportText(view.label))
	if view.reason != "" {
		fmt.Fprintf(&sb, "%s\n", reportText(view.reason))
	}
	if view.action != "" && normalizedReportText(view.action) != normalizedReportText(view.reason) {
		fmt.Fprintf(&sb, "%s\n", reportText(view.action))
	}
	sb.WriteByte('\n')
	for _, f := range findings {
		fmt.Fprintf(&sb, "• %s\n", reportText(f.Text))
	}
	if len(findings) > 0 {
		sb.WriteByte('\n')
	}
	renderMorningSleep(&sb, b, aiBlocks, lang, firstMorningSleep(sleepContext))
	for _, domain := range view.domains {
		if len(domain.facts) == 0 && domain.explanation == "" {
			continue
		}
		fmt.Fprintf(&sb, "<b>%s</b>\n", reportText(domain.title))
		for _, fact := range domain.facts {
			fmt.Fprintf(&sb, "%s\n", reportText(fact))
		}
		if domain.explanation != "" {
			if domain.explanationAI {
				sb.WriteString("🤖 ")
			}
			fmt.Fprintf(&sb, "%s\n", reportText(domain.explanation))
		}
		sb.WriteByte('\n')
	}
	return strings.TrimRight(sb.String(), "\n")
}

func sectionTitle(section *health.BriefingSection, fallback string) string {
	if section == nil || strings.TrimSpace(section.Title) == "" {
		return fallback
	}
	return strings.TrimSpace(section.Title)
}

func firstReportText(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// ── evening ──────────────────────────────────────────────────────────────────

// eveningCardUnit localizes a "today so far" unit only when the snapshot
// unit is the one the label means: steps for "count", kcal for "kcal",
// minutes for "min". Any other unit (for example kJ) is kept as stored, and
// a blank unit stays blank: the snapshot clears it deliberately when the
// day's sources disagree or carry no unit.
func eveningCardUnit(metric, unit, lang string) string {
	unit = strings.TrimSpace(unit)
	known := map[string]struct{ stored, key string }{
		"step_count":          {"count", "unit_steps"},
		"active_energy":       {"kcal", "unit_kcal"},
		"apple_exercise_time": {"min", "unit_min"},
	}
	if k, ok := known[metric]; ok && strings.EqualFold(unit, k.stored) {
		return tr(lang, k.key)
	}
	return unit
}

// latestActivityLines renders steps, active energy and exercise from the
// newest dashboard day and returns that day. It returns nothing when the
// snapshot has no usable value or no valid day.
func latestActivityLines(dash *storage.DashboardResponse, lang string) ([]string, string) {
	if dash == nil || insight.ShortDate(lang, dash.Date) == "" {
		return nil, ""
	}
	return activityLines(dash.Cards, dash.Date, lang), dash.Date
}

// activityLines renders steps, active energy and exercise cards. A card whose
// value belongs to another day than day (the dashboard carries the latest
// value when a day has none) names its own date, so an older value is never
// read as the day's.
func activityLines(cards []storage.CardData, day, lang string) []string {
	byMetric := make(map[string]storage.CardData, len(cards))
	for _, c := range cards {
		byMetric[c.Metric] = c
	}
	icons := map[string]string{"step_count": "👟", "active_energy": "🔥", "apple_exercise_time": "🏃"}
	var lines []string
	for _, metric := range []string{"step_count", "active_energy", "apple_exercise_time"} {
		c, ok := byMetric[metric]
		if !ok || c.Value <= 0 {
			continue
		}
		line := fmt.Sprintf("  %s %.0f", icons[metric], math.Round(c.Value))
		if unit := eveningCardUnit(metric, c.Unit, lang); unit != "" {
			line += " " + html.EscapeString(unit)
		}
		if c.Date != "" && c.Date != day {
			if d := insight.ShortDate(lang, c.Date); d != "" {
				line += " · " + html.EscapeString(d)
			}
		}
		lines = append(lines, line)
	}
	return lines
}

func formatEvening(b *health.BriefingResponse, dash *storage.DashboardResponse, lang string, loc *time.Location, f freshness, extra ...eveningInsight) string {
	var findings []health.InsightFinding
	hint := ""
	for _, e := range extra {
		findings, hint = append(findings, e.findings...), e.hint
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "<b>🌆 %s — %s</b>\n\n", tr(lang, "tg_evening_header"), b.Date)

	if d := staleDays(b.Date, loc); d >= 1 {
		fmt.Fprintf(&sb, tr(lang, "tg_warn_stale")+"\n\n", d)
	}

	now := time.Now().In(loc)
	today := fmt.Sprintf("%d-%02d-%02d", now.Year(), int(now.Month()), now.Day())
	hasDash := dash != nil && dash.Date == today && len(dash.Cards) > 0

	switch {
	case f.phoneOff() && f.phoneKnown:
		// Steps haven't arrived in ≥24h — phone or watch silent. The dashboard
		// "today" cards would all be 0/missing, so collapse to a banner.
		fmt.Fprintf(&sb, tr(lang, "tg_phone_off")+"\n\n", fmtSilence(f.phone, lang))
	case !hasDash:
		if lines, day := latestActivityLines(dash, lang); len(lines) > 0 {
			// Today has nothing yet: show the newest day that does.
			fmt.Fprintf(&sb, "📊 <b>%s</b>\n", fmt.Sprintf(tr(lang, "tg_latest_activity"), insight.ShortDate(lang, day)))
			for _, line := range lines {
				sb.WriteString(line + "\n")
			}
			sb.WriteByte('\n')
		} else {
			sb.WriteString(tr(lang, "tg_warn_no_activity") + "\n\n")
		}
	default:
		fmt.Fprintf(&sb, "📊 <b>%s</b>\n", tr(lang, "tg_today"))
		// Localized units instead of the raw storage unit ("count"). No
		// comparison with yesterday: today is still in progress, so a
		// percentage against a complete day always reads as a drop.
		for _, line := range activityLines(dash.Cards, today, lang) {
			sb.WriteString(line + "\n")
		}
		sb.WriteByte('\n')
	}

	// Energy Bank — most useful evening signal: shows how much capacity drained
	// since morning, which directly answers "should I still train tonight?".
	renderEnergyBank(&sb, b, lang, today)

	// Readiness — current 7-day trend (today's score is morning-based and stale by evening).
	score, label := b.ReadinessScore, b.ReadinessLabel
	if b.Verdict != nil && b.ReadinessToday > 0 && !b.ReadinessNoScore() {
		// Same capture as the verdict: the number the morning report named.
		score, label = b.ReadinessToday, b.ReadinessTodayLabel
	}
	readinessDated := ""
	if l := b.ReadinessLatest; l != nil && (b.ReadinessNoScore() || score <= 0 || l.Date != b.Date) {
		// No score for the briefing day: the newest scored day speaks with
		// its own number, word and date, never today's under an old date.
		score, label = int(l.Value), health.ReadinessLabel(int(l.Value), health.GetStrings(lang))
		readinessDated = datedSuffix(lang, l.Date, today)
	} else if l != nil {
		readinessDated = datedSuffix(lang, l.Date, today)
	}
	// Formula 4: no score today and none in the history gives no readiness
	// line, never a 0.
	if !b.ReadinessNoScore() || b.ReadinessLatest != nil {
		fmt.Fprintf(&sb, "%s <b>%s: %s</b> — %s\n\n",
			readinessEmoji(score), tr(lang, "tg_readiness"), fmt.Sprintf(tr(lang, "score_of_100"), score)+readinessDated, label)
	}
	if conclusionKind(b) != "" {
		title := b.Verdict.Title
		if b.Verdict.Badge != "" { // preliminary, as in the morning report
			title = b.Verdict.Badge + " · " + title
		}
		fmt.Fprintf(&sb, "<b>%s</b>\n%s\n\n", reportText(title), reportText(b.Verdict.Reason))
	} else if b.Verdict != nil && b.Verdict.Reason != "" {
		fmt.Fprintf(&sb, "%s\n\n", reportText(b.Verdict.Reason))
	}
	for _, f := range findings {
		fmt.Fprintf(&sb, "• %s\n", reportText(f.Text))
	}
	if len(findings) > 0 {
		sb.WriteByte('\n')
	}
	if hint != "" {
		fmt.Fprintf(&sb, "🌙 %s\n\n", reportText(hint))
	}

	// Alerts that surfaced during the day still matter at evening.
	renderAlerts(&sb, b.Alerts, lang)

	return strings.TrimRight(sb.String(), "\n")
}

type morningAIExplanation struct{ title, text string }

// Only the exact validated bundle supplied by MorningReportEvidence reaches
// these sections. Partial sleep suppresses sleep claims, not other grounded AI.
func morningAIExplanationSections(blocks map[string]string, lang, date string, mismatch bool, f freshness) []morningAIExplanation {
	if mismatch {
		return nil
	}
	titles := map[string][2]string{"en": {"Recovery", "Yesterday"}, "ru": {"Восстановление", "Вчера"}, "sr": {"Oporavak", "Juče"}}
	title, ok := titles[lang]
	if !ok {
		title = titles["en"]
	}
	var result []morningAIExplanation
	if text := strings.TrimSpace(blocks[ai.BlockRecovery]); text != "" && !(f.watchKnown && f.watchOff()) {
		result = append(result, morningAIExplanation{title[0], text})
	}
	if text := strings.TrimSpace(blocks[ai.BlockYesterday]); text != "" && !(f.phoneKnown && f.phoneOff()) {
		if day, err := time.Parse("2006-01-02", date); err == nil {
			title[1] += " · " + day.AddDate(0, 0, -1).Format("2006-01-02")
		}
		result = append(result, morningAIExplanation{title[1], text})
	}
	return result
}
