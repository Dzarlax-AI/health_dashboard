package notify

import (
	"context"
	"fmt"
	"strings"
	"time"

	"health-receiver/internal/health"
	"health-receiver/internal/storage"
)

const (
	stressValidationLastVerdictKey = "stress_validation_last_verdict"
	stressValidationMonthKey       = "stress_validation_month_end_exclusive"
)

func init() {
	// Eligibility is tied to completed calendar months, including months
	// that did not yield a notification. The operator can still run a manual report.
	Register(ProactiveNotification{
		Name:         "stress_validation_validated",
		HourOfDay:    -1,
		Eligible:     stressValidationNudgeEligible,
		Render:       stressValidationNudgeRender,
		OperatorOnly: true,
	})
}

type stressValidationStore interface {
	GetSettingStrictContext(context.Context, string) (string, error)
	ComputeStressValidationReport(context.Context, string, string, int) (health.ValidationReport, error)
	SaveSettings(map[string]string) error
}

func stressValidationNudgeEligible(ctx context.Context, db *storage.DB, cfg Config) (bool, string) {
	if cfg.Timezone == "" {
		return false, "no_tz"
	}
	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		return false, "invalid_tz"
	}
	return checkStressMonth(ctx, db, time.Now().In(loc))
}

func checkStressMonth(ctx context.Context, db stressValidationStore, now time.Time) (bool, string) {
	end := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	key := end.Format(time.DateOnly)
	checked, err := db.GetSettingStrictContext(ctx, stressValidationMonthKey)
	if err != nil {
		return false, "read_error"
	}
	if checked >= key {
		return false, "already_checked"
	}
	last, err := db.GetSettingStrictContext(ctx, stressValidationLastVerdictKey)
	if err != nil {
		return false, "read_error"
	}
	report, err := db.ComputeStressValidationReport(ctx, now.Location().String(), key, end.AddDate(0, 0, -1).Day())
	if err != nil || report.Verdict == "" {
		return false, "compute_error"
	}
	if err := db.SaveSettings(map[string]string{stressValidationMonthKey: key, stressValidationLastVerdictKey: report.Verdict}); err != nil {
		return false, "persist_error"
	}
	if report.Verdict != "validated" {
		return false, "not_validated"
	}
	if last == "validated" {
		return false, "already_validated"
	}
	return true, ""
}

// Eligibility already evaluated the fixed window. Rendering never samples a
// second window or turns a retrospective association into a settings change.
func stressValidationNudgeRender(_ context.Context, _ *storage.DB, cfg Config, baseURL string) (string, error) {
	var sb strings.Builder
	fmt.Fprintf(&sb, "<b>%s</b>\n\n%s\n\n", tr(cfg.Lang, "tg_stress_validation_header"), tr(cfg.Lang, "tg_stress_validation_body"))
	link := strings.TrimSuffix(baseURL, "/") + "/admin"
	fmt.Fprintf(&sb, `<a href="%s">%s</a>`, link, tr(cfg.Lang, "tg_stress_validation_cta"))
	return sb.String(), nil
}
