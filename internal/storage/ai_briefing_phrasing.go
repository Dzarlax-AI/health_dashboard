package storage

import (
	"context"
	"fmt"
	"os"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/ai"
	"health-receiver/internal/health"
	"health-receiver/internal/insight"
)

// InsightPhrasingEnabled is the owner's switch for the AI phrasing of the
// verdict basis (insights v2, I3). It ships off: templates from the catalog
// keep working and no provider is called.
func InsightPhrasingEnabled() bool {
	return os.Getenv("HEALTH_INSIGHT_PHRASING_ENABLED") == "1"
}

// phrasingSettingsStore keeps the reservations in the settings table: no DDL.
type phrasingSettingsStore struct{ s *DB }

func (p phrasingSettingsStore) Reserve(ctx context.Context, key, value string) (bool, error) {
	tag, err := p.s.pool.Exec(ctx, `INSERT INTO settings(key,value,updated_at) VALUES($1,$2,NOW()::text)
		ON CONFLICT(key) DO NOTHING`, key, value)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (p phrasingSettingsStore) Load(ctx context.Context, key string) (string, bool, error) {
	var val string
	rows, err := p.s.pool.Query(ctx, `SELECT value FROM settings WHERE key = $1`, key)
	if err != nil {
		return "", false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return "", false, rows.Err()
	}
	if err := rows.Scan(&val); err != nil {
		return "", false, err
	}
	return val, true, nil
}

// Finish replaces the exact reserved value; one updated row confirms it.
func (p phrasingSettingsStore) Finish(ctx context.Context, key, from, to string) (bool, error) {
	tag, err := p.s.pool.Exec(ctx, `UPDATE settings SET value=$3, updated_at=NOW()::text
		WHERE key=$1 AND value=$2`, key, from, to)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// PhrasingStore exposes the settings-backed reservation store.
func (s *DB) PhrasingStore() ai.PhrasingStore { return phrasingSettingsStore{s} }

// BuildPhrasingInput turns the rendered revision into the exact phrasing
// input: up to three ranked findings with catalog texts. ok is false when the
// verdict is not a ready one or there is nothing to phrase.
func BuildPhrasingInput(view *insight.View, rev *InsightDayRevision, lang string) (ai.PhrasingInput, bool) {
	if view == nil || view.Verdict == nil || rev == nil || rev.Result == nil || view.Verdict.State != "ready" || len(view.Findings) == 0 {
		return ai.PhrasingInput{}, false
	}
	cat := dbtmetrics.Presentation()
	byKey := map[string]insight.ResultFinding{}
	for _, f := range rev.Result.Findings {
		byKey[f.FindingKey] = f
	}
	action := ""
	if view.Verdict.Action != nil {
		action = view.Verdict.Action.Text
	}
	in := ai.PhrasingInput{Lang: lang, Mode: view.Verdict.Mode, PolicyRev: rev.Result.PolicyRev}
	for _, f := range view.Findings {
		if len(in.Findings) == ai.PhrasingMaxFindings {
			break
		}
		pf := ai.PhrasingFinding{FindingID: f.Key, Name: f.Key, Text: f.Text, Detail: f.Detail, Action: action, Direction: f.Direction}
		if rf, ok := byKey[f.Key]; ok {
			pf.Observed = insight.ObservedText(lang, rf)
		}
		if rf, ok := byKey[f.Key]; ok && len(rf.Metrics) > 0 {
			if entry, ok := cat.Entries[insight.MetricEntryID(rf.Metrics[0])]; ok {
				pf.Name = entry.Name.For(lang)
				pf.Plain = entry.Plain.For(lang)
				if entry.SoWhat != nil {
					switch f.Direction {
					case "above":
						pf.SoWhat = entry.SoWhat.Higher.For(lang)
					case "below":
						pf.SoWhat = entry.SoWhat.Lower.For(lang)
					case "usual":
						pf.SoWhat = entry.SoWhat.Usual.For(lang)
					}
					// Any other direction (mixed) has no catalog explanation of
					// its own: none is sent rather than a misleading "usual".
				}
			}
		}
		in.Findings = append(in.Findings, pf)
	}
	return in, true
}

// ReadInsightPhrasing returns the phrased text for the revision, or nil. It
// never calls a provider: a stored text is shown only when its phrasing_hash
// equals the hash of this revision's input.
func (s *DB) ReadInsightPhrasing(ctx context.Context, view *insight.View, rev *InsightDayRevision, lang string) *ai.PhrasingResult {
	if !InsightPhrasingEnabled() || rev == nil || !rev.Fresh() {
		return nil
	}
	in, ok := BuildPhrasingInput(view, rev, lang)
	if !ok {
		return nil
	}
	if res := ai.ReadPhrasing(ctx, s.PhrasingStore(), rev.Date, in); res.Status == ai.PhrasingReady {
		return &res
	}
	return nil
}

// PhrasingAIInsight shapes the phrased basis as the ai_insight of Today.
func PhrasingAIInsight(out *ai.PhrasingOutput, date string, at time.Time) *health.DailyInsightAIInsight {
	return &health.DailyInsightAIInsight{
		SourceDate: date, GeneratedAt: &at, Text: out.Main.Text,
		FactIDs: []string{out.Main.FindingID}, EvidenceIDs: []string{},
	}
}

// RefreshInsightPhrasing phrases the exact revision of today once per day and
// language. It is a no-op while the flag is off, the AI is not configured, or
// the revision is not the exact, ready one.
func (s *DB) RefreshInsightPhrasing(ctx context.Context, cfg AIConfig, lang string, now time.Time, morning MorningClock, defaults NotifyConfig) error {
	_ = defaults
	if !InsightPhrasingEnabled() || !cfg.Enabled() {
		return nil
	}
	// The day's attempt is a single row: once it exists nothing below can
	// produce a call, so skip building the view on every tick.
	if _, found, err := s.PhrasingStore().Load(ctx, ai.PhrasingKey(s.Today(), lang)); err != nil || found {
		return err
	}
	briefing, err := s.GetHealthBriefingContext(ctx, lang)
	if err != nil || briefing == nil || briefing.Date != s.Today() {
		return err
	}
	view, rev, err := s.InsightDayView(ctx, briefing, lang, now, morning)
	if err != nil || !rev.Fresh() {
		return err
	}
	in, ok := BuildPhrasingInput(view, rev, lang)
	if !ok {
		return nil
	}
	provider, err := ai.GetProvider(cfg.Provider)
	if err != nil {
		return err
	}
	active := cfg.ActiveSettings()
	gen := ai.PhrasingGeneratorFor(provider, ai.ProviderConfig{APIKey: active.APIKey, Model: active.Model, ReasoningEffort: active.ReasoningEffort})
	res := ai.Phrase(ctx, s.PhrasingStore(), gen, rev.Date, in)
	switch res.Status {
	case ai.PhrasingCallFailed, ai.PhrasingRejected, ai.PhrasingNotStarted, ai.PhrasingBadInput, ai.PhrasingUnconfirmed:
		// Only the bounded status: the error may carry provider text.
		return fmt.Errorf("insight phrasing: %s", res.Status)
	}
	return nil
}
