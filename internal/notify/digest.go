package notify

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/storage"
)

func formatWeeklyDigest(s storage.WeeklyQualityStats, lang string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "<b>%s</b>\n\n", tr(lang, "tg_digest_header"))

	if !s.HasFindings() {
		fmt.Fprintf(&sb, tr(lang, "tg_digest_clean")+"\n", s.Days)
		return sb.String()
	}

	if len(s.Impossible) > 0 {
		fmt.Fprintf(&sb, "%s\n", tr(lang, "tg_digest_impossible"))
		for _, metric := range sortedKeys(s.Impossible) {
			fmt.Fprintf(&sb, "  • %s — %d\n", prettyMetric(metric, lang), s.Impossible[metric])
		}
		sb.WriteByte('\n')
	}

	if len(s.Suspect) > 0 {
		fmt.Fprintf(&sb, "%s\n", tr(lang, "tg_digest_suspect"))
		for _, metric := range sortedKeys(s.Suspect) {
			fmt.Fprintf(&sb, "  • %s — %d\n", prettyMetric(metric, lang), s.Suspect[metric])
		}
		sb.WriteByte('\n')
	}

	if len(s.MissedSleepNights) > 0 {
		fmt.Fprintf(&sb, "%s (%d):\n", tr(lang, "tg_digest_missed"), len(s.MissedSleepNights))
		for _, d := range s.MissedSleepNights {
			fmt.Fprintf(&sb, "  • %s\n", d)
		}
		sb.WriteByte('\n')
	}

	if s.WatchOffHoursTotal > 0 {
		fmt.Fprintf(&sb, tr(lang, "tg_digest_watch_off")+"\n\n", s.WatchOffHoursTotal)
	}

	sb.WriteString(tr(lang, "tg_digest_more_in_ui") + "\n")
	return strings.TrimRight(sb.String(), "\n")
}

// sortedKeys orders the metrics of a digest list so the message is stable.
func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// prettyMetric is the reader-facing short name of a metric from the metric
// presentation catalog, so the digest names a metric like every other surface.
// Metrics the catalog does not know keep their raw key.
func prettyMetric(m, lang string) string {
	if name, ok := dbtmetrics.Presentation().ShortName(m, lang); ok {
		return name
	}
	return m
}

// ── scheduling ──────────────────────────────────────────────────────────────

// Pre-framework persistence key. Kept as the registered notification's
// LegacyKey so a tenant that received this week's digest before the
// framework rollout doesn't get a duplicate on the next morning tick.
const legacyDigestSentKey = "weekly_digest_last_sent"

// digestLookbackDays mirrors the value the pre-framework code passed
// to SendWeeklyDigest. Hard-coded; if anyone ever wants it
// configurable, push it into a setting rather than hop through env.
const digestLookbackDays = 7

func init() {
	// Day-of-week is read at eligibility time so it can be tuned
	// in the settings table without a restart. Cadence is 6 days
	// (not 7) so a tenant who toggled their `weekly_digest_dow`
	// mid-week still sees the digest on the new day — strict 7d
	// would skip them if the new dow lands within the 7d window
	// of the last send.
	Register(ProactiveNotification{
		Name:         "weekly_digest",
		Cadence:      6 * 24 * time.Hour,
		HourOfDay:    -1,
		LegacyKey:    legacyDigestSentKey,
		Eligible:     weeklyDigestEligible,
		Render:       weeklyDigestRender,
		OperatorOnly: true,
	})
}

// weeklyDigestDOWWarn fires once per process per invalid-dow value.
// Without this, a typo'd setting (e.g. dow=7) would log on every
// morning tick across every tenant — sync.Map keyed on the bad
// value rate-limits cleanly without coordinating across goroutines.
var weeklyDigestDOWWarn sync.Map

func weeklyDigestEligible(ctx context.Context, db *storage.DB, cfg Config) (bool, string) {
	loc := cfg.location()
	now := time.Now().In(loc)

	dow := db.GetSettingInt("weekly_digest_dow", 1) // Monday default
	// Out-of-range values silently broke the pre-framework path —
	// `int(now.Weekday()) != dow` is always true for dow=7 or
	// negative, so the digest never fires. Clamp + warn once.
	// Valid range is [0, 6] per Go's time.Weekday convention
	// (Sunday=0 … Saturday=6).
	if dow < 0 || dow > 6 {
		if _, loaded := weeklyDigestDOWWarn.LoadOrStore(dow, struct{}{}); !loaded {
			log.Printf("weekly_digest: invalid weekly_digest_dow=%d (must be 0..6), falling back to 1 (Monday)", dow)
		}
		dow = 1
	}
	if int(now.Weekday()) != dow {
		return false, "wrong_dow"
	}
	return true, ""
}

func weeklyDigestRender(ctx context.Context, db *storage.DB, cfg Config, baseURL string) (string, error) {
	stats, err := db.WeeklyQualityReport(digestLookbackDays)
	if err != nil {
		return "", err
	}
	if !stats.HasFindings() {
		// Empty digest: don't message the user, but DO let the
		// framework mark "sent" for the cadence. The pre-framework
		// code did the same — preserves "we ran our weekly check
		// today" semantics so we don't retry every tick.
		//
		// Implementation note: framework treats empty-string return
		// from Render as "skip with no persist", but we want "skip
		// the SEND but persist". The clean answer is to special-case
		// empty findings here by sending a *no-op marker*: persist
		// the date manually and return empty.
		//
		// Trade-off rejected: adding a third return value
		// (sentBool) to Render polyfills every notification with a
		// concept they don't need. Better to handle the digest's
		// special case inline.
		_ = db.SaveSettings(map[string]string{proactiveSentKey("weekly_digest"): time.Now().In(cfg.location()).Format("2006-01-02")})
		return "", nil
	}
	return formatWeeklyDigest(stats, cfg.Lang), nil
}
