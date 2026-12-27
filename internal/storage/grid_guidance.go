package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"health-receiver/internal/health"
)

// gridGuidanceRuleVersion identifies how grid_daily_guidance rows are built:
// headline_v3 told against the usual values (headline_usual_v1), briefing_metrics (trends, weekly sleep, dashboard
// sleep quality, sections) over the date's morning window with its wrist
// temperature, exactly as computeBriefingSQL reads them.
const gridGuidanceRuleVersion = 4

// gridGuidanceIdentityText is the briefing part of the grid phase identity.
// Rules 1 to 6 had none and keep their exact text.
func gridGuidanceIdentityText(v cacheMaintenanceVersions) string {
	if v.Grid < 7 {
		return ""
	}
	return fmt.Sprintf("\nguidance=%d", gridGuidanceRuleVersion)
}

// storedBriefing is the language-neutral briefing result of one date
// (grid_daily_guidance): the inputs of health.RenderBriefing besides the
// window and the readiness projection.
type storedBriefing struct {
	date     string
	headline *headlineVerdict
	trends   map[string]health.MetricTrend
	weekly   *health.SleepAnalysis
	quality  *health.SleepQualityBreakdown
	sections *health.SectionResults
}

type storedHeadline struct {
	Key       string                       `json:"key"`
	Severity  string                       `json:"severity"`
	Deviation string                       `json:"deviation"`
	Metrics   []health.HeadlineMetricDelta `json:"metrics"`
}

type storedSections struct {
	Statuses  map[string]string                    `json:"statuses"`
	Overall   string                               `json:"overall"`
	Details   map[string][]health.SectionDetailRow `json:"details"`
	Summaries map[string]health.SectionSummary     `json:"summaries"`
	Steps     map[string][]health.SectionStep      `json:"steps"`
}

// briefingResults evaluates the language-neutral briefing results of the
// window d: the headline verdict and the briefing metrics.
func (s *DB) briefingResults(ctx context.Context, d *health.RawMetrics) (*storedBriefing, error) {
	var v headlineVerdict
	var err error
	if d.NightWindow {
		in := health.HeadlineNightInputs(*d)
		if v, err = s.headlineNightVerdict(ctx, in); err == nil {
			v, err = s.headlineAgainstUsual(ctx, v, in)
		}
	} else {
		v, err = headlineVerdictSQL(ctx, s.pool, health.HeadlineSeriesInputs(*d))
	}
	if err != nil {
		return nil, err
	}
	out := &storedBriefing{date: d.LastDate}
	if v.Key != "" {
		out.headline = &v
	}
	key := ""
	if out.headline != nil {
		key = out.headline.Key
	}
	out.trends, out.weekly, out.quality, out.sections, err = s.briefingMetrics(ctx, d, key)
	return out, err
}

// render is health.RenderBriefing over the stored results.
func (b *storedBriefing) render(d *health.RawMetrics, lang string, projection *health.ReadinessProjection) *health.BriefingResponse {
	var headline *health.HeadlineSignal
	if b.headline != nil {
		headline = health.HeadlineFromVerdict(b.headline.Key, b.headline.Severity, b.headline.Deviation, b.headline.Metrics, health.GetStrings(lang))
	}
	resp := health.RenderBriefing(*d, lang, projection, b.trends, b.weekly, b.quality, b.sections, headline)
	resp.EnergyBank = energyBankBase(resp, d)
	return resp
}

// storeGridGuidance writes the briefing results of the window d (the date's
// morning window, after its readiness row) into grid_daily_guidance.
func (s *DB) storeGridGuidance(ctx context.Context, d *health.RawMetrics, provisional bool) error {
	// The window of the ordinary briefing: its wrist temperature and the SRI
	// stored for the date by step 6e (briefingSRI).
	s.supplementWristTemp(d, d.LastDate)
	if sri, nights, ok, err := s.StoredSleepRegularity(ctx, d.LastDate); err != nil {
		return err
	} else if ok {
		d.SleepRegularityIndex, d.SleepRegularityNights = &sri, nights
	}
	b, err := s.briefingResults(ctx, d)
	if err != nil {
		return err
	}
	var headline any
	if b.headline != nil {
		raw, err := json.Marshal(storedHeadline{b.headline.Key, b.headline.Severity, b.headline.Deviation, b.headline.Metrics})
		if err != nil {
			return err
		}
		headline = json.RawMessage(raw)
	}
	trends, err := json.Marshal(b.trends)
	if err != nil {
		return err
	}
	var weekly any
	if b.weekly != nil {
		raw, err := json.Marshal(b.weekly)
		if err != nil {
			return err
		}
		weekly = json.RawMessage(raw)
	}
	quality, err := json.Marshal(b.quality)
	if err != nil {
		return err
	}
	sec := storedSections(*b.sections)
	sections, err := json.Marshal(sec)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `insert into grid_daily_guidance (date, headline, trends, weekly_sleep, sleep_quality,
		sections, rule_version, provisional, computed_at) values ($1,$2,$3,$4,$5,$6,$7,$8,now())`,
		d.LastDate, headline, json.RawMessage(trends), weekly, json.RawMessage(quality), json.RawMessage(sections),
		gridGuidanceRuleVersion, provisional)
	return err
}

// readStoredBriefing reads the stored briefing results of date. It returns nil
// without a row, and for a row stored as provisional (today) whose date is
// past: the pass rebuilds it once the date settles, until then the briefing
// computes.
func (s *DB) readStoredBriefing(ctx context.Context, date string) (*storedBriefing, error) {
	var headline, weekly []byte
	var trends, quality, sections []byte
	var provisional bool
	err := s.pool.QueryRow(ctx, `select headline, trends, weekly_sleep, sleep_quality, sections, provisional
		from grid_daily_guidance where date = $1`, date).Scan(&headline, &trends, &weekly, &quality, &sections, &provisional)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if provisional && date < s.TodayContext(ctx) {
		return nil, nil
	}
	out := &storedBriefing{date: date, quality: &health.SleepQualityBreakdown{}}
	if headline != nil {
		var h storedHeadline
		if err := json.Unmarshal(headline, &h); err != nil {
			return nil, err
		}
		out.headline = &headlineVerdict{Key: h.Key, Severity: h.Severity, Deviation: h.Deviation, Metrics: h.Metrics}
	}
	if err := json.Unmarshal(trends, &out.trends); err != nil {
		return nil, err
	}
	if weekly != nil {
		out.weekly = &health.SleepAnalysis{}
		if err := json.Unmarshal(weekly, out.weekly); err != nil {
			return nil, err
		}
	}
	if err := json.Unmarshal(quality, out.quality); err != nil {
		return nil, err
	}
	var sec storedSections
	if err := json.Unmarshal(sections, &sec); err != nil {
		return nil, err
	}
	r := health.SectionResults(sec)
	out.sections = &r
	return out, nil
}

type storedBriefingKey struct{}

func withStoredBriefing(ctx context.Context, b *storedBriefing) context.Context {
	if b == nil {
		return ctx
	}
	return context.WithValue(ctx, storedBriefingKey{}, b)
}

func storedBriefingFrom(ctx context.Context, date string) *storedBriefing {
	b, _ := ctx.Value(storedBriefingKey{}).(*storedBriefing)
	if b == nil || b.date != date {
		return nil
	}
	return b
}
