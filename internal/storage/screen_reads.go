package storage

import (
	"context"

	"health-receiver/internal/health"
)

// Shared reads for server-driven screens.
//
// A screen reads exactly what the released route reads, with the same effects
// (decision-journal capture, the insight_day receipt, the readiness save): dbt
// publishes results per captured input hash, so a read that skipped capture
// would find no result and silently fall back to Go. What a screen must not do
// is hide a failed read: the screen-path forms below return the error where the
// released routes degrade to an empty or fallback answer.

// GetHealthBriefingForScreen is GetHealthBriefing for the screen path: the same
// briefing with the same effects, but a failure to read the newest observed day
// is an error rather than "No health data yet". An empty database (no observed
// day) is still the empty briefing.
func (s *DB) GetHealthBriefingForScreen(lang string) (*health.BriefingResponse, error) {
	briefing, err := s.healthBriefingWithoutLatestOpts(context.Background(), lang, true)
	if err == nil && briefing != nil {
		ctx, cancel := queryCtx()
		defer cancel()
		s.AttachLatestValues(ctx, briefing)
	}
	return briefing, err
}
